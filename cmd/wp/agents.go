package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// agentsTemplate is the approved contract text, embedded from agents.md.tmpl and kept in its own
// file so it can be read, reviewed and diffed as markdown instead of as Go string concatenation.
//
// It is one screen on purpose: this file is loaded into every agent's context, so it carries what an
// agent must not get wrong - the loop, the gates, the testing rules, the prohibitions, the exit codes
// - and sends everything else to 'wp docs <topic>'. The template is a file rather than a Go string for
// the same reason the contract is a file in the repository: it is meant to be read and diffed, and a
// 46-line backtick-laden markdown belongs in markdown.
//
// The text must stay true to the tool: every command, flag and status it names exists in this
// binary, which is what cmd/wp/contract_test.go checks. wp never runs an LLM and needs no MCP
// server: an agent calls the CLI, reads --json, edits code inside the worktree wp gives it, and
// calls verify again - so the contract ships inside the binary rather than being documented by
// hand, and the tool and its contract cannot drift apart.
//
//go:embed agents.md.tmpl
var agentsTemplate string

// mustReadTemplate keeps the embed honest: an empty contract would be written silently into every
// repository that runs 'wp init'. The compiler accepts an empty embed without a word, so the
// emptiness is checked when the process starts, before any command can write it out.
func mustReadTemplate() string {
	if agentsTemplate == "" {
		panic("agents.md.tmpl is empty: the contract would be written blank into every repository")
	}
	return agentsTemplate
}

// agentsMarkdown is the contract text the tool writes.
var agentsMarkdown = mustReadTemplate()

// agentsMarker identifies the file as generated, so init can tell a template it wrote
// from a contract a human rewrote.
const agentsMarker = "wp (Waypoint) - agent contract"

// The generated contract carries its own identity. A repository outlives the binary that
// created it, and an agent that follows a stale contract makes calls the tool no longer makes -
// so wp says so out loud instead of waiting for the agent to notice.

// agentsFrontmatter is the identity line above the contract body. One key, one value:
// "<version>+<template hash>", the shape Go and git both use for "this build, this content".
func agentsFrontmatter() string { return "---\nrevision: " + agentsRevision() + "\n---\n\n" }

// agentsTemplateHash is the content identity of the contract this binary generates: a hash of the
// body, so it moves exactly when the instructions move and not when the tool is merely rebuilt.
func agentsTemplateHash() string {
	sum := sha256.Sum256([]byte(agentsMarkdown))
	return hex.EncodeToString(sum[:])[:8]
}

// agentsRevision is the wp-semantic name of the contract: the release that wrote it and the
// template it wrote. The version is provenance, the hash is the fact the tool compares, so a
// rebuild with unchanged instructions never nags about a stale contract.
func agentsRevision() string { return version + "+" + agentsTemplateHash() }

// renderAgentsMarkdown is the whole generated file: identity first, then the contract.
func renderAgentsMarkdown() string { return agentsFrontmatter() + agentsMarkdown }

// contractMeta is the identity block of a generated .waypoint/AGENTS.md, and the only reader of
// it. Every message wp prints about a contract - the state line of init, the warning of status and
// next - is formatted from this type, so the same revision cannot look different in two places.
type contractMeta struct {
	Present   bool   // the file exists and could be read
	Generated bool   // it carries the marker wp writes, so its identity is wp's business
	Version   string // the release that wrote it, "" when the file does not say
	Hash      string // the template hash, "" when the file names none
}

// revision is the identity in the one form wp shows everywhere: "<version>+<hash>", with the
// parts that exist. A file written by the two-key format still yields "0.1.0+deadbeef" rather
// than a bare hash, because the version it recorded is part of what the reader wants to know.
func (m contractMeta) revision() string {
	if !m.Generated {
		// wp has no claim on a contract a human wrote, and no identity to report for it.
		return "no revision"
	}
	switch {
	case m.Version != "" && m.Hash != "":
		return m.Version + "+" + m.Hash
	case m.Hash != "":
		return "+" + m.Hash
	case m.Version != "":
		return m.Version
	default:
		return "no revision"
	}
}

// current reports whether the file holds the rules this binary would write. The version is not
// part of the answer: only the rules decide whether an agent is working from stale instructions.
func (m contractMeta) current() bool {
	return m.Generated && m.Hash != "" && m.Hash == agentsTemplateHash()
}

// The two identity shapes wp has written. "revision: <ver>+<hash>" is the current one; the
// two-key form predates it and is still read, so a contract committed by an older build of this
// release keeps working and keeps reporting its version.
var (
	agentsRevisionLine = regexp.MustCompile(`(?m)^revision:[ \t]*([0-9][^+ \t]*)?\+?(sha256:)?([0-9a-f]{6,64})[ \t]*$`)
	agentsTemplateLine = regexp.MustCompile(`(?m)^template:[ \t]*(sha256:)?([0-9a-f]{6,64})[ \t]*$`)
	agentsVersionLine  = regexp.MustCompile(`(?m)^wp:[ \t]*([0-9][^ \t]*)[ \t]*$`)
)

// parseContractMeta reads the identity from the head of a contract file.
func parseContractMeta(raw []byte) contractMeta {
	head := raw
	if len(head) > 4096 {
		head = head[:4096]
	}
	m := contractMeta{Present: true, Generated: strings.Contains(string(head), agentsMarker)}
	if match := agentsRevisionLine.FindSubmatch(head); match != nil {
		m.Version, m.Hash = string(match[1]), string(match[3])
		return m
	}
	if match := agentsTemplateLine.FindSubmatch(head); match != nil {
		m.Hash = string(match[2])
		if version := agentsVersionLine.FindSubmatch(head); version != nil {
			m.Version = string(version[1])
		}
	}
	return m
}

// readContractMeta loads the file and parses it. A missing contract is not an error: it is the
// state right after a clone that has not run wp init yet.
func readContractMeta(path string) (contractMeta, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return contractMeta{}, nil
		}
		return contractMeta{}, err
	}
	return parseContractMeta(raw), nil
}

// contractStatus reports whether .waypoint/AGENTS.md still matches this binary, and the sentence
// to say when it does not. A file wp did not generate is nobody's business, so the tool stays
// quiet about it.
func contractStatus(path string) (outdated bool, note string) {
	m, err := readContractMeta(path)
	if err != nil || !m.Present || !m.Generated {
		return false, ""
	}
	if m.Hash == "" {
		return true, "the contract in .waypoint/AGENTS.md names no revision: it was written by an older wp"
	}
	if m.current() {
		return false, ""
	}
	return true, fmt.Sprintf("the contract in .waypoint/AGENTS.md is older than this wp build (%s, this one is %s)",
		m.revision(), agentsRevision())
}
