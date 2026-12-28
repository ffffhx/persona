package dispatchmatch

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	SimilarityMax = 12

	closedSubjectMinDice       = 0.35
	disjointPathSubjectMinDice = 0.45
	disjointPathMinShared      = 2
)

// Generic universal stopwords (function words + boilerplate engineering/task verbs and nouns)
// that carry no deliverable-specific intent across users or repositories.
var similarityLatinStopwords = map[string]struct{}{
	"about": {}, "add": {}, "added": {}, "adding": {}, "after": {}, "again": {}, "all": {}, "also": {},
	"and": {}, "another": {}, "any": {}, "are": {}, "before": {}, "bug": {}, "bugs": {}, "build": {},
	"can": {}, "change": {}, "changed": {}, "changes": {}, "check": {}, "checked": {}, "checking": {},
	"clean": {}, "cleanup": {}, "code": {}, "create": {}, "created": {}, "current": {}, "data": {},
	"debug": {}, "delete": {}, "deleted": {}, "different": {}, "does": {}, "done": {}, "each": {},
	"edit": {}, "edited": {}, "ensure": {}, "error": {}, "errors": {}, "existing": {}, "fail": {},
	"failed": {}, "failure": {}, "feature": {}, "file": {}, "files": {}, "find": {}, "fix": {},
	"fixed": {}, "fixes": {}, "fixing": {}, "follow": {}, "followup": {}, "for": {}, "from": {},
	"function": {}, "get": {}, "handle": {}, "has": {}, "have": {}, "help": {}, "how": {},
	"implement": {}, "implemented": {}, "improve": {}, "independent": {}, "inspect": {}, "into": {},
	"investigate": {}, "issue": {}, "issues": {}, "its": {}, "just": {}, "keep": {}, "line": {},
	"list": {}, "local": {}, "logic": {}, "make": {}, "may": {}, "mode": {}, "modify": {}, "more": {},
	"must": {}, "need": {}, "needs": {}, "new": {}, "not": {}, "now": {}, "old": {}, "one": {},
	"only": {}, "onto": {}, "other": {}, "out": {}, "path": {}, "please": {}, "problem": {},
	"project": {}, "refactor": {}, "related": {}, "remove": {}, "removed": {}, "repo": {},
	"repository": {}, "request": {}, "result": {}, "results": {}, "review": {}, "run": {},
	"running": {}, "same": {}, "script": {}, "scripts": {}, "separate": {}, "service": {}, "set": {},
	"should": {}, "show": {}, "some": {}, "start": {}, "state": {}, "status": {}, "step": {},
	"still": {}, "support": {}, "system": {}, "task": {}, "tasks": {}, "test": {}, "testing": {},
	"tests": {}, "than": {}, "that": {}, "the": {}, "their": {}, "them": {}, "then": {}, "there": {},
	"these": {}, "they": {}, "this": {}, "those": {}, "through": {}, "time": {}, "todo": {},
	"tool": {}, "try": {}, "under": {}, "unit": {}, "update": {}, "updated": {}, "updates": {},
	"updating": {}, "use": {}, "used": {}, "user": {}, "using": {}, "validate": {}, "validation": {},
	"verify": {}, "verifying": {}, "want": {}, "was": {}, "were": {}, "what": {}, "when": {},
	"where": {}, "which": {}, "while": {}, "will": {}, "with": {}, "without": {}, "work": {},
	"working": {}, "workspace": {}, "would": {}, "write": {},
}

// i18n-ignore: generic Chinese function and task-action stop-bigrams used solely for overlap noise filtering.
var similarityCJKStopBigrams = func() map[string]struct{} {
	stops := make(map[string]struct{})
	// i18n-ignore: universal Chinese stopwords and generic engineering verbs/nouns.
	for _, w := range strings.Fields(`一下 一些 一个 一起 不过 不能 不要 不是 之前 之后
什么 今天 他们 以及 但是 使用 你们 先看 关于 其他 单独 独立 分别 各自
决定 出现 另外 可以 可能 发生 大家 如果 对于 导致 避免 确保 保持 保留
应该 开始 或者 所以 处理 完成 实现 帮我 情况 我们 修复 问题 脚本 测试
排查 检查 更新 优化 修改 支持 新增 删除 任务 文件 代码 报错 异常 逻辑
功能 验证 确认 重构 清理 补充 完善 调整 分析 定位 改造 编写 撰写 运行
执行 触发 返回 展示 显示 渲染 提示 信息 内容 结果 状态 配置 参数 规则
本地 所有 全部 部分 进行 通过 这个 这些 这样 这里 那个 那些 那样 那里
已经 怎么 因为 选择 方案 还有 希望 目前 当前 已有 原有 之前 继续 相关
直接 看看 知道 自己 觉得 请帮 还是 同时 并且 需要 要求 必须`) {
		stops[w] = struct{}{}
	}
	return stops
}()

