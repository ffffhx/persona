package node

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

const gatedSummaryMaxNames = 3

var (
	// A literal CLI name and adjacent command words, including quoted argv such as a Python argument list.
	gatedCLIText = lazyre.New("(?:^|[^A-Za-z0-9_.-])lark-cli((?:[ \t,'\"]+[+A-Za-z][A-Za-z0-9_+\\-]{0,31}\\b){1,3})")
	gatedCLIWord = lazyre.New("^[+A-Za-z][A-Za-z0-9_+\\-]{0,31}$")
	pythonName   = lazyre.New("^python(?:[23](?:\\.[0-9]+)?)?$")
	pythonFileIO = lazyre.New("\\b(?:open|read_text|read_bytes|write_text|write_bytes)\\s*\\(")
)

// summarizeGatedCommand uses the same parsed calls as the gate. The extra syntax and text hints are descriptive
// only. In particular, finding a read command in a string or a heredoc proves nothing about the whole script.
func summarizeGatedCommand(gates []proto.CommandGate, v larkVerdict, command string) *proto.GatedCommandSummary {
	s := &proto.GatedCommandSummary{
		Risk:      proto.GatedCommandUnknown,
		Script:    v.other,
		LineCount: 1 + strings.Count(strings.TrimSuffix(command, "\n"), "\n"),
	}
	allRead := len(v.calls) > 0 && !v.other && !v.unknown && !v.unparsed && !v.unsure && !v.dynamic && len(v.unread) == 0
	var writes, others []string
	for _, c := range v.calls {
		ref := gatedCallReference(gates, c)
		read := larkCallRead(gates, c)
		write := larkKnownWrite(c) || c.Method != "CLI" && (larkDeletionCall(c) || larkRead(c) && !read)
		if write {
			s.Risk = proto.GatedCommandWrite
			writes = addGatedSummaryName(writes, ref)
		} else {
			others = addGatedSummaryName(others, ref)
		}
		allRead = allRead && read && !write
		s.LocalFiles = s.LocalFiles || c.fileBody
	}
	if allRead {
		s.Risk = proto.GatedCommandRead
	}
	s.References = writes
	for _, ref := range others {
		s.References = addGatedSummaryName(s.References, ref)
	}
	for _, gate := range v.unread {
		s.References = addGatedSummaryName(s.References, gates[gate].Command)
	}
	if s.Script {
		// Opaque execution can leave no parsed calls. Search only for known command names in the submitted text.
		for _, match := range gatedCLIText.FindAllStringSubmatch(command, gatedSummaryMaxNames*8) {
			if len(s.References) >= gatedSummaryMaxNames {
				break
			}
			words := strings.FieldsFunc(match[1], func(r rune) bool {
				return strings.ContainsRune(" \t,'\"", r)
			})
			if ref := gatedCLIReference(words, false); ref != "lark-cli" {
				s.References = addGatedSummaryName(s.References, ref)
			}
		}
		if larkCLINamed.MatchString(command) {
			s.References = addGatedSummaryTool(s.References, "lark-cli")
		}
		addGatedScriptHints(s, gates, command)
	}
	return s
}

// describeLarkDownloadApproval uses the whole submitted command, including any calls that have their own allow
// rules. A remote write, an opaque program, or a shell redirect with an unknown effect keeps the outward flag.
func describeLarkDownloadApproval(ix *proto.Interaction, gates []proto.CommandGate, v larkVerdict, command string, gateWrite bool, lang i18n.Lang) {
	if !slices.ContainsFunc(v.calls, func(c larkCall) bool {
		return c.downloadLocal || c.isCLIResourceDownload() && !c.cliRead()
	}) {
		return
	}
	if gateWrite || v.other || v.unknown || v.dynamic || v.unparsed || v.unsure || len(v.unread) > 0 ||
		slices.ContainsFunc(v.calls, func(c larkCall) bool { return !c.downloadLocal && !larkCallRead(gates, c) }) ||
		!larkDownloadRedirectsLocal(command) {
		ix.OutwardWrite = true
		return
	}
	ix.OutwardWrite = false
	if ix.GatedCommand == nil {
		ix.GatedCommand = summarizeGatedCommand(gates, v, command)
	}
	ix.GatedCommand.Risk, ix.GatedCommand.LocalFiles = proto.GatedCommandWrite, true
	ix.Summary = i18n.T(lang, "node-larkgate.download_local") + "\n" + prettyBody(command)
}

