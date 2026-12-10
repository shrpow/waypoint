package main

import (
	"fmt"
	"sort"
	"strings"
)

// flagSpec describes one option recognised by the wp command line.
//
// Go's flag package stops parsing at the first non-flag argument, so
// "wp add "some intent" --invariant "go test"" would otherwise treat the
// options as positional arguments. splitArgs reorders the vector before
// FlagSet sees it, using this table to decide whether a token consumes the
// following argument.
type flagSpec struct {
	name  string
	alias string
	value bool // the option takes the next argument as its value
}

// flagSpecs is the single source of truth for every option of every command - and it is generated,
// not hand-kept: the parser, the help, the wrong-flag hint, the docs test and the surface
// fingerprint all read this one table, and the table is built from the commands themselves. A flag
// that no command declares and no global grants is not in the table; a command option that is not
// in the table fails the registry test. One edit, one place.
var flagSpecs []flagSpec // filled by the command registration, see buildFlagSpecs

// globalFlagSpecs are the options every command accepts, with the aliases the parser honours.
var globalFlagSpecs = []flagSpec{
	{name: "json"},
	{name: "help", alias: "h"},
	{name: "version", alias: "V"},
	{name: "stream", alias: "s", value: true},
}

// buildFlagSpecs is the registry: the globals, then the options of every command in a stable
// order, then the retired flags. The command names are sorted so the table - and the surface
// fingerprint computed from it - is the same in every build: a map walk is not an order.
func buildFlagSpecs() []flagSpec {
	specs := make([]flagSpec, 0, 64)
	seen := map[string]bool{}
	add := func(spec flagSpec) {
		if seen[spec.name] {
			return // first wins; the registry test pins that no command disagrees with the kind
		}
		seen[spec.name] = true
		specs = append(specs, spec)
	}
	for _, g := range globalFlagSpecs {
		add(g)
	}
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c := commands[name]
		for _, b := range c.bools {
			add(flagSpec{name: b})
		}
		for _, v := range c.values {
			add(flagSpec{name: v, value: true})
		}
	}
	return specs
}

// commandFlagList names the options a command takes, in the order the help prints them: the
// wrong-flag hint is the registry answering the question the typo asked.
func commandFlagList(c *command) string {
	opts := append(append([]string{}, c.bools...), c.values...)
	sort.Strings(opts)
	shown := make([]string, 0, len(opts))
	seen := map[string]bool{}
	for _, o := range opts {
		if seen[o] || o == "json" || !c.takes(o) {
			continue
		}
		seen[o] = true
		shown = append(shown, "--"+o)
	}
	return strings.Join(shown, ", ")
}

// repeatedFlags collect every occurrence instead of the last one. They are the options that
// name a set: dependencies of a node, paths to keep out of a diff.
var repeatedFlags = map[string]bool{"after": true, "exclude": true, "touches": true, "drop": true}

// limitFlags are the bounds a user may set per command instead of accepting the default: a
// threshold nobody can change is a policy nobody can review.
var limitFlags = []string{"timeout", "max-files", "max-lines"}

func lookupSpec(token string) (flagSpec, bool) {
	body := strings.TrimPrefix(strings.TrimPrefix(token, "-"), "")
	body = strings.TrimPrefix(body, "-")
	if body == "" {
		return flagSpec{}, false
	}
	for _, spec := range flagSpecs {
		if spec.name == body || (spec.alias != "" && spec.alias == body) {
			return spec, true
		}
	}
	return flagSpec{}, false
}

func hasName(token, name string) bool {
	return strings.HasPrefix(token, "--"+name+"=") || token == "--"+name || token == "-"+name
}

// splitArgs separates positional arguments from options.
//
// Recognised value options always consume the next token, even when that token
// starts with a dash, so invariant commands like --invariant "-x" work. Unknown
// options are forwarded untouched and reported by FlagSet.
func splitArgs(argv []string) (positional, options []string, err error) {
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		switch {
		case tok == "--":
			return append(positional, argv[i+1:]...), options, nil

		case len(tok) > 1 && tok[0] == '-':
			if strings.Contains(tok, "=") && strings.HasPrefix(tok, "--") {
				options = append(options, tok)
				continue
			}
			spec, known := lookupSpec(tok)
			switch {
			case known && spec.value:
				if i+1 >= len(argv) {
					return nil, nil, fmt.Errorf("option %s requires a value", tok)
				}
				i++
				// Normalise aliases to the long name so one FlagSet registration
				// covers both -s and --stream.
				options = append(options, "--"+spec.name, argv[i])
			default:
				// A known boolean flag and an unknown token reach the FlagSet alike:
				// the FlagSet owns both the acceptance and the refusal.
				options = append(options, tok)
			}

		default:
			positional = append(positional, tok)
		}
	}
	return positional, options, nil
}
