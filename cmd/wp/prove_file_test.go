package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"
)

// The file is named after the verb it used to implement. Renaming it to what the code actually is
// costs one line of history and saves every later reader the guess "where does 'wp check' live".

func TestProveFileNaming(t *testing.T) {
	// Tests run in the package directory, so these paths are relative to it.
	if _, err := os.Stat("check.go"); err == nil {
		t.Error("check.go still exists; the command it was named for is gone")
	}
	if _, err := os.Stat("prove.go"); err != nil {
		t.Fatalf("prove.go is missing: %v", err)
	}

	// The name matches what lives inside it.
	file, err := parser.ParseFile(token.NewFileSet(), "prove.go", nil, 0)
	if err != nil {
		t.Fatalf("parse prove.go: %v", err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == "proveInvariant" {
			found = true
		}
	}
	if !found {
		t.Error("prove.go does not hold proveInvariant, which is what the rename was for")
	}

	// The deleted verb survives nowhere in the package: not as a file, not as a command.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package: %v", err)
	}
	for _, e := range entries {
		if e.Name() == "check.go" {
			t.Errorf("the package still carries %s", e.Name())
		}
	}
	if _, ok := commands["check"]; ok {
		t.Error("wp check is registered again")
	}
}
