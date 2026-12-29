package hub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

func TestWebBundlePrivilegedBackendProcess(t *testing.T) {
	if os.Getenv("PERSONA_TEST_WEB_BUNDLE_BACKEND") != "1" {
		return
	}
	err := serve.Serve(context.Background(), os.Stdin, os.Stdout, serve.Program{ID: "fixture-privileged", Version: "1.0.0",
		Namespaces: map[string]serve.Handler{
			"ui": func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method == "query" {
					var request wire.UIQueryParams
					if err := json.Unmarshal(raw, &request); err != nil {
						return nil, err
					}
					switch request.Query {
					case "profile":
						return wire.UIQueryResult{Data: raw}, nil
					case "read":
						return wire.UIQueryResult{Data: request.Params}, nil
					case "limit", "overflow":
						size := extwire.WebBundleQueryResponseBytesMost - len(`{"data":""}`)
						if request.Query == "overflow" {
							size++
						}
						data, _ := json.Marshal(strings.Repeat("x", size))
						return wire.UIQueryResult{Data: data}, nil
					case "missing":
						return struct{}{}, nil
					}
					return nil, errors.New("unknown query")
				}
				var p extension.UIParams
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				if p.Contribution == "standard" {
					return extension.View{Title: "Standard page", Sections: []extension.Section{{Items: []extension.UIElem{{
						Type: "button", Title: "Open custom page", Action: &extension.UIAction{ID: "open", Push: &extension.Push{UI: "page"}},
					}}}}}, nil
				}
				if method != "action" || p.Contribution != "page" || p.OwnerUIToken != "" {
					return nil, errors.New("unexpected bridge dispatch")
				}
				if p.Action == "copy" {
					return wire.UIBundleActionResult{ProtectedCopy: &wire.ProtectedCopy{Value: "sample-private-value", Label: "Code", Toast: "Copied"},
						Toast: "sample-private-value", View: &wire.View{State: "sample-private-value"}, Data: json.RawMessage(`"sample-private-value"`)}, nil
				}
				if p.Values["question"] == "viewer" {
					return extension.ActionResult{Toast: p.Platform, View: &extension.View{State: string(p.ViewerDeviceID)}}, nil
				}
				if len(p.Params) > 0 {
					if p.Values["question"] == "overflow" {
						p.Params, _ = json.Marshal(strings.Repeat("<", extwire.WebBundleActionBytesMost/6))
					}
					return wire.UIBundleActionResult{Toast: p.Action, View: &wire.View{State: p.Values["question"]}, Data: p.Params}, nil
				}
				return extension.ActionResult{Toast: p.Action, View: &extension.View{State: p.Values["question"]}}, nil
			},
		}})
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestWebBundlePrivilegedActionRoutesBindBackendAndRate(t *testing.T) {
	testWebBundlePrivilegedActionRoutes(t, false)
}

func TestWebBundleSingleOwnerPrivilegedActions(t *testing.T) {
	testWebBundlePrivilegedActionRoutes(t, true)
}

