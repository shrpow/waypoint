package graph

import (
	"errors"
	"strings"
	"testing"
	"uuid"
)

// The review gate is the only place where wp promises a stop for a human, so the promise cannot
// rest on the good behaviour of the command that records the approval. It rests on the
// projection: a journal that carries an approval for a node which was not waiting behind a gate
// is a damaged journal, and the graph refuses to pretend it is verified.

// gated drives a node to REVIEW: added with the gate open, and proven by a passing check.
func gated(t *testing.T) *builder {
	t.Helper()
	b := newBuilder(t)
	b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "public api",
		Invariant: "go test ./api", Review: boolFlag(true)})
	b.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "beef1234"})
	b.add(Event{Kind: EventCheckPassed, Node: aID})
	if got := g_status(t, b, aID); got != StatusReview {
		t.Fatalf("precondition: status %s, want REVIEW", got)
	}
	return b
}

func g_status(t *testing.T, b *builder, id uuid.UUID) Status {
	t.Helper()
	g := b.build()
	return g.Status(mustNode(t, g, id))
}

func TestApprovalClosesOnlyAReviewGate(t *testing.T) {
	b := gated(t)
	b.add(Event{Kind: EventNodeApproved, Node: aID, Commit: "beef1234"})
	g := b.build()
	if got := g.Status(mustNode(t, g, aID)); got != StatusVerified {
		t.Errorf("status after approval = %s, want VERIFIED", got)
	}
}

func TestRejectsApprovalWithoutGate(t *testing.T) {
	cases := []struct {
		name   string
		build  func() *builder
		status Status
	}{
		{
			name: "never checked",
			build: func() *builder {
				b := newBuilder(t)
				b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "public api",
					Invariant: "go test ./api", Review: boolFlag(true)})
				return b
			},
		},
		{
			name: "verified without a gate",
			build: func() *builder {
				b := newBuilder(t)
				b.addNode(aID, "public api", "go test ./api")
				b.add(Event{Kind: EventNodeCommitted, Node: aID, Commit: "beef1234"})
				b.add(Event{Kind: EventCheckPassed, Node: aID})
				return b
			},
		},
		{
			name: "still running",
			build: func() *builder {
				b := newBuilder(t)
				b.addNode(aID, "public api", "go test ./api")
				b.add(Event{Kind: EventNodeStarted, Node: aID, Worktree: "wt/a"})
				return b
			},
		},
		{
			name: "healing, so nothing passed",
			build: func() *builder {
				b := newBuilder(t)
				b.add(Event{Kind: EventNodeAdded, Node: aID, Intent: "public api",
					Invariant: "go test ./api", Review: boolFlag(true)})
				b.add(Event{Kind: EventCheckFailed, Node: aID, Attempt: 1, Log: "nope"})
				return b
			},
		},
		{
			name: "approved twice",
			build: func() *builder {
				b := gated(t)
				b.add(Event{Kind: EventNodeApproved, Node: aID, Commit: "beef1234"})
				return b
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := tc.build()
			b.add(Event{Kind: EventNodeApproved, Node: aID, Commit: "beef1234"})
			_, err := Build("feat-test", b.events)
			if err == nil {
				t.Fatal("an approval with no gate waiting must not project")
			}
			if !errors.Is(err, ErrApprovalWithoutGate) {
				t.Errorf("err = %v, want ErrApprovalWithoutGate", err)
			}
			if !strings.Contains(err.Error(), Short(aID)) {
				t.Errorf("the error must name the node: %v", err)
			}
		})
	}
}

func TestApprovalStillRequiredAfterTheGateCloses(t *testing.T) {
	// Closing the gate with wp edit --no-review does not approve the node: it passed behind a
	// gate, and only an approval may carry it to VERIFIED. The record order says exactly that,
	// and the projection keeps the node REVIEW rather than reading the intent of the edit.
	b := gated(t)
	b.add(Event{Kind: EventNodeEdited, Node: aID, Review: boolFlag(false)})
	g := b.build()
	if got := g.Status(mustNode(t, g, aID)); got != StatusReview {
		t.Fatalf("status = %s, want REVIEW until a human approves", got)
	}
	b.add(Event{Kind: EventNodeApproved, Node: aID, Commit: "beef1234"})
	if got := g.Status(mustNode(t, b.build(), aID)); got != StatusVerified {
		t.Errorf("status = %s, want VERIFIED after the approval", got)
	}
}