var knownTargetFileExts = map[string]struct{}{
	".c": {}, ".cc": {}, ".cfg": {}, ".cjs": {}, ".conf": {}, ".cpp": {}, ".css": {}, ".csv": {},
	".dart": {}, ".env": {}, ".go": {}, ".gradle": {}, ".graphql": {}, ".h": {}, ".hpp": {},
	".html": {}, ".ini": {}, ".java": {}, ".js": {}, ".json": {}, ".jsx": {}, ".kt": {}, ".kts": {},
	".less": {}, ".lua": {}, ".m": {}, ".md": {}, ".mjs": {}, ".mm": {}, ".php": {}, ".pl": {},
	".proto": {}, ".py": {}, ".rb": {}, ".rs": {}, ".scss": {}, ".sh": {}, ".sql": {}, ".svelte": {},
	".swift": {}, ".tf": {}, ".toml": {}, ".ts": {}, ".tsx": {}, ".txt": {}, ".vue": {}, ".xml": {},
	".yaml": {}, ".yml": {}, ".zsh": {},
}

// SimilarityProposal describes the proposed task for overlap candidate ranking and evidence verification.
type SimilarityProposal struct {
	Subject   string
	Body      string
	Repo      string
	Workspace string
	Paths     []string
}

// ProposedText returns the combined text passed to the overlap judge.
func (p SimilarityProposal) ProposedText() string {
	subject := strings.TrimSpace(p.Subject)
	body := strings.TrimSpace(p.Body)
	switch {
	case subject != "" && body != "":
		return subject + "\n" + body
	case subject != "":
		return subject
	default:
		return body
	}
}

type SimilarityCandidate struct {
	id         string
	subject    string
	background string
	repo       string
	workspace  string
	closed     bool
	sameScope  bool
	hasScope   bool
	paths      []string
	rank       float64
}

type similarityChoice struct {
	Number    int    `json:"number"`
	Text      string `json:"text"`
	Workspace string `json:"workspace,omitempty"`
	Status    string `json:"status,omitempty"`
}

// NewSimilarityCandidate constructs an immutable similarity candidate for RankSimilarityCandidates,
// MarshalSimilarityInput, and VerifySimilarityMatch.
func NewSimilarityCandidate(id, subject, background string) SimilarityCandidate {
	return SimilarityCandidate{
		id:         id,
		subject:    subject,
		background: background,
		paths:      ExtractTargetPaths(subject + "\n" + background),
	}
}

// WithScope attaches normalized repository/workspace scope metadata to a candidate.
func (c SimilarityCandidate) WithScope(repo, workspace string, sameScope, hasScope bool) SimilarityCandidate {
	c.repo = cleanScopePath(repo)
	c.workspace = strings.TrimSpace(workspace)
	c.sameScope = sameScope
	c.hasScope = hasScope
	return c
}

// WithClosed marks whether the candidate to-do is already closed.
func (c SimilarityCandidate) WithClosed(closed bool) SimilarityCandidate {
	c.closed = closed
	return c
}

// FormatScopeLabel returns a concise, normalized workspace label ("repo:..." or "cwd:...") for judge context.
func FormatScopeLabel(repo, cwd string) string {
	if r := cleanScopePath(repo); r != "" {
		return "repo:" + r
	}
	if d := cleanScopePath(cwd); d != "" {
		return "cwd:" + d
	}
	return ""
}

// ExtractTargetPaths extracts normalized concrete file/script paths mentioned in text (ignoring URLs and versions).
func ExtractTargetPaths(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("()[]{}<>\"'`,;!?，。、：；！？「」（）《》【】", r)
	})
	for _, raw := range fields {
		tok := strings.Trim(raw, ".:")
		if tok == "" || strings.Contains(tok, "://") || strings.HasPrefix(tok, "http:") || strings.HasPrefix(tok, "https:") {
			continue
		}
		tok = strings.ReplaceAll(tok, "\\", "/")
		// Strip trailing :line or :line:col suffixes.
		if idx := strings.IndexByte(tok, ':'); idx > 0 {
			tok = tok[:idx]
		}
		lower := strings.ToLower(tok)
		ext := path.Ext(lower)
		if _, ok := knownTargetFileExts[ext]; !ok {
			continue
		}
		base := path.Base(lower)
		if base == ext || base == "." || base == "/" {
			continue
		}
		// Reject pure numeric/version tokens like "1.2.3".
		stem := strings.TrimSuffix(base, ext)
		hasLetter := false
		for _, r := range stem {
			if (r >= 'a' && r <= 'z') || unicode.Is(unicode.Han, r) {
				hasLetter = true
				break
			}
		}
		if !hasLetter {
			continue
		}
		cleaned := path.Clean(lower)
		if _, dup := seen[cleaned]; !dup {
			seen[cleaned] = struct{}{}
			out = append(out, cleaned)
		}
	}
	slices.Sort(out)
	return out
}

