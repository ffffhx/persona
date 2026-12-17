package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	egressCacheTTL        = 15 * time.Minute
	egressProbeTimeout    = 3 * time.Second
	egressLocalAPITimeout = 500 * time.Millisecond
)

// egressResolver passively identifies the active proxy client, selected node, routing mode,
// and outbound egress IPs (separating overseas proxy and CN direct channels) without spending any LLM tokens.
type egressResolver struct {
	mu sync.Mutex

	home          string
	clashBaseURLs []string
	surgeBaseURL  string
	nowFn         func() time.Time

	// Injectable probes for deterministic testing; default implementations perform tiny (~120 byte) read-only HTTP GETs.
	probeProxyFn  func(ctx context.Context) (ip, region string)
	probeDirectFn func(ctx context.Context) (ip, region string)

	lastMetaKey   string
	lastPlistMod  time.Time
	lastProbeAt   time.Time
	lastRefreshAt time.Time

	client       string // "shadowrocket" | "clash" | "surge" | "system"
	routingMode  string // "config" | "proxy" | "direct"
	cnDirect     bool
	proxyNode    string
	proxyGroups  map[string]string // optional Clash per-group active leaf node
	proxyCh      proto.EgressChannel
	directCh     proto.EgressChannel
}

func newEgressResolver(home string) *egressResolver {
	return &egressResolver{
		home:          home,
		clashBaseURLs: []string{"http://127.0.0.1:9090", "http://127.0.0.1:9097"},
		surgeBaseURL:  "http://127.0.0.1:6171",
		nowFn:         time.Now,
		probeProxyFn:  defaultProbeProxyEgress,
		probeDirectFn: defaultProbeDirectEgress,
	}
}

