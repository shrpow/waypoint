package main

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// The contract of wp is text: an agent reads 'wp docs' and types what it finds there. A reference
// that names a flag the binary refuses is therefore not a documentation bug but a broken interface,
// and this repository shipped one for two releases - 'wp replay --all' was promised in 'wp docs
// flags' and in the advice 'wp merge' prints about drifted nodes, while the parser answered
// "flag provided but not defined".
//
// These checks make the reference answerable: every invocation named in 'wp docs' is resolved
// against the same registry that drives the parser, the help and the surface fingerprint, and the
// fenced console blocks are executed in a scratch repository. Level one costs nothing and catches
// the phantom; level two catches the sentence that parses and still describes a command that cannot
// do what the text says.

// docCall is one invocation named by the reference.
type docCall struct {
	Topic   string
	Line    int
	Raw     string
	Args    []string
	Expect  string // "" when the text claims success, otherwise the error code it claims
	Console bool   // it came from a fenced block and can be executed
}

// The reference cannot use backticks: every topic body in docs.go is a raw string, and the tool's
// own text conventions forbid indentation and column padding. Three forms are recognised, and prose
// deliberately is not one of them - a sentence that begins "wp writes data, node, seq" would
// otherwise be checked as an invocation and reported as a missing command.
//
//	'wp merge --dry-run'      a quoted mention: resolved against the registry
//	  wp merge --dry-run  …   a table row: the command is the text before the first double space
//	$ wp merge                a prompt line: resolved and executed in a scratch repository
var inlineCall = regexp.MustCompile(`'(wp [^'\n]*)'`)

// tableCall matches a reference row that starts with a command and describes it after a gap.
var tableCall = regexp.MustCompile(`(?m)^[ \t]*(wp [^\n]{2,80}?)(?:[ \t]{2,}|[ \t]*$)`)

// promptCall matches an executable example line.
var promptCall = regexp.MustCompile(`(?m)^[ \t]*\$[ \t]+(wp [^\n]*)$`)

// expectCall is the outcome an example promises.
var expectCall = regexp.MustCompile(`(?m)^[ \t]*→[ \t]+(.+)$`)

// fenceBlock matches a ``` fenced block, for corpora that can carry one.
var fenceBlock = regexp.MustCompile("(?s)```(\\w*)\\n(.*?)\\n```")

// docGlobalFlags are accepted before the verb and belong to every command.
var docGlobalFlags = map[string]bool{
	"--json": true, "-h": true, "--help": true, "-s": true, "--stream": true, "-V": true, "--version": true,
}

var docValueGlobals = map[string]bool{"--stream": true, "-s": true}

// extractDocs reads the whole reference - the main page and every topic - into invocations.
func extractDocs(topics []docsTopic) []docCall {
	var out []docCall
	out = append(out, extractTopic("overview", docsText)...)
	for _, t := range topics {
		out = append(out, extractTopic(t.name, t.body)...)
	}
	return out
}

func extractTopic(name, body string) []docCall {
	var out []docCall
	lines := strings.Split(body, "\n")

	// Executable examples: every prompt line, with the arrow under it as its promise.
	prompts := promptCall.FindAllStringSubmatchIndex(body, -1)
	for _, match := range prompts {
		raw := strings.TrimSpace(body[match[2]:match[3]])
		at := strings.Count(body[:match[0]], "\n") + 1
		call := docCall{Topic: name, Line: at, Raw: raw, Args: splitCall(raw), Console: true}
		// The expectation is the next line that starts with an arrow.
		for i := at; i < len(lines) && i <= at+1; i++ {
			if m := expectCall.FindStringSubmatch(lines[i]); m != nil {
				call.Expect = strings.TrimSpace(m[1])
				break
			}
		}
		out = append(out, call)
	}

	// Table rows: the command is the text before the description gap.
	for _, match := range tableCall.FindAllStringSubmatchIndex(body, -1) {
		raw := strings.TrimSpace(body[match[2]:match[3]])
		out = append(out, docCall{
			Topic: name, Line: lineOf(body, match[0]), Raw: raw, Args: splitCall(raw),
		})
	}

	// Quoted mentions anywhere in the text.
	for _, match := range inlineCall.FindAllStringSubmatchIndex(body, -1) {
		raw := strings.TrimSpace(body[match[2]:match[3]])
		out = append(out, docCall{
			Topic: name, Line: lineOf(body, match[0]), Raw: raw, Args: splitCall(raw),
		})
	}
	return out
}

// lineOf reports the 1-based line number of an offset inside a body.
func lineOf(body string, offset int) int {
	return strings.Count(body[:offset], "\n") + 1
}

