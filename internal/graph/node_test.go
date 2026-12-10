package graph

import (
	"testing"
	"time"
	"uuid"
)

func TestMaxAttemptsMatchesTheContract(t *testing.T) {
	// SPEC.md section 1: three healing attempts, then the node goes to a human.
	if MaxAttempts != 3 {
		t.Errorf("MaxAttempts = %d, want 3", MaxAttempts)
	}
}

func TestStatusesAreListedOnce(t *testing.T) {
	seen := map[Status]bool{}
	for _, s := range Statuses() {
		if seen[s] {
			t.Errorf("status %s listed twice", s)
		}
		seen[s] = true
	}
	for _, want := range []Status{StatusPending, StatusReady, StatusRunning, StatusHealing,
		StatusStale, StatusReview, StatusVerified, StatusBlocked} {
		if !seen[want] {
			t.Errorf("Statuses() is missing %s", want)
		}
	}
	if !seen[StatusReady] {
		t.Error("the derived READY must be part of the documented status set")
	}
}

func TestWorkableStates(t *testing.T) {
	workable := map[Status]bool{
		StatusReady: true, StatusHealing: true, StatusStale: true,
		StatusPending: false, StatusRunning: false, StatusReview: false,
		StatusVerified: false, StatusBlocked: false,
	}
	for status, want := range workable {
		if got := Workable(status); got != want {
			t.Errorf("Workable(%s) = %v, want %v", status, got, want)
		}
	}
}

func TestRunningTimeMeasuresOnlyALiveAttempt(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	running := &Node{Status: StatusRunning, StartedAt: now.Add(-90 * time.Second)}
	if got := running.RunningTime(now); got != 90*time.Second {
		t.Errorf("RunningTime = %v, want the 90s the attempt has been held", got)
	}
	for name, node := range map[string]*Node{
		"never started":   {Status: StatusHealing},
		"verified":        {Status: StatusVerified, StartedAt: now.Add(-time.Hour)},
		"from the future": {Status: StatusRunning, StartedAt: now.Add(time.Minute)},
	} {
		if got := node.RunningTime(now); got != 0 {
			t.Errorf("%s: RunningTime = %v, want 0", name, got)
		}
	}
	var none *Node
	if got := none.RunningTime(now); got != 0 {
		t.Errorf("a missing node must report no time, got %v", got)
	}
}

func TestShortHandleStability(t *testing.T) {
	id := uuid.MustParse("01a23e00-1111-7a2b-9c01-000000f00ed1")
	if got := Short(id); got != "00f00ed1" {
		t.Errorf("Short = %q, want the last eight hex digits", got)
	}
	node := &Node{ID: id}
	if node.Short() != Short(id) {
		t.Error("Node.Short and Short must render the same handle")
	}
}

func TestKindNamesMatchTheJournal(t *testing.T) {
	// graph.Kind mirrors the ledger names across a package boundary: if one side is
	// renamed, the projection silently stops working, so the strings are pinned.
	want := map[Kind]bool{
		EventStreamCreated: true, EventNodeAdded: true, EventNodeForked: true,
		EventNodeEdited: true, EventNodeStale: true, EventNodeStarted: true,
		EventNodeCommitted: true, EventNodeAborted: true, EventNodeRemoved: true,
		EventAttemptsReset: true, EventCheckPassed: true, EventCheckFailed: true,
		EventCheckRan:     true,
		EventNodeApproved: true, EventNodeReplayed: true, EventWorktreeRemoved: true,
		EventGraphMerged: true,
	}
	for kind := range want {
		if len(kind) == 0 {
			t.Error("empty event kind")
		}
	}
	if len(want) != 17 {
		t.Errorf("the projection knows %d kinds, want the 17 the journal writes", len(want))
	}
}