func disjointTargetPaths(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	bPaths := make(map[string]struct{}, len(b))
	bBases := make(map[string]struct{}, len(b))
	for _, p := range b {
		bPaths[p] = struct{}{}
		bBases[path.Base(p)] = struct{}{}
	}
	for _, p := range a {
		if _, ok := bPaths[p]; ok {
			return false
		}
		if _, ok := bBases[path.Base(p)]; ok {
			return false
		}
	}
	return true
}

// informativeSignals extracts distinct non-stopword whole Latin tokens (>=3 chars) and CJK Han bigrams.
// Using whole Latin tokens avoids spurious prefix/suffix bigram matches between unrelated English words
// (such as "invoice" vs "invalidation" or "exporter" vs "importer"), while CJK bigrams handle unspaced Han text.
func informativeSignals(s string) (latin map[string]struct{}, cjk map[string]struct{}) {
	latin = make(map[string]struct{})
	cjk = make(map[string]struct{})
	var latBuf []rune
	var latHasLetter bool
	flushLat := func() {
		if len(latBuf) >= 3 && latHasLetter {
			tok := string(latBuf)
			if _, stop := similarityLatinStopwords[tok]; !stop {
				latin[tok] = struct{}{}
			}
		}
		latBuf = latBuf[:0]
		latHasLetter = false
	}
	var hanBuf []rune
	flushHan := func() {
		if len(hanBuf) >= 2 {
			for i := 0; i+1 < len(hanBuf); i++ {
				bg := string(hanBuf[i : i+2])
				if _, stop := similarityCJKStopBigrams[bg]; stop {
					continue
				}
				cjk[bg] = struct{}{}
			}
		}
		hanBuf = hanBuf[:0]
	}
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			flushLat()
			hanBuf = append(hanBuf, r)
		case r >= 'A' && r <= 'Z':
			flushHan()
			latBuf = append(latBuf, r+'a'-'A')
			latHasLetter = true
		case r >= 'a' && r <= 'z':
			flushHan()
			latBuf = append(latBuf, r)
			latHasLetter = true
		case r >= '0' && r <= '9':
			flushHan()
			latBuf = append(latBuf, r)
		default:
			flushLat()
			flushHan()
		}
	}
	flushLat()
	flushHan()
	return latin, cjk
}

func intersectSignalSets(aLat, aCJK, bLat, bCJK map[string]struct{}) (sharedLat, sharedCJK []string) {
	for tok := range aLat {
		if _, ok := bLat[tok]; ok {
			sharedLat = append(sharedLat, tok)
		}
	}
	for bg := range aCJK {
		if _, ok := bCJK[bg]; ok {
			sharedCJK = append(sharedCJK, bg)
		}
	}
	return sharedLat, sharedCJK
}

func hasMeaningfulSignalOverlap(sharedLat, sharedCJK []string, subjectDice float64) bool {
	if len(sharedLat) >= 1 || len(sharedCJK) >= 2 {
		return true
	}
	return len(sharedCJK) == 1 && subjectDice >= 0.35
}

// RankSimilarityCandidates filters and ranks candidates by inverse-frequency informative token/bigram overlap against
// proposed, returning at most SimilarityMax candidates in deterministic order.
func RankSimilarityCandidates(proposed string, items []SimilarityCandidate) []SimilarityCandidate {
	return RankSimilarityCandidatesForProposal(SimilarityProposal{
		Subject: proposed,
		Paths:   ExtractTargetPaths(proposed),
	}, items)
}