// splitCall turns one line of reference text into arguments. Quotes group a placeholder phrase, and
// the punctuation that ends a sentence is not part of a flag: 'wp status, or wp graph' must not
// report a flag named "graph'".
func splitCall(text string) []string {
	var out []string
	var cur strings.Builder
	quote := byte(0)
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
		case ch == '"' || ch == '\'':
			quote = ch
		case ch == ' ' || ch == '\t':
			flushCallWord(&out, &cur)
		default:
			cur.WriteByte(ch)
		}
	}
	flushCallWord(&out, &cur)

	// Drop everything before the first "wp": prose sometimes ends inside the same backticks.
	for i, arg := range out {
		if arg == "wp" {
			return out[i+1:]
		}
	}
	return nil
}

func flushCallWord(out *[]string, cur *strings.Builder) {
	if cur.Len() == 0 {
		return
	}
	word := strings.TrimRight(cur.String(), ".,;:!?)")
	word = strings.TrimSuffix(word, "\u2026") // the repetition marker on --exclude <glob>…
	cur.Reset()
	if word == "" {
		return
	}
	*out = append(*out, word)
}

// docProblem is one broken promise in the reference.
type docProblem struct {
	Call   docCall
	Reason string
}

func (p docProblem) String() string {
	return fmt.Sprintf("wp docs [%s:%d] %q: %s", p.Call.Topic, p.Call.Line, p.Call.Raw, p.Reason)
}

// checkDocs resolves every documented invocation against the registry. A command nobody registered,
// a flag the command does not take, and an error code the tool cannot return are all the same class
// of defect: the reference describing an interface that does not exist.
func checkDocs(topics []docsTopic, codes map[string]bool) []docProblem {
	var problems []docProblem
	for _, call := range extractDocs(topics) {
		problems = append(problems, checkCall(call, codes)...)
	}
	sort.SliceStable(problems, func(i, j int) bool {
		if problems[i].Call.Topic != problems[j].Call.Topic {
			return problems[i].Call.Topic < problems[j].Call.Topic
		}
		return problems[i].Call.Line < problems[j].Call.Line
	})
	return problems
}

func checkCall(call docCall, codes map[string]bool) []docProblem {
	args := call.Args
	if len(args) == 0 {
		return nil
	}
	var problems []docProblem

	// Expectation names must be codes the tool can actually return.
	if call.Expect != "" && call.Expect != "ok" {
		wanted := strings.Fields(call.Expect)
		if len(wanted) > 1 && wanted[0] == "refuse" {
			if !codes[wanted[1]] {
				problems = append(problems, docProblem{call,
					fmt.Sprintf("the reference promises error %q, which no command returns", wanted[1])})
			}
		} else {
			problems = append(problems, docProblem{call,
				fmt.Sprintf("unreadable expectation %q, want \"ok\" or \"refuse <code>\"", call.Expect)})
		}
	}

	// Globals come first: '--json', '-s <feature>', '--help'.
	i := 0
	for i < len(args) {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			break
		}
		name := strings.TrimLeft(arg, "-")
		flag := "--" + name
		if docGlobalFlags[flag] || docGlobalFlags[arg] {
			if docValueGlobals[flag] || docValueGlobals[arg] {
				i += 2
				continue
			}
			i++
			continue
		}
		break
	}
	if i >= len(args) {
		return problems // 'wp --version' and friends: no verb to check
	}

	name := args[i]
	if strings.HasPrefix(name, "-") {
		problems = append(problems, docProblem{call,
			fmt.Sprintf("no command named, the text offers the option %q", name)})
		return problems
	}
	// help is served by the dispatcher before the registry is consulted, and --version needs no verb
	// at all; both are real interface, so the checker knows them by name rather than by a fake entry.
	if name == "help" {
		return problems
	}
	cmd, ok := commands[name]
	if !ok {
		problems = append(problems, docProblem{call, fmt.Sprintf("wp %s does not exist", name)})
		return problems
	}
	i++

	// Subcommands of 'wp stream' are named by the verb list, not by the registry: check the name
	// against what the dispatcher knows.
	if name == "stream" && i < len(args) {
		switch args[i] {
		case "new", "list", "drop", "archive":
			i++
		}
	}

	for i < len(args) {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			i++
			continue
		}
		flag := strings.TrimSuffix(arg, "…")
		short := strings.TrimPrefix(flag, "--")
		if docGlobalFlags[flag] {
			i++
			continue
		}
		if !cmd.takes(short) {
			problems = append(problems, docProblem{call,
				fmt.Sprintf("wp %s does not take %s", name, flag)})
			i++
			continue
		}
		// A value option is followed by its value; skip both so the value is not read as a flag.
		if isValueOption(short) {
			i += 2
			continue
		}
		i++
	}
	return problems
}

// codePattern reads the error vocabulary out of the file that defines it. The alternative - a list
// repeated here - would be a fifth hand-kept registry in a tool whose recurring bug is exactly that.
var codePattern = regexp.MustCompile(`Code\s*=\s*"([a-z_]+)"`)
