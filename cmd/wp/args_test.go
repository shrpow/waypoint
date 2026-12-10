package main

import (
	"io"
	"reflect"
	"testing"
	"time"
)

func TestSplitArgs(t *testing.T) {
	tests := []struct {
		name string
		argv []string
		pos  []string
		opts []string
	}{
		{
			name: "flags after intent",
			argv: []string{"add", "build the parser", "--invariant", "go test ./x -run TestParse"},
			pos:  []string{"add", "build the parser"},
			opts: []string{"--invariant", "go test ./x -run TestParse"},
		},
		{
			name: "flags before intent",
			argv: []string{"add", "--invariant", "true", "build the parser"},
			pos:  []string{"add", "build the parser"},
			opts: []string{"--invariant", "true"},
		},
		{
			name: "repeated after keeps order",
			argv: []string{"add", "node", "--after", "a1b2", "--after", "c3d4"},
			pos:  []string{"add", "node"},
			opts: []string{"--after", "a1b2", "--after", "c3d4"},
		},
		{
			name: "equals form and aliases",
			argv: []string{"status", "-s", "feat-x", "--json"},
			pos:  []string{"status"},
			opts: []string{"--stream", "feat-x", "--json"},
		},
		{
			name: "boolean flag is not greedy",
			argv: []string{"add", "intent", "--review", "--invariant", "true"},
			pos:  []string{"add", "intent"},
			opts: []string{"--review", "--invariant", "true"},
		},
		{
			name: "value option keeps a dash-prefixed value",
			argv: []string{"add", "intent", "--invariant", "-count=1"},
			pos:  []string{"add", "intent"},
			opts: []string{"--invariant", "-count=1"},
		},
		{
			name: "double dash stops option parsing",
			argv: []string{"add", "--", "--weird", "intent", "--json"},
			pos:  []string{"add", "--weird", "intent", "--json"},
			opts: nil,
		},
		{
			name: "options before command name",
			argv: []string{"--json", "verify", "a1b2"},
			pos:  []string{"verify", "a1b2"},
			opts: []string{"--json"},
		},
		{
			name: "unknown option is forwarded to flag",
			argv: []string{"status", "--nonsense"},
			pos:  []string{"status"},
			opts: []string{"--nonsense"},
		},
		{
			name: "bare dash is positional",
			argv: []string{"add", "-"},
			pos:  []string{"add", "-"},
			opts: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pos, opts, err := splitArgs(tc.argv)
			if err != nil {
				t.Fatalf("splitArgs(%v) error: %v", tc.argv, err)
			}
			if !reflect.DeepEqual(pos, tc.pos) {
				t.Errorf("positional = %q, want %q", pos, tc.pos)
			}
			if !reflect.DeepEqual(opts, tc.opts) {
				t.Errorf("options = %q, want %q", opts, tc.opts)
			}
		})
	}
}

func TestSplitArgsMissingValue(t *testing.T) {
	if _, _, err := splitArgs([]string{"add", "intent", "--invariant"}); err == nil {
		t.Fatal("expected an error for an option without a value")
	}
}

func TestInvocationAccessors(t *testing.T) {
	a := &app{stdout: io.Discard, stderr: io.Discard}
	cmd := commands["add"]
	fs := a.newFlagSet(cmd.name, false)
	fs.Bool("review", false, "")
	fs.String("invariant", "", "")
	fs.Var(&stringsValue{}, "after", "")
	fs.String("timeout", "", "")

	if err := fs.Parse([]string{"--review", "--invariant", "go test ./auth -run TestParse", "--after", "a1b2", "--after", "c3d4"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	in := &invocation{cmd: cmd, fs: fs, app: a}

	if !in.Bool("review") {
		t.Error("Bool(review) = false, want true")
	}
	if got, want := in.String("invariant"), "go test ./auth -run TestParse"; got != want {
		t.Errorf("String(invariant) = %q, want %q", got, want)
	}
	if got, want := in.Strings("after"), []string{"a1b2", "c3d4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Strings(after) = %v, want %v", got, want)
	}
	if got := in.Duration("timeout", 600*time.Second); got != 600*time.Second {
		t.Errorf("Duration(timeout) = %v, want the default", got)
	}
	if got := in.String("unknown"); got != "" {
		t.Errorf("String(unknown) = %q, want empty", got)
	}
}