// RankSimilarityCandidatesForProposal filters and ranks candidates using workspace/repo isolation,
// target-path separation, stopword-filtered subject-intent signals, and stricter closed-task confidence.
func RankSimilarityCandidatesForProposal(proposal SimilarityProposal, items []SimilarityCandidate) []SimilarityCandidate {
	propRepo := cleanScopePath(proposal.Repo)
	propPaths := proposal.Paths
	if len(propPaths) == 0 {
		propPaths = ExtractTargetPaths(proposal.Subject + "\n" + proposal.Body)
	}
	propSubjLat, propSubjCJK := informativeSignals(proposal.Subject)
	propRichSubject := len(propSubjLat) >= 1 || len(propSubjCJK) >= 2
	propFullLat, propFullCJK := informativeSignals(proposal.Subject + "\n" + proposal.Body)
	propIntentLat, propIntentCJK := propSubjLat, propSubjCJK
	if !propRichSubject {
		propIntentLat, propIntentCJK = propFullLat, propFullCJK
	}
	if len(propIntentLat)+len(propIntentCJK) == 0 {
		return nil
	}

	var candidates []SimilarityCandidate
	var subjectSharedList [][]string
	var fullSharedList [][]string
	var subjectSizes []int
	frequency := make(map[string]int)

	for _, item := range items {
		// 1. Confirmed distinct Git repositories do not semantically overlap.
		if propRepo != "" && item.repo != "" && propRepo != item.repo {
			continue
		}
		// 2. Closed candidates in a different concrete workspace/directory do not block new work.
		if item.closed && item.hasScope && !item.sameScope {
			continue
		}

		candSubjectText := item.subject
		if strings.TrimSpace(candSubjectText) == "" {
			candSubjectText = item.background
		}
		candLat, candCJK := informativeSignals(candSubjectText)
		candSize := len(candLat) + len(candCJK)
		if candSize == 0 {
			continue
		}

		subjSharedLat, subjSharedCJK := intersectSignalSets(propIntentLat, propIntentCJK, candLat, candCJK)
		fullSharedLat, fullSharedCJK := intersectSignalSets(propFullLat, propFullCJK, candLat, candCJK)

		subjSharedCount := len(subjSharedLat) + len(subjSharedCJK)
		denom := len(propIntentLat) + len(propIntentCJK) + candSize
		subjectDice := 0.0
		if denom > 0 {
			subjectDice = 2 * float64(subjSharedCount) / float64(denom)
		}

		// Require meaningful informative overlap anchored to the candidate's subject.
		if propRichSubject {
			if !hasMeaningfulSignalOverlap(subjSharedLat, subjSharedCJK, subjectDice) {
				continue
			}
		} else if !hasMeaningfulSignalOverlap(fullSharedLat, fullSharedCJK, subjectDice) {
			continue
		}

		// 3. Closed tasks require a higher true-duplicate confidence bar on subject overlap.
		if item.closed && (!hasMeaningfulSignalOverlap(subjSharedLat, subjSharedCJK, subjectDice) || subjectDice < closedSubjectMinDice) {
			continue
		}

		// 4. Disjoint explicit target file/script paths require high subject overlap to qualify.
		if disjointTargetPaths(propPaths, item.paths) && (subjSharedCount < disjointPathMinShared || subjectDice < disjointPathSubjectMinDice) {
			continue
		}

		subjectShared := make([]string, 0, subjSharedCount)
		subjectShared = append(subjectShared, subjSharedLat...)
		subjectShared = append(subjectShared, subjSharedCJK...)
		fullShared := make([]string, 0, len(fullSharedLat)+len(fullSharedCJK))
		fullShared = append(fullShared, fullSharedLat...)
		fullShared = append(fullShared, fullSharedCJK...)

		seenForFreq := make(map[string]struct{}, len(subjectShared)+len(fullShared))
		for _, g := range subjectShared {
			seenForFreq[g] = struct{}{}
		}
		for _, g := range fullShared {
			seenForFreq[g] = struct{}{}
		}
		for g := range seenForFreq {
			frequency[g]++
		}

		candidates = append(candidates, item)
		subjectSharedList = append(subjectSharedList, subjectShared)
		fullSharedList = append(fullSharedList, fullShared)
		subjectSizes = append(subjectSizes, candSize)
	}

	// Terms found in many tasks are weak clues; weight direct subject-to-subject overlap higher than body overlap.
	for i := range candidates {
		score := 0.0
		for _, gram := range subjectSharedList[i] {
			score += 2 / float64(frequency[gram]+1)
		}
		for _, gram := range fullSharedList[i] {
			score += 1 / float64(frequency[gram]+1)
		}
		candidates[i].rank = score / math.Sqrt(float64(subjectSizes[i]))
	}
	slices.SortFunc(candidates, func(a, b SimilarityCandidate) int {
		return cmp.Or(cmp.Compare(b.rank, a.rank), cmp.Compare(a.id, b.id))
	})
	return candidates[:min(SimilarityMax, len(candidates))]
}