func (r *egressResolver) now() time.Time {
	if r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

// Refresh checks proxy metadata (plist mtime / local API) and only probes egress IPs when the
// selected node or routing mode changed, or when the 15-minute TTL expired.
func (r *egressResolver) Refresh(ctx context.Context) proto.EgressSnapshot {
	now := r.now()

	r.mu.Lock()
	home := r.home
	clashURLs := r.clashBaseURLs
	surgeURL := r.surgeBaseURL
	lastPlistMod := r.lastPlistMod
	lastMetaKey := r.lastMetaKey
	lastProbeAt := r.lastProbeAt
	prevClient := r.client
	prevMode := r.routingMode
	prevNode := r.proxyNode
	prevCN := r.cnDirect
	prevGroups := r.proxyGroups
	probeProxy := r.probeProxyFn
	probeDirect := r.probeDirectFn
	r.mu.Unlock()

	client, mode, nodeName, cnDirect, metaKey, plistMod := detectShadowrocket(ctx, home, lastPlistMod, prevClient, prevMode, prevNode, prevCN, lastMetaKey)
	var groups map[string]string
	if client == "" {
		if cNode, cGroups, ok := detectClash(ctx, clashURLs); ok {
			client, mode, nodeName, cnDirect, groups = "clash", "config", cNode, true, cGroups
			metaKey = "clash|" + cNode
		}
	}
	if client == "" {
		if sNode, ok := detectSurge(ctx, surgeURL); ok {
			client, mode, nodeName, cnDirect = "surge", "config", sNode, true
			metaKey = "surge|" + sNode
		}
	}
	if client == "" {
		client, mode, cnDirect = "system", "config", true
		if proxyEnvActive() {
			nodeName = "未知代理 (按 IP 分组)"
		} else {
			nodeName = "直连 (DIRECT)"
			mode = "direct"
		}
		metaKey = "system|" + mode + "|" + nodeName
	}
	if client == "shadowrocket" && groups == nil {
		groups = prevGroups
	}

	needProbe := lastProbeAt.IsZero() || now.Sub(lastProbeAt) >= egressCacheTTL || metaKey != lastMetaKey

	var proxyIP, proxyRegion, directIP, directRegion string
	if needProbe {
		pctx, cancel := context.WithTimeout(ctx, egressProbeTimeout)
		if probeProxy != nil {
			proxyIP, proxyRegion = probeProxy(pctx)
		}
		if probeDirect != nil {
			directIP, directRegion = probeDirect(pctx)
		}
		cancel()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.client = client
	r.routingMode = mode
	r.proxyNode = nodeName
	r.cnDirect = cnDirect
	r.proxyGroups = groups
	r.lastMetaKey = metaKey
	if !plistMod.IsZero() {
		r.lastPlistMod = plistMod
	}
	r.lastRefreshAt = now

	if needProbe {
		r.lastProbeAt = now
		if proxyIP != "" {
			r.proxyCh = proto.EgressChannel{
				EgressIP:  proxyIP,
				ProxyNode: nodeName,
				Region:    proxyRegion,
				Routing:   proto.TTFTRoutingProxy,
			}
		} else {
			r.proxyCh.ProxyNode = nodeName
			r.proxyCh.Routing = proto.TTFTRoutingProxy
		}
		if directIP != "" {
			r.directCh = proto.EgressChannel{
				EgressIP:  directIP,
				ProxyNode: "直连 (DIRECT)",
				Region:    directRegion,
				Routing:   proto.TTFTRoutingDirect,
			}
		} else {
			r.directCh.ProxyNode = "直连 (DIRECT)"
			r.directCh.Routing = proto.TTFTRoutingDirect
		}
	} else {
		r.proxyCh.ProxyNode = nodeName
		if r.proxyCh.Routing == "" {
			r.proxyCh.Routing = proto.TTFTRoutingProxy
		}
		if r.directCh.ProxyNode == "" {
			r.directCh.ProxyNode = "直连 (DIRECT)"
		}
		if r.directCh.Routing == "" {
			r.directCh.Routing = proto.TTFTRoutingDirect
		}
	}

	return r.snapshotLocked(now)
}

func (r *egressResolver) snapshotLocked(now time.Time) proto.EgressSnapshot {
	snap := proto.EgressSnapshot{
		Client:      r.client,
		RoutingMode: r.routingMode,
		UpdatedAt:   now.Unix(),
	}
	if r.routingMode == "direct" {
		snap.ProxyNode = cmp.Or(r.directCh.ProxyNode, "直连 (DIRECT)")
		snap.EgressIP = r.directCh.EgressIP
		snap.Region = r.directCh.Region
		snap.Routing = proto.TTFTRoutingDirect
	} else {
		snap.ProxyNode = cmp.Or(r.proxyNode, r.proxyCh.ProxyNode, "未知代理 (按 IP 分组)")
		snap.EgressIP = r.proxyCh.EgressIP
		snap.Region = r.proxyCh.Region
		snap.Routing = proto.TTFTRoutingProxy
	}
	if r.directCh.EgressIP != "" || r.directCh.Region != "" {
		dc := r.directCh
		snap.Direct = &dc
	}
	return snap
}

// Snapshot returns the currently cached egress snapshot without doing any I/O.
func (r *egressResolver) Snapshot() proto.EgressSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked(r.now())
}

// Resolve returns the outbound channel (egress IP, proxy node, region, routing) for a given agent/model/endpoint.
// It never performs network I/O on the caller's path.
func (r *egressResolver) Resolve(agent, model, endpoint string) proto.EgressChannel {
	host := inferTargetHost(agent, model, endpoint)
	r.mu.Lock()
	defer r.mu.Unlock()

	useDirect := false
	switch r.routingMode {
	case "direct":
		useDirect = true
	case "proxy":
		useDirect = false
	default: // "config" split mode
		if r.cnDirect && isCNDirectDomain(host) {
			useDirect = true
		}
	}

	if useDirect {
		ch := r.directCh
		ch.ProxyNode = cmp.Or(ch.ProxyNode, "直连 (DIRECT)")
		ch.Routing = proto.TTFTRoutingDirect
		return ch
	}

	ch := r.proxyCh
	ch.ProxyNode = cmp.Or(clashNodeForHost(r.proxyGroups, host), r.proxyNode, ch.ProxyNode, "未知代理 (按 IP 分组)")
	ch.Routing = proto.TTFTRoutingProxy
	return ch
}

// inferTargetHost extracts the destination host from a custom endpoint URL, or falls back to the
// model/agent's canonical upstream domain so split routing matches accurately.
func inferTargetHost(agent, model, endpoint string) string {
	if ep := strings.TrimSpace(endpoint); ep != "" {
		if u, err := url.Parse(ep); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
		if !strings.Contains(ep, "://") {
			if u, err := url.Parse("https://" + ep); err == nil && u.Hostname() != "" {
				return strings.ToLower(u.Hostname())
			}
		}
	}
	m := strings.ToLower(strings.TrimSpace(model))
	a := strings.ToLower(strings.TrimSpace(agent))
	switch {
	case strings.Contains(m, "deepseek"):
		return "api.deepseek.com"
	case strings.Contains(m, "qwen") || strings.Contains(m, "dashscope"):
		return "dashscope.aliyuncs.com"
	case strings.Contains(m, "glm") || strings.Contains(m, "bigmodel"):
		return "open.bigmodel.cn"
	case strings.Contains(m, "kimi") || strings.Contains(m, "moonshot"):
		return "api.moonshot.cn"
	case strings.Contains(m, "doubao") || strings.Contains(m, "ark"):
		return "ark.cn-beijing.volces.com"
	case a == "agy" || strings.Contains(m, "gemini") || strings.Contains(m, "neon") || strings.Contains(m, "carbon"):
		return "daily-cloudcode-pa.googleapis.com"
	case a == "codex" || strings.HasPrefix(m, "gpt") || strings.Contains(m, "codex"):
		return "api.openai.com"
	case a == "claude" || strings.Contains(m, "claude") || strings.Contains(m, "sonnet") || strings.Contains(m, "opus") || strings.Contains(m, "haiku"):
		return "api.anthropic.com"
	default:
		return "api.openai.com"
	}
}

// isCNDirectDomain reports whether host matches CN/intranet endpoints routed via DIRECT in split mode.
func isCNDirectDomain(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	if h == "localhost" || strings.HasPrefix(h, "127.") || strings.HasPrefix(h, "10.") || strings.HasPrefix(h, "192.168.") {
		return true
	}
	for _, suffix := range []string{
		"deepseek.com",
		"bytedance.net",
		"byted.org",
		"volces.com",
		"volcengine.com",
		"aliyuncs.com",
		"bigmodel.cn",
		"moonshot.cn",
		"siliconflow.cn",
		"minimax.chat",
		"baichuan-ai.com",
		"xf-yun.com",
		"baidu.com",
		"qq.com",
		"tencent.com",
		"cn",
	} {
		if h == suffix || strings.HasSuffix(h, "."+suffix) {
			return true
		}
	}
	return false
}

// ---- Adapter 1: Shadowrocket (macOS) ----

func shadowrocketPaths(home string) (plistPath, ruleDBPath string) {
	base := filepath.Join(home, "Library", "Group Containers", "group.com.liguangming.Shadowrocket")
	return filepath.Join(base, "Library", "Preferences", "group.com.liguangming.Shadowrocket.plist"),
		filepath.Join(base, "rule.db")
}

func detectShadowrocket(
	ctx context.Context,
	home string,
	lastMod time.Time,
	prevClient, prevMode, prevNode string,
	prevCN bool,
	prevKey string,
) (client, mode, nodeName string, cnDirect bool, metaKey string, mod time.Time) {
	if home == "" {
		return "", "", "", false, "", time.Time{}
	}
	plistPath, ruleDBPath := shadowrocketPaths(home)
	st, err := os.Stat(plistPath)
	if err != nil {
		return "", "", "", false, "", time.Time{}
	}
	mod = st.ModTime()
	if prevClient == "shadowrocket" && !lastMod.IsZero() && mod.Equal(lastMod) && prevKey != "" {
		return prevClient, prevMode, prevNode, prevCN, prevKey, mod
	}
	kv, err := readPlistStrings(ctx, plistPath)
	if err != nil {
		return "", "", "", false, "", time.Time{}
	}
	selectedName := strings.TrimSpace(kv["group.com.liguangming.SelectedServerName"])
	selectedUUID := strings.TrimSpace(kv["group.com.liguangming.SelectedServerUUID"])
	routingRaw := strings.TrimSpace(kv["group.com.liguangming.GlobalRoutingMethod"])
	if selectedName == "" && selectedUUID == "" && routingRaw == "" {
		return "", "", "", false, "", time.Time{}
	}
	mode = normalizeRoutingMethod(routingRaw)
	if selectedName == "" {
		selectedName = "Shadowrocket"
	}
	cnDirect = mode == "config"
	if mode == "config" {
		if detected, ok := readShadowrocketCNDirect(ctx, ruleDBPath); ok {
			cnDirect = detected
		}
	}
	metaKey = "shadowrocket|" + selectedUUID + "|" + selectedName + "|" + mode
	return "shadowrocket", mode, selectedName, cnDirect, metaKey, mod
}

func normalizeRoutingMethod(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "direct":
		return "direct"
	case "proxy", "global":
		return "proxy"
	default:
		return "config"
	}
}