func larkDownloadRedirectsLocal(command string) bool {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	safe := true
	syntax.Walk(file, func(node syntax.Node) bool {
		if redirect, ok := node.(*syntax.Redirect); ok {
			safe = safe && larkBindingRedirects([]*syntax.Redirect{redirect})
		}
		return safe
	})
	return safe
}

func addGatedSummaryTool(refs []string, tool string) []string {
	if slices.ContainsFunc(refs, func(ref string) bool { return strings.HasPrefix(ref, tool+" ") }) {
		return refs
	}
	return addGatedSummaryName(refs, tool)
}

func addGatedSummaryName(names []string, name string) []string {
	if name != "" && len(names) < gatedSummaryMaxNames && !slices.Contains(names, name) {
		return append(names, name)
	}
	return names
}

func gatedCallReference(gates []proto.CommandGate, c larkCall) string {
	if c.CLI {
		if c.Method != "CLI" {
			return "lark-cli api " + c.Method
		}
		return gatedCLIReference(strings.Split(strings.TrimPrefix(c.Path, "/"), "/"), c.Risk != "" && c.Risk != larkCLIMissing)
	}
	name := gates[c.Gate].Command
	if name != "" && httpMethod.MatchString(c.Method) {
		return name + " " + c.Method
	}
	return name
}

func gatedCLIReference(words []string, classified bool) string {
	words = words[:min(len(words), 3)]
	if len(words) > 0 {
		switch {
		case larkCLIRead[words[0]]:
			words = words[:1]
		case words[0] == "auth" || words[0] == "event" || len(words) > 1 && strings.HasPrefix(words[1], "+"):
			words = words[:min(len(words), 2)]
		}
	}
	for i, word := range words {
		if !gatedCLIWord.MatchString(word) {
			words = words[:i]
			break
		}
	}
	for size := len(words); size > 0; size-- {
		prefix := words[:size]
		path := strings.Join(prefix, "/")
		known := larkCLIKnownReads[path] || larkCLIKnownWrites[path] || larkCLINamedRead(prefix)
		if size == 2 {
			known = known || prefix[0] == "auth" && larkCLIAuthRead[prefix[1]] ||
				prefix[0] == "event" && larkCLIEventRead[prefix[1]] ||
				prefix[0] == "api" && httpMethod.MatchString(prefix[1])
		}
		if classified || known || size == 1 && larkCLIRead[prefix[0]] {
			return "lark-cli " + strings.Join(prefix, " ")
		}
	}
	return "lark-cli"
}

func addGatedScriptHints(s *proto.GatedCommandSummary, gates []proto.CommandGate, command string) {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch x := node.(type) {
		case *syntax.Redirect:
			switch x.Op {
			case syntax.RdrIn, syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.RdrAll, syntax.AppAll, syntax.ClbOut:
				target, _ := executionWord(x.Word)
				s.LocalFiles = s.LocalFiles || target != "/dev/null"
			}
		case *syntax.CallExpr:
			if len(x.Args) == 0 {
				break
			}
			word, dynamic := executionWord(x.Args[0])
			if dynamic {
				break
			}
			if gate := gateOf(gates, word); gate >= 0 {
				s.References = addGatedSummaryTool(s.References, gates[gate].Command)
			}
			name := filepath.Base(word)
			switch name {
			case "bash", "sh", "zsh", "dash", "ksh", "fish", "node", "nodejs", "ruby", "perl", "php":
				s.Interpreters = addGatedSummaryName(s.Interpreters, name)
			default:
				if pythonName.MatchString(name) {
					s.Interpreters = addGatedSummaryName(s.Interpreters, name)
					s.LocalFiles = s.LocalFiles || pythonFileIO.MatchString(command)
				}
			}
		}
		return true
	})
}

// Older clients read Summary as the command to review. Keep the command preview there until those clients
// can render the structured summary and disclose the original tool input themselves.
func gatedCommandFallback(lang i18n.Lang, summary *proto.GatedCommandSummary, command string) string {
	var lead string
	switch {
	case summary.Risk == proto.GatedCommandWrite:
		lead = i18n.T(lang, "node-larkgate.script_write")
	case summary.Script:
		lead = i18n.T(lang, "node-larkgate.script_unknown")
	default:
		lead = i18n.T(lang, "node-larkgate.command_unknown")
	}
	return lead + "\n" + prettyBody(command)
}