// MarshalSimilarityInput builds the deterministic JSON payload describing proposed and its numbered candidates.
func MarshalSimilarityInput(proposed string, candidates []SimilarityCandidate) []byte {
	return MarshalSimilarityInputForProposal(SimilarityProposal{Subject: proposed}, candidates)
}

// MarshalSimilarityInputForProposal builds the deterministic JSON payload including workspace/status context when known.
func MarshalSimilarityInputForProposal(proposal SimilarityProposal, candidates []SimilarityCandidate) []byte {
	input := struct {
		Proposed          string             `json:"proposed"`
		ProposedWorkspace string             `json:"proposed_workspace,omitempty"`
		Candidates        []similarityChoice `json:"candidates"`
	}{
		Proposed:          proposal.ProposedText(),
		ProposedWorkspace: strings.TrimSpace(proposal.Workspace),
	}
	for i, candidate := range candidates {
		text := candidate.subject
		if candidate.background != "" {
			text += "\n" + candidate.background
		} else {
			text += "\n"
		}
		status := ""
		if candidate.closed {
			status = "closed"
		}
		input.Candidates = append(input.Candidates, similarityChoice{
			Number:    i + 1,
			Text:      text,
			Workspace: candidate.workspace,
			Status:    status,
		})
	}
	raw, _ := json.Marshal(input)
	return raw
}

// SimilarityKey identifies what a similarity judgment is about: the proposal and the candidates in their order, each by
// its task and its whole text. Any change of one of them is another key.
func SimilarityKey(proposed string, candidates []SimilarityCandidate) string {
	return SimilarityKeyForProposal(SimilarityProposal{Subject: proposed}, candidates)
}

// SimilarityKeyForProposal identifies what a structured similarity judgment is about, including workspace metadata and
// candidate closed state so cached answers never cross distinct proposal scopes.
func SimilarityKeyForProposal(proposal SimilarityProposal, candidates []SimilarityCandidate) string {
	parts := make([]string, 0, 2+5*len(candidates))
	parts = append(parts, proposal.ProposedText(), strings.TrimSpace(proposal.Workspace))
	for _, c := range candidates {
		status := ""
		if c.closed {
			status = "closed"
		}
		parts = append(parts, c.id, c.subject, c.background, c.workspace, status)
	}
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// VerifySimilarityMatch validates a 1-based candidate selection and requires exact grounded quotes (at least 4 runes
// with at least one non-stopword informative signal) from both proposed and the candidate's subject.
func VerifySimilarityMatch(proposed string, candidates []SimilarityCandidate, choice int, proposedEvidence, existingEvidence string) (string, bool) {
	return VerifySimilarityMatchForProposal(SimilarityProposal{Subject: proposed}, candidates, choice, proposedEvidence, existingEvidence)
}

// VerifySimilarityMatchForProposal validates a 1-based candidate selection with grounded non-generic evidence
// anchored to the proposed task's intent and the candidate's subject.
func VerifySimilarityMatchForProposal(proposal SimilarityProposal, candidates []SimilarityCandidate, choice int, proposedEvidence, existingEvidence string) (string, bool) {
	if choice < 1 || choice > len(candidates) {
		return "", false
	}
	candidate := candidates[choice-1]
	// Notes can explain a task, but a checklist reference does not establish its scope.
	subject := candidate.subject
	if subject == "" {
		subject = candidate.background
	}
	proposed := proposal.ProposedText()
	propQuote := strings.TrimSpace(proposedEvidence)
	existQuote := strings.TrimSpace(existingEvidence)
	for _, pair := range [][2]string{{proposed, propQuote}, {subject, existQuote}} {
		if utf8.RuneCountInString(pair[1]) < 4 || !strings.Contains(pair[0], pair[1]) {
			return "", false
		}
		qLat, qCJK := informativeSignals(pair[1])
		if len(qLat)+len(qCJK) == 0 {
			return "", false
		}
	}
	// When the proposed task states its own title/goal clearly, do not let an unrelated incidental quote from the
	// prompt body justify an overlap unless it shares informative signal with the proposed title/goal.
	propSubjLat, propSubjCJK := informativeSignals(proposal.Subject)
	if len(propSubjLat) >= 1 || len(propSubjCJK) >= 2 {
		if !strings.Contains(proposal.Subject, propQuote) {
			qLat, qCJK := informativeSignals(propQuote)
			sLat, sCJK := intersectSignalSets(propSubjLat, propSubjCJK, qLat, qCJK)
			if len(sLat)+len(sCJK) == 0 {
				return "", false
			}
		}
	}
	return candidate.id, true
}