// readPlistStrings reads top-level string values from an XML plist or converts a macOS binary plist via plutil -convert xml1.
func readPlistStrings(ctx context.Context, path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.HasPrefix(trimmed, []byte("<?xml")) || bytes.HasPrefix(trimmed, []byte("<plist")) {
		return parseXMLPlistStrings(trimmed)
	}
	if runtime.GOOS != "darwin" {
		return nil, os.ErrInvalid
	}
	plutil, err := exec.LookPath("plutil")
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, plutil, "-convert", "xml1", "-o", "-", path).Output()
	if err != nil {
		return nil, err
	}
	return parseXMLPlistStrings(out)
}

// parseXMLPlistStrings extracts top-level <dict><key>...</key><string>...</string></dict> entries without external deps.
func parseXMLPlistStrings(data []byte) (map[string]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	out := map[string]string{}
	dictDepth := 0
	var currentKey string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "dict":
				dictDepth++
				if dictDepth > 1 {
					currentKey = ""
				}
			case "key":
				if dictDepth == 1 {
					var k string
					if err := dec.DecodeElement(&k, &t); err == nil {
						currentKey = k
					}
				}
			case "string":
				if dictDepth == 1 && currentKey != "" {
					var v string
					if err := dec.DecodeElement(&v, &t); err == nil {
						out[currentKey] = v
					}
					currentKey = ""
				}
			default:
				if dictDepth == 1 && currentKey != "" {
					_ = dec.Skip()
					currentKey = ""
				}
			}
		case xml.EndElement:
			if t.Name.Local == "dict" && dictDepth > 0 {
				dictDepth--
			}
		}
	}
	return out, nil
}