func testWebBundlePrivilegedActionRoutes(t *testing.T, personal bool) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fixture uses a shell launcher")
	}
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.Token = "fixture-master-token"
	if personal {
		h.public.mu.Lock()
		h.public.id = randomToken()
		h.public.mu.Unlock()
	} else if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	ownerToken := randomToken()
	device := "dev_" + hashToken(ownerToken)[:12]
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: device, Role: roleFull, Name: "Fixture device", Kind: "ios"}, hashToken(ownerToken)); err != nil {
		t.Fatal(err)
	}
	if !personal {
		owner, err := store.CreateOwnerSubject(ctx, h.hubID(), "Fixture owner", "fixture-admin", "Test enrollment")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnrollOwner(ctx, h.hubID(), device, owner.Subject, "fixture-admin", "Test enrollment", 0); err != nil {
			t.Fatal(err)
		}
	}
	webBundleManager(t, h, srv, assistantwire.AssistantID)

	const base = "/api/v1/extensions/fixture-privileged"
	const ownerPath = base + "/-/web-bundles/page"
	const actionPath = base + "/web-bundles/page/actions/"
	const queryPath = base + "/web-bundles/page/queries/"
	const entry = `<button id="solve">Solve</button><script src="local.js"></script><link rel="stylesheet" href="local.css">`
	const script = `document.getElementById("solve").addEventListener("click", () => persona.invokeAction("solve", {}))`
	const style = `button { font-weight: bold }`
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("web/privileged/page/index.html", entry, 0o600)
	write("web/privileged/page/local.js", script, 0o600)
	write("web/privileged/page/local.css", style, 0o600)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_WEB_BUNDLE_BACKEND=1 exec %q -test.run=^TestWebBundlePrivilegedBackendProcess$\n", self)
	write("bin/backend", launcher, 0o700)
	manifest := fmt.Sprintf(`{"manifest_version":1,"id":"fixture-privileged","name":"Fixture extension","version":"1.0.0",
		"engines":{"plugin_protocol":1},"runtime":{"command":{%q:"bin/backend"}},"activation_events":["on_startup"],"clients":["web","ios"],
		"contributes":{"ui":[{"id":"page","title":"Custom page","placement":"extension_page","clients":["web"],"fallback_ui":"standard",
		"web_bundle":{"tier":"privileged","entry":"index.html","allowed_actions":["solve","reset","unlock","copy"],"allowed_queries":["read","profile","limit","overflow","missing"],"action_metadata":{"reset":{"destructive":true},"unlock":{"verify":"biometric"},"copy":{"verify":"biometric_or_confirm"}},"files":[
		{"path":"index.html","sha256":"%x","bytes":%d},{"path":"local.css","sha256":"%x","bytes":%d},{"path":"local.js","sha256":"%x","bytes":%d}]}},
		{"id":"standard","title":"Standard page","placement":"nav_page"}]}}`, runtime.GOOS+"-"+runtime.GOARCH,
		sha256.Sum256([]byte(entry)), len(entry), sha256.Sum256([]byte(style)), len(style), sha256.Sum256([]byte(script)), len(script))
	write(extension.ManifestFile, manifest, 0o600)
	addDev := func() {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"dir": dir})
		r := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/-/dev", bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		r.Header.Set(ManagerHeader, assistantwire.AssistantID)
		w := httptest.NewRecorder()
		h.routes().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("AddDev: %d %s", w.Code, w.Body)
		}
	}
	addDev()
	clientPlatform := ""
	request := func(method, path string, body any) (int, string) {
		t.Helper()
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		r.Header = http.Header{"Authorization": {"Bearer " + ownerToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Accept-Language": {"en"}}
		r.Header.Set(extwire.HeaderDevice, "dev_ffffffffffff")
		r.Header.Set("X-Persona-Client", clientPlatform)
		r.Header.Set(ManagerHeader, assistantwire.AssistantID)
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if strings.Contains(path, "/web-bundles/") && !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
			t.Fatalf("cacheable Web bundle response: %v", resp.Header)
		}
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(out)
	}
	status := func() extwire.WebBundleStatus {
		t.Helper()
		code, body := request(http.MethodGet, ownerPath, nil)
		var s extwire.WebBundleStatus
		if code != http.StatusOK || json.Unmarshal([]byte(body), &s) != nil {
			t.Fatalf("status: %d %s", code, body)
		}
		return s
	}
	enable := func() extwire.WebBundleStatus {
		t.Helper()
		s := status()
		if s.State != extwire.WebBundlePendingOwner || s.Grant != nil {
			t.Fatalf("expected a single owner decision: %+v", s)
		}
		if code, body := request(http.MethodPost, ownerPath+"/authorize", s.WebBundleIntent); code != http.StatusOK {
			t.Fatalf("authorize: %d %s", code, body)
		}
		return status()
	}

	const discovery = "/api/v1/extensions/-/ui?platform="
	if code, body := request(http.MethodGet, discovery+"web", nil); code != http.StatusOK ||
		!strings.Contains(body, `"id":"page","title":"Custom page","placement":"extension_page"`) ||
		!strings.Contains(body, `"web_bundle":{"tier":"privileged","entry":"index.html"},"fallback_ui":"standard"`) {
		t.Fatalf("Web discovery of custom page: %d %s", code, body)
	}
	if code, body := request(http.MethodGet, discovery+"web&placement=nav_page", nil); code != http.StatusOK ||
		!strings.Contains(body, `"id":"standard"`) || strings.Contains(body, `"id":"page"`) {
		t.Fatalf("sidebar discovery: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, base+"/-/ui/standard?platform=web", json.RawMessage(`{"context":{"ui_version":3}}`)); code != http.StatusOK ||
		!strings.Contains(body, `"push":{"ui":"page"}`) {
		t.Fatalf("parent view pushing a custom subpage: %d %s", code, body)
	}
	if code, body := request(http.MethodGet, discovery+"ios", nil); code != http.StatusOK ||
		strings.Contains(body, `"web_bundle"`) || !strings.Contains(body, `"id":"page"`) || !strings.Contains(body, `"id":"standard"`) {
		t.Fatalf("iOS discovery of fallback: %d %s", code, body)
	}
	for _, platform := range []string{"ios", "web"} {
		if code, body := request(http.MethodPost, base+"/-/ui/page?platform="+platform, struct{}{}); code != http.StatusOK ||
			!strings.Contains(body, `"title":"Standard page"`) {
			t.Fatalf("declarative %s alias must never dispatch the custom contribution: %d %s", platform, code, body)
		}
	}

	initial := enable()
	if !slices.Equal(initial.AllowedQueries, []string{"limit", "missing", "overflow", "profile", "read"}) {
		t.Fatalf("query contract lost from owner status: %+v", initial)
	}
	structured := json.RawMessage(`{"ids":[1,2],"enabled":false}`)
	query := extwire.WebBundleDataQueryRequest{WebBundleInstance: initial.Instance(), Params: structured}
	code, body := request(http.MethodPost, queryPath+"profile?platform=ios", query)
	var response extwire.WebBundleDataQueryResponse
	var received wire.UIQueryParams
	if code != http.StatusOK || json.Unmarshal([]byte(body), &response) != nil || json.Unmarshal(response.Data, &received) != nil ||
		received.Contribution != "page" || received.Query != "profile" || received.Platform != "ios" || string(received.ViewerDeviceID) != device ||
		received.Locale != "en" || received.Placement != "extension_page" || received.Size != "full" || received.UIVersion != extension.UIVersion || !bytes.Equal(received.Params, structured) {
		t.Fatalf("gesture-free query with host context: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, queryPath+"solve", query); code != http.StatusForbidden || !strings.Contains(body, "web_bundle_query_forbidden") {
		t.Fatalf("action used as a query: %d %s", code, body)
	}
	if !personal {
		bounded := query
		bounded.Params = json.RawMessage(`""`)
		empty, _ := json.Marshal(bounded)
		bounded.Params, _ = json.Marshal(strings.Repeat("x", extwire.WebBundleQueryRequestBytesMost-len(empty)))
		if code, body := request(http.MethodPost, queryPath+"read", bounded); code != http.StatusOK || body != `{"data":`+string(bounded.Params)+`}` {
			t.Fatalf("exact query request limit: %d (%d bytes)", code, len(body))
		}
		bounded.Params, _ = json.Marshal(strings.Repeat("x", extwire.WebBundleQueryRequestBytesMost-len(empty)+1))
		if code, body := request(http.MethodPost, queryPath+"read", bounded); code != http.StatusBadRequest {
			t.Fatalf("oversized query: %d (%d bytes)", code, len(body))
		}
		if code, body := request(http.MethodPost, queryPath+"limit", query); code != http.StatusOK || len(body) != extwire.WebBundleQueryResponseBytesMost {
			t.Fatalf("exact query response limit: %d (%d bytes)", code, len(body))
		}
		for _, name := range []string{"overflow", "missing"} {
			if code, body := request(http.MethodPost, queryPath+name, query); code != http.StatusBadGateway || !strings.Contains(body, "web_bundle_query_failed") {
				t.Fatalf("invalid %s response: %d (%d bytes)", name, code, len(body))
			}
		}
	}
	if code, body := request(http.MethodGet, base+"/web-bundles/page/payload?digest="+string(initial.Digest), nil); code != http.StatusOK {
		t.Fatalf("privileged payload: %d %s", code, body)
	} else {
		var bundle extwire.WebBundlePayload
		if json.Unmarshal([]byte(body), &bundle) != nil || bundle.HTML != entry || bundle.Resources.Scripts["local.js"] != script ||
			bundle.Resources.Styles["local.css"] != style {
			t.Fatalf("incomplete local resources: %s", body)
		}
	}
	valid := extwire.WebBundleActionRequest{WebBundleInstance: initial.Instance(), UserGesture: true, Payload: map[string]string{"question": "example input"}}
	viewer := valid
	viewer.Payload = map[string]string{"question": "viewer"}
	checkViewer := func(query, platform, id string) {
		t.Helper()
		code, body := request(http.MethodPost, actionPath+"solve"+query, viewer)
		var result extwire.WebBundleActionResponse
		if code != http.StatusOK || json.Unmarshal([]byte(body), &result) != nil || result.Toast != platform || string(result.State) != id {
			t.Fatalf("expected platform %q, viewer %q: %d %s", platform, id, code, body)
		}
	}
	checkViewer("", "web", device)
	clientPlatform = "android/1.0"
	checkViewer("", "android", device)
	checkViewer("?platform=ios", "ios", device)
	clientPlatform = ""
	for _, tc := range []struct {
		name  string
		alter func(*extwire.WebBundleActionRequest)
	}{
		{"activation", func(in *extwire.WebBundleActionRequest) { in.ActivationID = "another-activation" }},
		{"revision", func(in *extwire.WebBundleActionRequest) { in.PageRevision = "another-revision" }},
		{"grant", func(in *extwire.WebBundleActionRequest) { in.GrantID = "another-grant" }},
		{"digest", func(in *extwire.WebBundleActionRequest) { in.Digest = extwire.PageDigest(strings.Repeat("f", 64)) }},
		{"backend", func(in *extwire.WebBundleActionRequest) {
			in.BackendArtifactDigest = extwire.PageDigest(strings.Repeat("f", 64))
		}},
	} {
		bad := valid
		tc.alter(&bad)
		if code, body := request(http.MethodPost, queryPath+"read", extwire.WebBundleDataQueryRequest{WebBundleInstance: bad.WebBundleInstance}); code != http.StatusConflict {
			t.Fatalf("stale query %s: %d %s", tc.name, code, body)
		}
		if code, body := request(http.MethodPost, actionPath+"solve", bad); code != http.StatusConflict {
			t.Fatalf("stale %s: %d %s", tc.name, code, body)
		}
	}
	missingGesture := valid
	missingGesture.Params = structured
	missingGesture.UserGesture = false
	if code, body := request(http.MethodPost, actionPath+"solve", missingGesture); code != http.StatusForbidden || !strings.Contains(body, "web_bundle_gesture_required") {
		t.Fatalf("missing gesture: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, actionPath+"anything", valid); code != http.StatusForbidden || !strings.Contains(body, "web_bundle_action_forbidden") {
		t.Fatalf("unlisted action: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, actionPath+"reset", valid); code != http.StatusForbidden || !strings.Contains(body, "web_bundle_confirmation_required") {
		t.Fatalf("missing confirmation: %d %s", code, body)
	}
	oversized := valid
	oversized.Payload = map[string]string{"question": strings.Repeat("a", extwire.WebBundleActionBytesMost)}
	if code, body := request(http.MethodPost, actionPath+"solve", oversized); code != http.StatusBadRequest {
		t.Fatalf("oversized action: %d %s", code, body)
	}
	approved := valid
	approved.Confirmed = true
	if code, body := request(http.MethodPost, actionPath+"reset", approved); code != http.StatusOK ||
		!strings.Contains(body, `"toast":"reset"`) || !strings.Contains(body, `"state":"example input"`) {
		t.Fatalf("RPC action dispatch: %d %s", code, body)
	}
	if !personal {
		input := valid
		input.Params = structured
		if code, body := request(http.MethodPost, actionPath+"solve", input); code != http.StatusOK || body != `{"toast":"solve","state":"example input","data":`+string(structured)+`}` {
			t.Fatalf("combined action input: %d %s", code, body)
		}
		input.Payload = nil
		if code, body := request(http.MethodPost, actionPath+"solve", input); code != http.StatusOK || body != `{"toast":"solve","data":`+string(structured)+`}` {
			t.Fatalf("params-only action: %d %s", code, body)
		}
		input.Payload = map[string]string{"question": "overflow"}
		if code, body := request(http.MethodPost, actionPath+"solve", input); code != http.StatusBadGateway || !strings.Contains(body, "web_bundle_action_failed") {
			t.Fatalf("oversized action response: %d (%d bytes)", code, len(body))
		}
	}
	if personal {
		browser := ownerToken
		ownerToken = h.cfg.Token
		checkViewer("", "web", "")
		if code, body := request(http.MethodPost, actionPath+"solve", valid); code != http.StatusOK || !strings.Contains(body, `"toast":"solve"`) {
			t.Fatalf("Hub token using the same personal grant: %d %s", code, body)
		}
		ownerToken = browser
	}
	write(extension.ManifestFile, strings.Replace(manifest, `"reset":{"destructive":true},`, "", 1), 0o600)
	addDev()
	policyUpdate := status()
	if policyUpdate.State != extwire.WebBundlePendingOwner || policyUpdate.Grant != nil ||
		policyUpdate.Digest == initial.Digest || policyUpdate.ActivationID == initial.ActivationID ||
		policyUpdate.PageRevision == initial.PageRevision || policyUpdate.BackendArtifactDigest != initial.BackendArtifactDigest {
		t.Fatalf("weaker confirmation did not require owner consent: %+v", policyUpdate)
	}
	enabledPolicy := enable()
	if code, body := request(http.MethodPost, actionPath+"reset", valid); code != http.StatusConflict || !strings.Contains(body, extwire.CodeWebBundleStale) {
		t.Fatalf("an earlier grant survived a confirmation-only upgrade: %d %s", code, body)
	}
	valid.WebBundleInstance = enabledPolicy.Instance()
	testWebBundleProtectedCopy(t, request, base, enabledPolicy)
	write("bin/backend", launcher+"# changed artifact\n", 0o700)
	query.WebBundleInstance = enabledPolicy.Instance()
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusConflict {
		t.Fatalf("query against modified backend: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, actionPath+"solve", valid); code != http.StatusConflict {
		t.Fatalf("changed on-disk backend: %d %s", code, body)
	}
	addDev()
	upgraded := status()
	if upgraded.State != extwire.WebBundleEnabled || upgraded.Grant == nil || upgraded.Grant.ID == enabledPolicy.Grant.ID ||
		upgraded.Digest == enabledPolicy.Digest || upgraded.BackendArtifactDigest == enabledPolicy.BackendArtifactDigest {
		t.Fatalf("a backend-only upgrade did not rotate the grant: %+v", upgraded)
	}
	if code, body := request(http.MethodPost, actionPath+"solve", valid); code != http.StatusConflict {
		t.Fatalf("stale action after fresh authorization: %d %s", code, body)
	}
	valid.WebBundleInstance = upgraded.Instance()
	query.WebBundleInstance = upgraded.Instance()
	for range 32 {
		if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusOK {
			t.Fatalf("within query rate: %d %s", code, body)
		}
	}
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusTooManyRequests || !strings.Contains(body, "web_bundle_query_rate_limited") {
		t.Fatalf("query rate limit: %d %s", code, body)
	}
	for range 8 {
		if code, body := request(http.MethodPost, actionPath+"solve", valid); code != http.StatusOK {
			t.Fatalf("action within the page rate: %d %s", code, body)
		}
	}
	if code, body := request(http.MethodPost, actionPath+"solve", valid); code != http.StatusTooManyRequests {
		t.Fatalf("page rate limit: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, ownerPath+"/revoke", upgraded.WebBundleIntent); code != http.StatusOK {
		t.Fatalf("revoke: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, actionPath+"solve", valid); code != http.StatusConflict {
		t.Fatalf("revoked action: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusConflict {
		t.Fatalf("revoked query: %d %s", code, body)
	}
}

func TestWebBundleInPlaceBackendReplacementReconcilesAndRequiresReapproval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture uses a shell launcher")
	}
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.Token = "fixture-master-token"
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	ownerToken := randomToken()
	device := "dev_" + hashToken(ownerToken)[:12]
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: device, Role: roleFull, Name: "Fixture device", Kind: "ios"}, hashToken(ownerToken)); err != nil {
		t.Fatal(err)
	}
	owner, err := store.CreateOwnerSubject(ctx, h.hubID(), "Fixture owner", "fixture-admin", "Test enrollment")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, h.hubID(), device, owner.Subject, "fixture-admin", "Test enrollment", 0); err != nil {
		t.Fatal(err)
	}
	webBundleManager(t, h, srv, assistantwire.AssistantID)

	const base = "/api/v1/extensions/fixture-privileged"
	const ownerPath = base + "/-/web-bundles/page"
	const queryPath = base + "/web-bundles/page/queries/"
	const entry = `<button id="solve">Solve</button>`
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("web/privileged/page/index.html", entry, 0o600)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_WEB_BUNDLE_BACKEND=1 exec %q -test.run=^TestWebBundlePrivilegedBackendProcess$\n", self)
	write("bin/backend", launcher, 0o700)
	manifest := fmt.Sprintf(`{"manifest_version":1,"id":"fixture-privileged","name":"Fixture extension","version":"1.0.0",
		"engines":{"plugin_protocol":1},"runtime":{"command":{%q:"bin/backend"}},"activation_events":["on_startup"],"clients":["web"],
		"contributes":{"ui":[{"id":"page","title":"Custom page","placement":"extension_page","clients":["web"],
		"web_bundle":{"tier":"privileged","entry":"index.html","allowed_actions":["solve"],"allowed_queries":["read"],"files":[
		{"path":"index.html","sha256":"%x","bytes":%d}]}}]}}`, runtime.GOOS+"-"+runtime.GOARCH,
		sha256.Sum256([]byte(entry)), len(entry))
	write(extension.ManifestFile, manifest, 0o600)

	devBody, _ := json.Marshal(map[string]string{"dir": dir})
	devReq := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/-/dev", bytes.NewReader(devBody))
	devReq.RemoteAddr = "127.0.0.1:12345"
	devReq.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	devReq.Header.Set(ManagerHeader, assistantwire.AssistantID)
	devW := httptest.NewRecorder()
	h.routes().ServeHTTP(devW, devReq)
	if devW.Code != http.StatusOK {
		t.Fatalf("AddDev: %d %s", devW.Code, devW.Body)
	}

	request := func(method, path string, body any) (int, string) {
		t.Helper()
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		r.Header = http.Header{"Authorization": {"Bearer " + ownerToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Accept-Language": {"en"}}
		r.Header.Set(ManagerHeader, assistantwire.AssistantID)
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(out)
	}
	getStatus := func() extwire.WebBundleStatus {
		t.Helper()
		code, body := request(http.MethodGet, ownerPath, nil)
		var s extwire.WebBundleStatus
		if code != http.StatusOK || json.Unmarshal([]byte(body), &s) != nil {
			t.Fatalf("GET status: %d %s", code, body)
		}
		return s
	}

	// 1. Initial owner approval and working runtime query.
	pending := getStatus()
	if pending.State != extwire.WebBundlePendingOwner || pending.Grant != nil {
		t.Fatalf("expected initial pending status: %+v", pending)
	}
	code, body := request(http.MethodPost, ownerPath+"/authorize", pending.WebBundleIntent)
	var initial extwire.WebBundleStatus
	if code != http.StatusOK || json.Unmarshal([]byte(body), &initial) != nil || initial.Grant == nil {
		t.Fatalf("initial authorize: %d %s", code, body)
	}
	query := extwire.WebBundleDataQueryRequest{WebBundleInstance: initial.Instance(), Params: json.RawMessage(`{"ok":true}`)}
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusOK || body != `{"data":{"ok":true}}` {
		t.Fatalf("initial runtime query: %d %s", code, body)
	}

	// 2. Replace the backend binary on disk in place WITHOUT calling AddDev/SetEnabled.
	write("bin/backend", launcher+"# in-place updated binary\n", 0o700)

	// Runtime query must immediately reject with 409 web_bundle_stale.
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusConflict || !strings.Contains(body, extwire.CodeWebBundleStale) {
		t.Fatalf("runtime query after in-place binary replacement: %d %s", code, body)
	}

	// Stale POST /authorize with old {digest, page_revision} must NEVER return 200 with the old grant_id.
	if code, body := request(http.MethodPost, ownerPath+"/authorize", initial.WebBundleIntent); code != http.StatusConflict || !strings.Contains(body, extwire.CodeWebBundleStale) {
		t.Fatalf("stale POST /authorize must return 409 web_bundle_stale: %d %s", code, body)
	}

	// GET status must expose the newly reconciled digest/revision as pending explicit owner approval (never auto-granted, even on repeat GETs).
	var refreshed extwire.WebBundleStatus
	for i := range 2 {
		refreshed = getStatus()
		if refreshed.State != extwire.WebBundlePendingOwner || refreshed.Grant != nil || !refreshed.Revoked {
			t.Fatalf("GET #%d after in-place replacement must require explicit owner approval: %+v", i+1, refreshed)
		}
		if refreshed.Digest == initial.Digest || refreshed.PageRevision == initial.PageRevision ||
			refreshed.BackendArtifactDigest == initial.BackendArtifactDigest {
			t.Fatalf("GET #%d did not advance digest/revision/backend: before=%+v after=%+v", i+1, initial, refreshed)
		}
	}

	// Runtime query with the old grant must still be rejected before owner re-approves.
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusConflict {
		t.Fatalf("old grant must remain rejected before re-approval: %d %s", code, body)
	}

	// 3. Owner explicitly approves the NEW digest/revision -> brand-new grant_id on the first click -> runtime query succeeds with 200.
	code, body = request(http.MethodPost, ownerPath+"/authorize", refreshed.WebBundleIntent)
	var reenabled extwire.WebBundleStatus
	if code != http.StatusOK || json.Unmarshal([]byte(body), &reenabled) != nil ||
		reenabled.State != extwire.WebBundleEnabled || reenabled.Grant == nil || reenabled.Grant.ID == initial.Grant.ID {
		t.Fatalf("fresh POST /authorize must mint a new grant_id: %d %s", code, body)
	}
	query.WebBundleInstance = reenabled.Instance()
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusOK || body != `{"data":{"ok":true}}` {
		t.Fatalf("runtime query with new grant must succeed: %d %s", code, body)
	}

	// 4. If the on-disk binary disappears, GET and POST /authorize must fail closed with 409 web_bundle_stale (never 200 with stale grant).
	if err := os.Remove(filepath.Join(dir, "bin", "backend")); err != nil {
		t.Fatal(err)
	}
	if code, body := request(http.MethodGet, ownerPath, nil); code != http.StatusConflict || !strings.Contains(body, extwire.CodeWebBundleStale) {
		t.Fatalf("GET with missing backend binary must return 409 web_bundle_stale: %d %s", code, body)
	}
	if code, body := request(http.MethodPost, ownerPath+"/authorize", reenabled.WebBundleIntent); code != http.StatusConflict || !strings.Contains(body, extwire.CodeWebBundleStale) {
		t.Fatalf("POST /authorize with missing backend binary must return 409 web_bundle_stale: %d %s", code, body)
	}
}

func TestWebBundleRestartBeforeGetAfterSignedBinarySwapRequiresReapproval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture uses a shell launcher")
	}
	h, srv, store := newBusHub(t)
	ctx := t.Context()
	h.cfg.Token = "fixture-master-token"
	if err := h.initHubID(ctx); err != nil {
		t.Fatal(err)
	}
	ownerToken := randomToken()
	device := "dev_" + hashToken(ownerToken)[:12]
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: device, Role: roleFull, Name: "Fixture device", Kind: "ios"}, hashToken(ownerToken)); err != nil {
		t.Fatal(err)
	}
	owner, err := store.CreateOwnerSubject(ctx, h.hubID(), "Fixture owner", "fixture-admin", "Test enrollment")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollOwner(ctx, h.hubID(), device, owner.Subject, "fixture-admin", "Test enrollment", 0); err != nil {
		t.Fatal(err)
	}

	mgrStore, err := db.Open(ctx, os.Getenv("PERSONA_TEST_DATABASE_URL"), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgrStore.Close)
	const extID = "fixture-privileged"
	t.Cleanup(func() {
		_ = mgrStore.DeleteExtension(context.Background(), extID)
		_ = mgrStore.PutSetting(context.Background(), "extension_sandbox", map[string]any{"seeded": true})
	})
	_ = mgrStore.DeleteExtension(ctx, extID)
	// Test backend process launches the Go test executable outside the package directory.
	if err := mgrStore.PutSetting(ctx, "extension_sandbox", map[string]any{"seeded": true, "on": map[string]bool{extID: false}}); err != nil {
		t.Fatal(err)
	}

	mgrDir := t.TempDir()
	extRoot := filepath.Join(mgrDir, "extensions")
	pkgDir := t.TempDir()
	const entry = `<button id="solve">Solve</button>`
	writeFile := func(root, name, content string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_WEB_BUNDLE_BACKEND=1 exec %q -test.run=^TestWebBundlePrivilegedBackendProcess$\n", self)
	writeFile(pkgDir, "web/privileged/page/index.html", entry, 0o600)
	writeFile(pkgDir, "bin/backend", launcher, 0o700)
	manifest := fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":"Fixture signed","version":"1.0.0",
		"engines":{"plugin_protocol":1},"runtime":{"command":{%q:"bin/backend"}},"activation_events":["on_startup"],"clients":["web"],
		"contributes":{"ui":[{"id":"page","title":"Custom page","placement":"extension_page","clients":["web"],
		"web_bundle":{"tier":"privileged","entry":"index.html","allowed_actions":["solve"],"allowed_queries":["read"],"files":[
		{"path":"index.html","sha256":"%x","bytes":%d}]}}]}}`,
		extID, runtime.GOOS+"-"+runtime.GOARCH, sha256.Sum256([]byte(entry)), len(entry))
	writeFile(pkgDir, extension.ManifestFile, manifest, 0o600)

	// Seed a real signed market record in Postgres so Manager verifies the package's signed provenance on load.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	marketKey := extension.FormatSigningKey(pub)
	marketKeyID := extension.KeyID(pub)
	catalogPayload, _ := json.Marshal(map[string]any{"market_version": 1, "name": "Signed fixture market", "extensions": []any{}})
	signedCatalog, err := extension.SignCatalog(catalogPayload, priv)
	if err != nil {
		t.Fatal(err)
	}
	const marketID = "fixture-signed-market"
	now := time.Now().UTC()
	if err := mgrStore.PutExtensionMarket(ctx, extension.MarketRecord{
		ID:          marketID,
		Spec:        "https://market.example.com/signed/",
		Name:        "Signed fixture market",
		TrustedKeys: []string{marketKey},
		Signature:   extension.MarketSignature{State: extension.SigSigned, KeyID: marketKeyID},
		Index:       signedCatalog,
		AddedAt:     now,
		FetchedAt:   &now,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgrStore.DeleteExtensionMarket(context.Background(), marketID) })

	// Install the package and mark it signed by that market with its real PackageDigest and persisted BackendArtifactDigest.
	seedReg := extension.NewRegistry(extRoot, mgrStore, nil, 0)
	pv, err := seedReg.Preview(ctx, pkgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	installed, err := seedReg.Install(ctx, pv.ID, pv.Digest, "test")
	if err != nil {
		t.Fatal(err)
	}
	signedRow := installed.Record
	signedRow.Origin = extension.MarketOrigin(marketID, extID)
	signedRow.MarketKey = marketKey
	if err := mgrStore.PutExtension(ctx, signedRow); err != nil {
		t.Fatal(err)
	}

	startManager := func() func() {
		t.Helper()
		token := busToken(t, h, assistantwire.AssistantID, assistantwire.AssistantID)
		var mgr atomic.Pointer[extmgr.Manager]
		peer := dialRawBusWith(t, srv, token, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			if m := mgr.Load(); m != nil {
				if out, handled, err := m.Request(ctx, method, params); handled {
					return out, err
				}
			}
			return nil, errors.New("unexpected manager call")
		})
		m := extmgr.New(extmgr.Options{
			Dir:       mgrDir,
			Config:    &extmgr.Config{},
			Store:     mgrStore,
			ManagerID: assistantwire.AssistantID,
			Hub:       peer.peer,
			Modules:   moduleswitch.Off(moduleswitch.Modules("builtinext.RegisterStandard")...),
			DialRelay: func(ctx context.Context, q string) (*websocket.Conn, error) {
				return bus.DialAt(ctx, srv.URL, token, srv.Client(), devicewire.RelayPath, q)
			},
		})
		mgr.Store(m)
		runCtx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- m.Run(runCtx) }()
		select {
		case <-m.Started():
		case <-time.After(10 * time.Second):
			t.Fatal("manager did not start")
		}
		if err := peer.call("manager.hello", map[string]string{"id": assistantwire.AssistantID}, nil); err != nil {
			t.Fatal(err)
		}
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("manager stop: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("manager did not stop")
			}
			_ = peer.ws.CloseNow()
		}
		t.Cleanup(stop)
		return stop
	}

	request := func(method, path string, body any) (int, string) {
		t.Helper()
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		r.Header = http.Header{"Authorization": {"Bearer " + ownerToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Accept-Language": {"en"}}
		r.Header.Set(ManagerHeader, assistantwire.AssistantID)
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(out)
	}

	const base = "/api/v1/extensions/" + extID
	const ownerPath = base + "/-/web-bundles/page"
	const queryPath = base + "/web-bundles/page/queries/"

	// 1. Start Manager #1: signed page is verified, owner authorizes it, and runtime query succeeds.
	stopFirst := startManager()
	code, body := request(http.MethodGet, ownerPath, nil)
	var firstPending extwire.WebBundleStatus
	if code != http.StatusOK || json.Unmarshal([]byte(body), &firstPending) != nil ||
		firstPending.Provenance != extwire.WebBundleThirdPartySigned ||
		firstPending.Publisher != marketKeyID ||
		firstPending.State != extwire.WebBundlePendingOwner || firstPending.Grant != nil {
		t.Fatalf("expected signed pending status before initial authorize: %d %s", code, body)
	}
	code, body = request(http.MethodPost, ownerPath+"/authorize", firstPending.WebBundleIntent)
	var initial extwire.WebBundleStatus
	if code != http.StatusOK || json.Unmarshal([]byte(body), &initial) != nil ||
		initial.Provenance != extwire.WebBundleThirdPartySigned ||
		initial.State != extwire.WebBundleEnabled || initial.Grant == nil {
		t.Fatalf("expected signed enabled status after initial authorize: %d %s", code, body)
	}
	query := extwire.WebBundleDataQueryRequest{WebBundleInstance: initial.Instance(), Params: json.RawMessage(`{"ok":true}`)}
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusOK || body != `{"data":{"ok":true}}` {
		t.Fatalf("initial runtime query: %d %s", code, body)
	}

	// 2. Stop Manager #1, replace binary A with binary B on disk in place, and restart Manager #2 BEFORE any GET.
	stopFirst()
	writeFile(installed.Dir, "bin/backend", launcher+"# swapped on disk before manager restart\n", 0o700)
	stopSecond := startManager()
	defer stopSecond()

	// Runtime query with the old grant must fail closed with 409 web_bundle_stale.
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusConflict || !strings.Contains(body, extwire.CodeWebBundleStale) {
		t.Fatalf("old grant must be rejected after restart: %d %s", code, body)
	}

	// GET status must show unsigned downgrade + pending explicit owner approval (NEVER auto-granted HTTP 200 with verified signature).
	var pending extwire.WebBundleStatus
	for i := range 2 {
		code, body = request(http.MethodGet, ownerPath, nil)
		if code != http.StatusOK || json.Unmarshal([]byte(body), &pending) != nil {
			t.Fatalf("GET #%d after restart: %d %s", i+1, code, body)
		}
		if pending.Provenance != extwire.WebBundleUnsigned || pending.Publisher != "unsigned" ||
			pending.State != extwire.WebBundlePendingOwner || pending.Grant != nil || !pending.Revoked {
			t.Fatalf("GET #%d after restart must downgrade to unsigned and demand explicit owner re-approval: %+v", i+1, pending)
		}
		if pending.BackendArtifactDigest == initial.BackendArtifactDigest ||
			pending.Digest == initial.Digest || pending.PageRevision == initial.PageRevision {
			t.Fatalf("GET #%d did not advance digest/revision/backend: before=%+v after=%+v", i+1, initial, pending)
		}
	}

	// 3. Explicit owner approval on the NEW unsigned digest/revision mints a fresh grant and unblocks runtime queries.
	code, body = request(http.MethodPost, ownerPath+"/authorize", pending.WebBundleIntent)
	var reapproved extwire.WebBundleStatus
	if code != http.StatusOK || json.Unmarshal([]byte(body), &reapproved) != nil ||
		reapproved.Provenance != extwire.WebBundleUnsigned ||
		reapproved.State != extwire.WebBundleEnabled || reapproved.Grant == nil || reapproved.Grant.ID == initial.Grant.ID {
		t.Fatalf("explicit re-approval after restart must mint a new unsigned grant: %d %s", code, body)
	}
	query.WebBundleInstance = reapproved.Instance()
	if code, body := request(http.MethodPost, queryPath+"read", query); code != http.StatusOK || body != `{"data":{"ok":true}}` {
		t.Fatalf("runtime query with re-approved grant must succeed: %d %s", code, body)
	}
}

func testWebBundleProtectedCopy(t *testing.T, request func(string, string, any) (int, string), base string, status extwire.WebBundleStatus) {
	t.Helper()
	contract, _ := json.Marshal(status.ActionContract)
	if !bytes.Contains(contract, []byte(`"biometric_actions":["unlock"]`)) || !bytes.Contains(contract, []byte(`"biometric_or_confirm_actions":["copy"]`)) {
		t.Fatalf("verification policy missing from status: %s", contract)
	}
	root := base + "/web-bundles/page/"
	input := extwire.WebBundleActionRequest{WebBundleInstance: status.Instance(), UserGesture: true}
	for _, test := range []struct {
		action    string
		confirmed bool
		method    extwire.WebBundleVerificationMethod
		code      string
	}{
		{"unlock", false, extwire.WebBundleBiometric, "web_bundle_biometric_required"},
		{"unlock", true, "", "web_bundle_biometric_required"},
		{"unlock", true, extwire.WebBundleOwnerConfirm, "web_bundle_biometric_required"},
		{"copy", false, extwire.WebBundleOwnerConfirm, "web_bundle_confirmation_required"},
		{"copy", true, "", "web_bundle_confirmation_required"},
		{"copy", true, "future", "web_bundle_confirmation_required"},
	} {
		input.Confirmed, input.VerificationMethod = test.confirmed, test.method
		if code, body := request(http.MethodPost, root+"actions/"+test.action, input); code != http.StatusForbidden || !strings.Contains(body, test.code) {
			t.Fatalf("verification failure for %+v: %d", test, code)
		}
	}
	input.Confirmed, input.VerificationMethod = true, extwire.WebBundleBiometric
	if code, _ := request(http.MethodPost, root+"actions/unlock", input); code != http.StatusOK {
		t.Fatalf("biometrics refused: %d", code)
	}
	for _, method := range []extwire.WebBundleVerificationMethod{extwire.WebBundleBiometric, extwire.WebBundleOwnerConfirm} {
		input.VerificationMethod = method
		code, body := request(http.MethodPost, root+"actions/copy", input)
		var reply extwire.WebBundleActionResponse
		if code != http.StatusOK || strings.Contains(body, "sample-private-value") || json.Unmarshal([]byte(body), &reply) != nil || reply.ProtectedCopy == nil || len(reply.ProtectedCopy.Ref) != 32 || reply.ProtectedCopy.ExpiresAt.IsZero() {
			t.Fatalf("expected only a protected reference: %d", code)
		}
		path := root + "copy-refs/" + reply.ProtectedCopy.Ref + "/consume"
		wrong := input.WebBundleInstance
		wrong.PageRevision = "stale"
		if code, _ := request(http.MethodPost, path, wrong); code != http.StatusConflict {
			t.Fatalf("wrong instance: %d", code)
		}
		code, body = request(http.MethodPost, path, input.WebBundleInstance)
		var result extwire.WebBundleCopyRefConsumeResponse
		if code != http.StatusOK || json.Unmarshal([]byte(body), &result) != nil || !result.Sensitive || result.Text != "sample-private-value" || result.ClearAfterSeconds != 30 || result.Label != "Code" || result.Toast != "Copied" {
			t.Fatalf("protected clipboard delivery failed: %d", code)
		}
		if code, body := request(http.MethodPost, path, input.WebBundleInstance); code != http.StatusNotFound || !strings.Contains(body, "web_bundle_copy_ref_gone") {
			t.Fatalf("replayed protected reference: %d", code)
		}
	}
}