// readShadowrocketCNDirect checks whether Shadowrocket's rule.db geoips blob includes CN.
func readShadowrocketCNDirect(ctx context.Context, ruleDBPath string) (bool, bool) {
	if _, err := os.Stat(ruleDBPath); err != nil {
		return false, false
	}
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		return false, false
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, sqlite, "-readonly", ruleDBPath, "SELECT hex(value) FROM rule WHERE key = 'geoips' LIMIT 1;").Output()
	if err != nil {
		return false, false
	}
	hexStr := strings.TrimSpace(string(out))
	if hexStr == "" {
		return false, false
	}
	blob, err := hex.DecodeString(hexStr)
	if err != nil || len(blob) == 0 {
		return false, false
	}
	if plutil, err := exec.LookPath("plutil"); err == nil {
		cmd := exec.CommandContext(cctx, plutil, "-convert", "xml1", "-o", "-", "-")
		cmd.Stdin = bytes.NewReader(blob)
		if xmlOut, err := cmd.Output(); err == nil {
			return bytes.Contains(xmlOut, []byte("<string>CN</string>")), true
		}
	}
	return bytes.Contains(blob, []byte("CN")), true
}

// ---- Adapter 2: Clash / Mihomo / Stash ----

func detectClash(ctx context.Context, baseURLs []string) (string, map[string]string, bool) {
	hc := &http.Client{Timeout: egressLocalAPITimeout}
	for _, base := range baseURLs {
		if strings.TrimSpace(base) == "" {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/proxies", nil)
		if err != nil {
			continue
		}
		resp, err := hc.Do(req)
		if err != nil {
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if rerr != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		node, groups, ok := parseClashProxies(body)
		if ok {
			return node, groups, true
		}
	}
	return "", nil, false
}

func parseClashProxies(body []byte) (string, map[string]string, bool) {
	var payload struct {
		Proxies map[string]struct {
			Type string `json:"type"`
			Now  string `json:"now"`
		} `json:"proxies"`
	}
	if json.Unmarshal(body, &payload) != nil || len(payload.Proxies) == 0 {
		return "", nil, false
	}
	resolveLeaf := func(start string) string {
		cur := start
		for range 6 {
			p, ok := payload.Proxies[cur]
			if !ok || p.Now == "" || p.Now == cur {
				return cur
			}
			cur = p.Now
		}
		return cur
	}
	var primary string
	for _, candidate := range []string{"PROXY", "Proxy", "🚀 节点选择", "节点选择", "GLOBAL"} {
		if p, ok := payload.Proxies[candidate]; ok && p.Now != "" {
			leaf := resolveLeaf(p.Now)
			if leaf != "" && leaf != "DIRECT" && leaf != "REJECT" {
				primary = leaf
				break
			}
		}
	}
	if primary == "" {
		for _, p := range payload.Proxies {
			if strings.EqualFold(p.Type, "Selector") && p.Now != "" {
				leaf := resolveLeaf(p.Now)
				if leaf != "" && leaf != "DIRECT" && leaf != "REJECT" {
					primary = leaf
					break
				}
			}
		}
	}
	if primary == "" {
		return "", nil, false
	}
	groups := map[string]string{}
	for name, p := range payload.Proxies {
		if p.Now == "" {
			continue
		}
		low := strings.ToLower(name)
		for _, key := range []string{"openai", "chatgpt", "claude", "anthropic", "gemini", "google", "ai"} {
			if strings.Contains(low, key) {
				if leaf := resolveLeaf(p.Now); leaf != "" && leaf != "DIRECT" && leaf != "REJECT" {
					groups[key] = leaf
				}
			}
		}
	}
	return primary, groups, true
}

func clashNodeForHost(groups map[string]string, host string) string {
	if len(groups) == 0 {
		return ""
	}
	h := strings.ToLower(host)
	switch {
	case strings.Contains(h, "openai.com") || strings.Contains(h, "chatgpt.com"):
		return cmp.Or(groups["openai"], groups["chatgpt"], groups["ai"])
	case strings.Contains(h, "anthropic.com"):
		return cmp.Or(groups["claude"], groups["anthropic"], groups["ai"])
	case strings.Contains(h, "googleapis.com") || strings.Contains(h, "google.com"):
		return cmp.Or(groups["gemini"], groups["google"], groups["ai"])
	default:
		return ""
	}
}

// ---- Adapter 3: Surge ----

func detectSurge(ctx context.Context, baseURL string) (string, bool) {
	if strings.TrimSpace(baseURL) == "" {
		return "", false
	}
	hc := &http.Client{Timeout: egressLocalAPITimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/policy_groups/select?group_name=Proxy", nil)
	if err != nil {
		return "", false
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", false
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if rerr != nil || resp.StatusCode != http.StatusOK {
		return "", false
	}
	var out struct {
		Policy string `json:"policy"`
	}
	if json.Unmarshal(body, &out) != nil || strings.TrimSpace(out.Policy) == "" {
		return "", false
	}
	return strings.TrimSpace(out.Policy), true
}

func proxyEnvActive() bool {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "HTTP_PROXY", "http_proxy"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	return false
}

// ---- Lightweight read-only egress probes (~120 bytes each, zero LLM tokens) ----

func defaultProbeProxyEgress(ctx context.Context) (ip, region string) {
	hc := &http.Client{Timeout: egressProbeTimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.cloudflare.com/cdn-cgi/trace", nil)
	if err != nil {
		return "", ""
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", ""
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if rerr != nil || resp.StatusCode != http.StatusOK {
		return "", ""
	}
	return parseCloudflareTrace(string(body))
}

func parseCloudflareTrace(body string) (ip, region string) {
	var loc, colo string
	for _, line := range strings.Split(body, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "ip":
			ip = strings.TrimSpace(v)
		case "loc":
			loc = strings.TrimSpace(v)
		case "colo":
			colo = strings.TrimSpace(v)
		}
	}
	return ip, formatRegion(loc, colo)
}

func formatRegion(loc, colo string) string {
	loc = strings.ToUpper(strings.TrimSpace(loc))
	colo = strings.ToUpper(strings.TrimSpace(colo))
	city := coloCities[colo]
	if loc != "" && city != "" {
		return loc + " · " + city
	}
	if loc != "" && colo != "" {
		return loc + " · " + colo
	}
	return cmp.Or(loc, city, colo)
}

var coloCities = map[string]string{
	"NRT": "Tokyo", "HND": "Tokyo", "KIX": "Osaka",
	"SIN": "Singapore", "HKG": "Hong Kong", "TPE": "Taipei", "KHH": "Kaohsiung",
	"ICN": "Seoul", "SYD": "Sydney", "MEL": "Melbourne",
	"LAX": "Los Angeles", "SJC": "San Jose", "SFO": "San Francisco", "SEA": "Seattle",
	"ORD": "Chicago", "IAD": "Ashburn", "EWR": "New York", "JFK": "New York",
	"DFW": "Dallas", "MIA": "Miami", "ATL": "Atlanta", "DEN": "Denver",
	"LHR": "London", "FRA": "Frankfurt", "AMS": "Amsterdam", "CDG": "Paris",
}

func defaultProbeDirectEgress(ctx context.Context) (ip, region string) {
	// Bypass HTTP_PROXY so direct channel accurately resolves the local CN/ISP IP when in split mode.
	tr := &http.Transport{Proxy: nil}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Timeout: egressProbeTimeout, Transport: tr}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://myip.ipip.net/json", nil)
	if err != nil {
		return "", ""
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", ""
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if rerr != nil || resp.StatusCode != http.StatusOK {
		return "", ""
	}
	return parseIPIPJSON(body)
}

func parseIPIPJSON(body []byte) (ip, region string) {
	var payload struct {
		Ret  string `json:"ret"`
		Data struct {
			IP       string   `json:"ip"`
			Location []string `json:"location"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Data.IP == "" {
		return "", ""
	}
	ip = strings.TrimSpace(payload.Data.IP)
	var country, city string
	if len(payload.Data.Location) > 0 {
		country = strings.TrimSpace(payload.Data.Location[0])
	}
	if len(payload.Data.Location) > 1 {
		city = strings.TrimSpace(payload.Data.Location[1])
	}
	if country == "中国" || strings.EqualFold(country, "China") {
		country = "CN"
	}
	if country != "" && city != "" {
		return ip, country + " · " + city
	}
	return ip, cmp.Or(country, city)
}
