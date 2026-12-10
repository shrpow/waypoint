package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"uuid"
	"waypoint/internal/ledger"
	"waypoint/internal/workspace"
)

// 'wp fsck' answers the question every other command of wp assumes away: is my .waypoint
// consistent. A crash between a git call and a journal append, a run killed while it was writing, a
// hand edit of a record the tool was supposed to own - all of them leave a store that half the
// commands read fine and the other half refuses. The audit says what is wrong, where, and what is
// safe to remove; --fix removes only that.
//
// The rule underneath the safety: the journal is the state. A finding about a record is never
// fixable, because only the owner of that decision can say what it should have said. An orphan is
// fixable, because it is state no journal owns - and only when the journal that should own it can be
// projected: while a stream's graph is unreadable, everything under it might still be live.

// fsckKind names the state findings, which the ledger audit cannot see because they live outside a
// journal file.
const (
	fsckWorktree  = "worktree"
	fsckBranch    = "branch"
	fsckLock      = "lock"
	fsckClaim     = "claim"
	fsckSession   = "session"
	fsckWriter    = "writer"
	fsckJournal   = "journal"
	fsckProjector = "projection"
	fsckFixed     = "fixed"
)

// fsckRow is one line of the report: the stream it belongs to, what kind of problem it is, the
// detail, and - for the state findings - the removal the --fix run would perform.
type fsckRow struct {
	Stream  string `json:"stream"`
	Line    int    `json:"line,omitempty"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Fixable bool   `json:"fixable"`

	// remove is what 'wp fsck --fix' does about this row, and is nil for every row it must not
	// touch: a record of a journal, or the state of a stream whose journal cannot be projected.
	remove func() (string, error) `json:"-"`
	// write is the other half of a fix. Not everything an audit finds is something to delete: a
	// retired selection file leaves only once its decision has somewhere else to live, so the fix
	// for it is a record in the journal that owns the answer.
	write func() (string, error) `json:"-"`
}

// fsckStream is the audit of one journal file.
type fsckStream struct {
	feature  string
	path     string
	archived bool
	records  int

	// writers counts the builds that appended to this journal, and handovers records where one took
	// over from another. The audit reports these as warnings: provenance, not damage.
	writers    map[string]writerSpan
	handovers  []handover
	lastWriter string
	// the last handover, kept for the document: where a journal changed authors, and between whom
	handoverAt   int64
	handoverFrom string
	handoverTo   string

	// findings are the problems with the records themselves; rows are the same findings as report
	// lines, so the text and the document cannot disagree about the count.
	findings []ledger.Finding
	rows     []fsckRow

	// projects is false when the graph could not be built: the audit then names the damage and stops,
	// because it no longer knows which sandboxes are live.
	projects bool
	// savedRefs are the wp/survive refs this journal recorded a save for: the insurance is only
	// insurance while a journal can answer for it, and a ref no journal owns is state no one
	// accounts for.
	savedRefs map[string]bool
	// handles and branches are what this journal claims: a directory or a branch outside them is
	// state no journal owns.
	handles  map[string]bool
	branches map[string]bool

	// nodeCount is what the projection held, reported next to the record count so a reader can see a
	// journal whose records did not become a graph.
	nodeCount int
}

// fsckOrphans is the state no journal owns, grouped by what it is, so a caller can act on one class
// without reading prose.
type fsckOrphans struct {
	Worktrees []fsckRow `json:"worktrees"`
	Branches  []fsckRow `json:"branches"`
	Locks     []fsckRow `json:"locks"`
}

// fsckReport is the whole answer of one invocation. rows holds what the audit found and still
// finds: a --fix run takes the rows it removed out of it, so the report of the same invocation says
// what is left rather than what used to be there.
type fsckReport struct {
	streams []*fsckStream
	rows    []fsckRow
	// writerNotes are the provenance warnings gathered while auditing: reported to the reader, never
	// counted as findings.
	writerNotes []string

	// groups indexes the audited journals by feature name, so the state walk below does not rebuild
	// it for every directory it opens.
	groups map[string][]*fsckStream

	// branch is what the working copy is on, which is the branch a legacy journal should have
	// claimed when it was planned.
	branch string
}

// fixable counts the rows 'wp fsck --fix' would remove.
func (r *fsckReport) fixable() int {
	n := 0
	for _, row := range r.rows {
		if row.Fixable {
			n++
		}
	}
	return n
}

// cmdFsck audits the store: every journal it can find, then the state no journal accounts for.
func cmdFsck(a *app, in *invocation) error {
	if len(in.args) > 1 {
		return errf(CodeBadArgs, "wp fsck takes one feature name at most").
			withHint("wp fsck audits every stream, wp fsck <feature> audits one")
	}
	ws, err := a.repo()
	if err != nil {
		return err
	}
	l := a.layout()

	feature := ""
	if len(in.args) == 1 {
		feature, err = validFeatureName(in.args[0])
		if err != nil {
			return err
		}
	}
	report, err := a.auditStore(l, ws, feature)
	if err != nil {
		return err
	}
	fixed := []fsckRow{}
	if in.Bool("fix") {
		fixed = report.fix()
	}
	return report.finish(a, in.Bool("fix"), fixed, feature)
}

// auditStore reads the journals and then the files beside them. The store is walked in a stable
// order so two runs of the same broken repository print the same report.
func (a *app) auditStore(l layout, ws *workspace.Workspace, feature string) (*fsckReport, error) {
	report := &fsckReport{rows: []fsckRow{}}
	// The branch of the working copy is what a legacy journal should have claimed: the stream was
	// planned here, and the record that says so was simply not written yet.
	report.branch, _ = ws.CurrentBranch()
	targets, err := a.fsckTargets(l, feature)
	if err != nil {
		return nil, err
	}
	for _, target := range targets {
		s, err := a.auditJournal(target.feature, target.path, target.archived)
		if err != nil {
			return nil, err
		}
		report.streams = append(report.streams, s)
		// The writer audit belongs to the report, not the journal read: a disagreement is a fact about
		// this build facing these files, and the audit runs after every file is in.
		report.fsckWriters(s)
		report.rows = append(report.rows, s.rows...)
	}
	// A feature with both an active and an archived journal holds two graphs under one name, and
	// every command picks the active one silently.
	report.groups = report.byFeature()
	for name, group := range report.groups {
		if len(group) > 1 {
			report.rows = append(report.rows, fsckRow{
				Stream: name, Kind: fsckJournal,
				Message: fmt.Sprintf("stream %q has %d journals: %s",
					name, len(group), strings.Join(pathsOf(group), " and ")),
			})
		}
	}
	if err := report.fsckState(a, l, ws, feature); err != nil {
		return nil, err
	}
	report.fsckSurvival(ws)
	report.fsckSessions(a, ws)
	sortRows(report.rows)
	return report, nil
}

type fsckTarget struct {
	feature  string
	path     string
	archived bool
}

// fsckTargets lists the journals to audit: one feature when it was named, every stream and every
// archive otherwise. A named stream with no journal is an audit finding, never a created file.
func (a *app) fsckTargets(l layout, feature string) ([]fsckTarget, error) {
	if feature != "" {
		out := []fsckTarget{}
		if fileExists(l.stream(feature)) {
			out = append(out, fsckTarget{feature: feature, path: l.stream(feature)})
		}
		if fileExists(l.archived(feature)) {
			out = append(out, fsckTarget{feature: feature, path: l.archived(feature), archived: true})
		}
		if len(out) == 0 {
			return nil, errf(CodeNoStream, "no journal for stream %q", feature).
				withHint("wp stream list shows the streams of this repository; nothing was written")
		}
		return out, nil
	}
	var out []fsckTarget
	for _, dir := range []struct {
		path     string
		archived bool
	}{{l.streams(), false}, {l.archives(), true}} {
		files, err := listStreamFiles(dir.path)
		if err != nil {
			return nil, errf(CodeIO, "cannot read %s: %v", a.rel(dir.path), err)
		}
		for _, path := range files {
			out = append(out, fsckTarget{
				feature:  strings.TrimSuffix(filepath.Base(path), ".jsonl"),
				path:     path,
				archived: dir.archived,
			})
		}
	}
	return out, nil
}

// auditJournal reads one file with the ledger audit and projects its graph. Both are reads that
// create nothing: the audit brings back the records it could parse, so no second pass - and no
// stream lock - is needed to project them.
func (a *app) auditJournal(feature, path string, archived bool) (*fsckStream, error) {
	s := &fsckStream{
		feature: feature, path: path, archived: archived,
		projects: true, handles: map[string]bool{}, branches: map[string]bool{},
		savedRefs: map[string]bool{},
		writers:   map[string]writerSpan{},
		findings:  []ledger.Finding{}, rows: []fsckRow{},
	}
	result, err := ledger.Fsck(path)
	if err != nil {
		return nil, errf(CodeIO, "cannot read the journal %s: %v", a.rel(path), err)
	}
	s.records = result.Records
	for _, f := range result.Findings {
		s.findings = append(s.findings, f)
		s.rows = append(s.rows, fsckRow{
			Stream: feature, Line: f.Line, Kind: f.Kind, Message: f.Message,
		})
	}
	for _, ev := range result.Events {
		if saved, ok := ev.Data.(*ledger.WorkSaved); ok && saved.Ref != "" {
			s.savedRefs[saved.Ref] = true
		}
		s.noteWriter(ev)
	}
	g, perr := project(feature, result.Events)
	if perr != nil {
		// The projection speaks for itself: its message is the finding, verbatim, because a
		// rewording would drop the node handle that makes it actionable.
		s.projects = false
		s.rows = append(s.rows, fsckRow{
			Stream: feature, Kind: fsckProjector, Message: perr.Error(),
		})
		return s, nil
	}
	s.nodeCount = g.Len()
	for _, n := range g.Nodes() {
		s.handles[ledger.Short(n.ID)] = true
		if n.Alias != "" {
			s.handles[n.Alias] = true
		}
		if n.Branch != "" {
			s.branches[n.Branch] = true
		}
		if n.Worktree != "" {
			s.handles[strings.TrimSuffix(filepath.Base(n.Worktree), "/")] = true
		}
	}
	return s, nil
}

// byFeature groups the audited journals by stream name.
func (r *fsckReport) byFeature() map[string][]*fsckStream {
	out := map[string][]*fsckStream{}
	for _, s := range r.streams {
		out[s.feature] = append(out[s.feature], s)
	}
	return out
}

// live reports what the journals of one feature claim. A feature nobody audited has no claim, which
// is what makes its directories orphans; a feature whose journal could not be projected is refused,
// because an audit that cannot read the state cannot declare anything dead.
func (r *fsckReport) live(feature string) (handles, branches map[string]bool, known bool) {
	group := r.groups[feature]
	if len(group) == 0 {
		return nil, nil, false
	}
	handles, branches = map[string]bool{}, map[string]bool{}
	for _, s := range group {
		if !s.projects {
			return nil, nil, false
		}
		for handle := range s.handles {
			handles[handle] = true
		}
		for branch := range s.branches {
			branches[branch] = true
		}
	}
	return handles, branches, true
}

// fsckState walks the files beside the journals and reports the ones no journal owns.
// noteWriter accumulates the authors of a journal: which builds appended records, how many each, and
// the sequence where a handover happened. "unknown" means the record predates attribution and is
// never counted as a disagreement - a journal written by an older wp is history, not damage.
func (s *fsckStream) noteWriter(ev ledger.Event) {
	who := ev.Writer
	if who == "" {
		who = "unknown"
	}
	span, seen := s.writers[who]
	if !seen {
		span = writerSpan{wp: who, first: ev.Seq}
	}
	span.records++
	span.last = ev.Seq
	s.writers[who] = span
	// The handover is judged against the previous record, not against whether this author has been
	// met before: a journal that goes 0.5.0, 0.3.1, 0.5.0 has two handovers and one repeated author.
	if s.lastWriter != "" && who != s.lastWriter {
		s.handovers = append(s.handovers, handover{at: ev.Seq, from: s.lastWriter, to: who})
	}
	s.lastWriter = who
}

// writerSpan is one build's share of a journal.
type writerSpan struct {
	wp          string
	records     int
	first, last int64
}

// handover is the moment a journal changed hands, which is the fact that answers "when did this
// stream stop being written by the binary I thought it was written by".
type handover struct {
	at       int64
	from, to string
}

// fsckWriters reports the authors that disagree with the running build. A stream written by another
// version is not itself wrong - journals outlive releases - but a record written by an older binary
// carries the semantics that binary believed, and that is the first thing a reader needs to know when
// a graph looks impossible. This is how a 0.3.1 'wp edit' inside a 0.4.0 stream stops being a mystery.
func (r *fsckReport) fsckWriters(s *fsckStream) {
	if len(s.writers) == 0 {
		return
	}
	names := make([]string, 0, len(s.writers))
	for who := range s.writers {
		names = append(names, who)
	}
	sort.Strings(names)

	for _, who := range names {
		span := s.writers[who]
		if who == "unknown" || who == ledger.BuildVersion {
			continue
		}
		// A warning, not a finding: a journal written by several builds is provenance, not damage,
		// and making it a finding would turn 'wp fsck' red for every stream that survives a release
		// bump - which is the normal case, not the alarming one.
		// The sentence names the two versions and stops. How wp itself gets built is not something a
		// report about someone's work should teach: the fact a reader needs is the mismatch, and the
		// rest they already know or can look up once.
		r.writerNotes = append(r.writerNotes, fmt.Sprintf(
			"stream %q holds %d record(s) written by wp %s; this build is %s - read what wp %s meant "+
				"before trusting the state these records produced",
			s.feature, span.records, who, ledger.BuildVersion, who))
	}
	for _, h := range s.handovers {
		r.writerNotes = append(r.writerNotes, fmt.Sprintf(
			"stream %s changed writer at seq %d: wp %s handed over to wp %s",
			s.feature, h.at, h.from, h.to))
	}
	// The handover list belongs to the stream document, so a machine reader can see the same fact.
	if len(s.handovers) > 0 {
		last := s.handovers[len(s.handovers)-1]
		s.handoverAt, s.handoverFrom, s.handoverTo = last.at, last.from, last.to
	}
}

// writerView renders the journal authors for the document, oldest sequence first by writer name so
// the output is stable between runs.
// handoverView names the last writer change in this journal, if there was one.
func (s *fsckStream) handoverView() map[string]any {
	if s.handoverAt == 0 {
		return nil
	}
	return map[string]any{"seq": s.handoverAt, "from": s.handoverFrom, "to": s.handoverTo}
}

func (s *fsckStream) writerView() []map[string]any {
	if len(s.writers) == 0 {
		return nil
	}
	names := make([]string, 0, len(s.writers))
	for who := range s.writers {
		names = append(names, who)
	}
	sort.Strings(names)
	out := make([]map[string]any, 0, len(names))
	for _, who := range names {
		span := s.writers[who]
		out = append(out, map[string]any{
			"wp": span.wp, "records": span.records, "first": span.first, "last": span.last,
		})
	}
	return out
}

// fsckSurvival audits the insurance refs: every ref under wp/survive/ must be recorded by some
// journal, and every record must point at a ref that still exists. A ref no journal owns is state
// nobody accounts for - the same class of finding as an orphan sandbox, one level down.
func (r *fsckReport) fsckSurvival(ws *workspace.Workspace) {
	owned := map[string]bool{}
	for _, s := range r.streams {
		for ref := range s.savedRefs {
			owned[ref] = true
		}
	}
	res, err := ws.Git().Run(nil, ws.Root(), "for-each-ref", "--format=%(refname)",
		"refs/wp/survive/**")
	if err != nil {
		r.rows = append(r.rows, fsckRow{Kind: fsckJournal,
			Message: "cannot read the survival refs: " + err.Error()})
		return
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(res.Out()), "\n") {
		if line == "" {
			continue
		}
		seen[line] = true
		if !owned[line] {
			r.rows = append(r.rows, fsckRow{Kind: "survival",
				Message: fmt.Sprintf("ref %s holds work no journal recorded a save for", line)})
		}
	}
	for _, s := range r.streams {
		for ref := range s.savedRefs {
			if !seen[ref] {
				r.rows = append(r.rows, fsckRow{Stream: s.feature, Kind: "survival",
					Message: fmt.Sprintf("journal %s records a save at %s, but the ref is gone",
						s.feature, ref)})
			}
		}
	}
}

// fsckSessions audits the refs that mark an open assembly. A ref whose journal holds no unfinished
// MERGE_STARTED is litter: the session was completed, aborted, or lost, and the ref is the only
// thing still claiming otherwise. It is cleanup, not a session, so it belongs here rather than to
// 'wp merge --abort' - the same division as a .lock without a journal or a worktree without a node.
func (r *fsckReport) fsckSessions(a *app, ws *workspace.Workspace) {
	res, err := ws.Git().Run(nil, ws.Root(), "for-each-ref", "--format=%(refname)",
		"refs/wp/merge/**")
	if err != nil {
		r.rows = append(r.rows, fsckRow{Kind: fsckJournal,
			Message: "cannot read the session refs: " + err.Error()})
		return
	}
	for _, line := range strings.Split(strings.TrimSpace(res.Out()), "\n") {
		if line == "" {
			continue
		}
		// refs/wp/merge/<feature>
		feature := strings.TrimPrefix(line, "refs/wp/merge/")
		if feature == "" || strings.Contains(feature, "/") {
			continue
		}
		s, serr := a.openStream(feature)
		_, _, _, _, open := s.graph.OpenMerge()
		if serr != nil || !s.exists || !open {
			why := "no journal of that stream is open"
			if serr == nil && s.exists {
				why = "its journal holds no unfinished session"
			}
			r.rows = append(r.rows, fsckRow{
				Stream: feature, Kind: fsckSession, Fixable: true,
				Message: fmt.Sprintf("%s marks a merge session %s: run 'wp merge --continue' or "+
					"'wp merge --abort' before removing it", line, why),
				remove: func() (string, error) {
					if derr := ws.DropSessionRef(feature); derr != nil {
						return "", derr
					}
					return line, nil
				},
			})
		}
	}
}

func (r *fsckReport) fsckState(a *app, l layout, ws *workspace.Workspace, feature string) error {
	// r.groups was built by auditStore and no stream has been added since; the rows below only read it.
	if err := r.fsckWorktrees(a, l, ws, feature); err != nil {
		return err
	}
	if err := r.fsckBranches(l, ws, feature); err != nil {
		return err
	}
	if err := r.fsckLocks(a, l, feature); err != nil {
		return err
	}
	r.fsckClaims(a, l)
	return nil
}

// fsckWorktrees looks under .waypoint/worktrees/<feature>/<handle>.
func (r *fsckReport) fsckWorktrees(a *app, l layout, ws *workspace.Workspace, feature string) error {
	entries, err := os.ReadDir(l.worktrees())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return errf(CodeIO, "cannot read %s: %v", filepath.Base(l.worktrees()), err)
	}
	for _, dir := range entries {
		name := dir.Name()
		if !dir.IsDir() || (feature != "" && name != feature) {
			continue
		}
		streamDir := filepath.Join(l.worktrees(), name)
		handles, err := os.ReadDir(streamDir)
		if err != nil {
			return errf(CodeIO, "cannot read %s: %v", a.rel(streamDir), err)
		}
		for _, entry := range handles {
			if !entry.IsDir() {
				continue
			}
			handle := entry.Name()
			path := filepath.Join(streamDir, handle)
			owned, _, known := r.live(name)
			switch {
			case !known && r.hasUnprojectable(name):
				r.add(fsckRow{
					Stream: name, Kind: fsckWorktree,
					Message: fmt.Sprintf("%s: the journal of %q cannot be projected, so nothing "+
						"under it can be called dead", a.rel(path), name),
				})
			case !known:
				r.add(fsckRow{
					Stream: name, Kind: fsckWorktree, Fixable: true,
					Message: fmt.Sprintf("%s: no stream %q exists to own it", a.rel(path), name),
					remove:  removeSandbox(a, ws, l, path),
				})
			case !owned[handle]:
				r.add(fsckRow{
					Stream: name, Kind: fsckWorktree, Fixable: true,
					Message: fmt.Sprintf("%s: no node of stream %q has the handle %s",
						a.rel(path), name, handle),
					remove: removeSandbox(a, ws, l, path),
				})
			}
		}
	}
	return nil
}

// fsckBranches looks at the temporary branches wp/<feature>/<handle>.
func (r *fsckReport) fsckBranches(l layout, ws *workspace.Workspace, feature string) error {
	branches, err := ws.ListBranches(workspace.BranchPrefix)
	if err != nil {
		return errf(CodeGit, "%v", err)
	}
	for _, branch := range branches {
		name, handle, ok := splitBranchName(branch)
		if !ok || (feature != "" && name != feature) {
			continue
		}
		_, owned, known := r.live(name)
		switch {
		case !known && r.hasUnprojectable(name):
			r.add(fsckRow{
				Stream: name, Kind: fsckBranch,
				Message: fmt.Sprintf("branch %s: the journal of %q cannot be projected, "+
					"so the branch cannot be called dead", branch, name),
			})
		case !known:
			r.add(fsckRow{
				Stream: name, Kind: fsckBranch, Fixable: true,
				Message: fmt.Sprintf("branch %s: no stream %q exists to own it", branch, name),
				remove:  removeBranch(ws, branch),
			})
		case !owned[branch] && !r.knowsHandle(name, handle):
			r.add(fsckRow{
				Stream: name, Kind: fsckBranch, Fixable: true,
				Message: fmt.Sprintf("branch %s: no node of stream %q references it", branch, name),
				remove:  removeBranch(ws, branch),
			})
		}
	}
	return nil
}

// fsckLocks looks for the advisory lock files of journals that are gone. A lock outlives its journal
// when a move or a drop is interrupted, and then it protects a file nobody has.
func (r *fsckReport) fsckLocks(a *app, l layout, feature string) error {
	for _, dir := range []string{l.streams(), l.archives()} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return errf(CodeIO, "cannot read %s: %v", filepath.Base(dir), err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".lock") {
				continue
			}
			journal := strings.TrimSuffix(strings.TrimPrefix(name, "."), ".lock")
			if fileExists(filepath.Join(dir, journal)) {
				continue
			}
			lock := filepath.Join(dir, name)
			stream := strings.TrimSuffix(journal, ".jsonl")
			if feature != "" && stream != feature {
				continue
			}
			r.add(fsckRow{
				Stream: stream, Kind: fsckLock, Fixable: true,
				Message: fmt.Sprintf("%s: the journal %s is gone", a.rel(lock), journal),
				remove: func() (string, error) {
					if err := os.Remove(lock); err != nil && !os.IsNotExist(err) {
						return "", err
					}
					return "lock " + a.rel(lock), nil
				},
			})
		}
	}
	return nil
}

// fsckClaims audits the claim a stream makes on a branch, which is the only shape of "which stream
// works here" the tool keeps: a record in the stream's own journal. A journal that states no branch is
// invisible to 'wp status' unless it is named by --stream or matches the branch name, and that is the
// kind of half-declared state an audit exists to say out loud. --fix binds each to the branch the
// repository is on now, which is what was true the day they were written.
//
// The 0.4.0 selection file (.waypoint/active) has no branch here any more. Two releases carried the
// migration, and no journal in this repository has produced the file since: reading a state that
// cannot exist is how an audit starts inventing findings about nothing.
func (r *fsckReport) fsckClaims(a *app, l layout) {
	files, err := listStreamFiles(l.streams())
	if err != nil {
		return
	}
	branch := r.branch
	for _, path := range files {
		feature := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		bound, _, _ := journalClaim(path)
		if bound != "" {
			continue
		}
		if feature == branchToStream(branch) {
			// A stream named after the branch is what the fallback already answers with, so an
			// absent claim costs nothing here. Binding it would be a record for the record.
			continue
		}
		msg := fmt.Sprintf("stream %q claims no branch: 'wp status' answers for it only by --stream", feature)
		if branch == "" {
			r.add(fsckRow{Stream: feature, Kind: fsckClaim, Message: msg + " (HEAD is unreadable, nothing to bind)"})
			continue
		}
		// The branch may also be spoken for by a journal that did claim it: binding a second stream
		// onto it here would make the fix itself install the ambiguity it exists to remove.
		holder, _ := a.claimFor(l, branch)
		if holder != "" && holder != feature {
			// A claim is a decision, and --fix does not invent one: binding this stream would take
			// the branch from the stream that holds it, which is what 'wp stream claim' is for.
			r.add(fsckRow{Stream: feature, Kind: fsckClaim,
				Message: msg + fmt.Sprintf("; branch %q belongs to %q - 'wp stream claim %s' decides",
					branch, holder, feature)})
			continue
		}
		r.add(fsckRow{Stream: feature, Kind: fsckClaim, Fixable: true,
			Message: msg + "; --fix binds it to " + branch,
			write: func() (string, error) {
				s, err := a.openStream(feature)
				if err != nil {
					return "", err
				}
				if _, err := s.ledger.Record(ledger.KindStreamBound, uuid.Nil(),
					ledger.StreamBound{Branch: branch, Reason: "wp fsck --fix"}); err != nil {
					return "", err
				}
				return fmt.Sprintf("branch %s claimed by stream %s", branch, feature), nil
			},
		})
	}
}

// hasJournal reports whether any audited file belongs to the feature.
func (r *fsckReport) hasJournal(feature string) bool {
	for _, s := range r.streams {
		if s.feature == feature {
			return true
		}
	}
	return false
}

// hasUnprojectable reports that the feature has a journal the audit could not turn into a graph.
func (r *fsckReport) hasUnprojectable(feature string) bool {
	for _, s := range r.groups[feature] {
		if !s.projects {
			return true
		}
	}
	return false
}

// knowsHandle is the conservative half of the branch rule: a branch named after a handle that some
// node of the stream still holds is a branch wp might be using, even when the node recorded a
// different branch name.
func (r *fsckReport) knowsHandle(feature, handle string) bool {
	owned, _, known := r.live(feature)
	return known && owned[handle]
}

// fix removes every orphan the audit is certain about. It never writes a journal, never rewrites a
// record and never touches a node: the findings it cannot remove are the ones it reports and leaves.
func (r *fsckReport) fix() []fsckRow {
	kept := []fsckRow{}
	doable := []fsckRow{}
	for _, row := range r.rows {
		if !row.Fixable || (row.remove == nil && row.write == nil) {
			kept = append(kept, row)
			continue
		}
		doable = append(doable, row)
	}
	sort.SliceStable(doable, func(i, j int) bool {
		return removalRank(doable[i].Kind) < removalRank(doable[j].Kind)
	})

	fixed := []fsckRow{}
	for _, row := range doable {
		// A write runs first: the record has to exist before the file that held it is taken away.
		if row.write != nil {
			what, err := row.write()
			if err != nil {
				kept = append(kept, fsckRow{Stream: row.Stream, Kind: row.Kind, Fixable: row.remove != nil,
					Message: fmt.Sprintf("%s: cannot record it: %v", row.Message, err)})
				continue
			}
			fixed = append(fixed, fsckRow{Stream: row.Stream, Kind: fsckFixed, Message: "recorded " + what})
			if row.remove == nil {
				continue
			}
		}
		what, err := row.remove()
		if err != nil {
			// The orphan is still there and now it has a reason: report the failure, not a removal.
			kept = append(kept, fsckRow{
				Stream: row.Stream, Kind: row.Kind, Line: row.Line, Fixable: true,
				Message: fmt.Sprintf("%s: cannot remove it: %v", row.Message, err),
			})
			continue
		}
		if what == "" {
			kept = append(kept, row)
			continue
		}
		fixed = append(fixed, fsckRow{Stream: row.Stream, Kind: fsckFixed, Message: "removed " + what})
	}
	sortRows(kept)
	sortRows(fixed)
	r.rows = kept
	return fixed
}

// removalRank is the order the fixes are applied in: git refuses to delete a branch a worktree has
// checked out, so the sandbox goes first, and a lock is last because it is the only class whose
// journal could still show up meanwhile.
func removalRank(kind string) int {
	switch kind {
	case fsckWorktree:
		return 0
	case fsckBranch:
		return 1
	default:
		return 2
	}
}

// removeSandbox deletes a directory under wp's own worktrees root, through the same workspace
// cleanup every other command uses. The path is re-checked here, because this is the one call site
// that deletes a directory it was not handed by a journal.
func removeSandbox(a *app, ws *workspace.Workspace, l layout, path string) func() (string, error) {
	return func() (string, error) {
		root := l.worktrees() + string(filepath.Separator)
		if !strings.HasPrefix(path, root) {
			return "", fmt.Errorf("%s is not under %s", path, root)
		}
		if err := ws.RemoveWorktree(path); err != nil {
			return "", err
		}
		// A directory git does not know as a worktree survives 'worktree remove': the leftover of an
		// interrupted 'wp start' is exactly that, and leaving it would make --fix report a removal it
		// did not perform.
		if fileExists(path) {
			if err := os.RemoveAll(path); err != nil {
				return "", err
			}
		}
		return "sandbox " + a.rel(path), nil
	}
}

// removeBranch deletes a temporary branch wp owns, through the same workspace call every other
// command of wp uses for it. A branch that vanished between the audit and the fix is the state the
// fix wanted, so it is reported as removed rather than as a failure.
func removeBranch(ws *workspace.Workspace, name string) func() (string, error) {
	return func() (string, error) {
		if !strings.HasPrefix(name, workspace.BranchPrefix) {
			return "", fmt.Errorf("%s is not a wp branch", name)
		}
		exists, err := ws.BranchExists(name)
		if err != nil {
			return "", err
		}
		if exists {
			if err := ws.DeleteBranch(name, true); err != nil {
				return "", err
			}
		}
		return "branch " + name, nil
	}
}

// rowsOfKind filters a report by the kind of finding, for the grouped form of the document.
func rowsOfKind(rows []fsckRow, kind string) []fsckRow {
	out := []fsckRow{}
	for _, row := range rows {
		if row.Kind == kind {
			out = append(out, row)
		}
	}
	return out
}

// finish prints the report and returns the code of the audit: 1 when it found something to say,
// which is the check speaking and not a crash.
func (r *fsckReport) finish(a *app, fix bool, fixed []fsckRow, feature string) error {
	grouped := fsckOrphans{
		Worktrees: rowsOfKind(r.rows, fsckWorktree),
		Branches:  rowsOfKind(r.rows, fsckBranch),
		Locks:     rowsOfKind(r.rows, fsckLock),
	}
	remaining := len(r.rows)
	streams := make([]map[string]any, 0, len(r.streams))
	for _, s := range r.streams {
		streams = append(streams, map[string]any{
			"feature":  s.feature,
			"journal":  a.rel(s.path),
			"archived": s.archived,
			"records":  s.records,
			"nodes":    s.nodeCount,
			"findings": s.findings,
			"writers":  s.writerView(),
			"handover": s.handoverView(),
			"fixable":  s.projects && r.hasFixableFor(s.feature),
		})
	}
	next := "wp status"
	switch {
	case remaining > 0 && r.fixable() > 0:
		next = "wp fsck --fix"
	case remaining > 0:
		next = "wp stream list"
	case len(fixed) > 0:
		next = "wp fsck"
	}
	if feature != "" {
		next = strings.Replace(next, "wp fsck", "wp fsck "+feature, 1)
	}

	if a.json {
		if err := a.emit("fsck", map[string]any{
			"stream":        feature,
			"streams":       streams,
			"findings":      r.rows,
			"orphans":       grouped,
			"fixed":         fixed,
			"next_command":  next,
			"clean":         remaining == 0 && len(fixed) == 0,
			"finding_count": remaining,
			"fixable":       r.fixable(),
			"writer_notes":  r.writerNotes,
		}); err != nil {
			return err
		}
		if remaining > 0 {
			return a.reported()
		}
		return nil
	}
	// Provenance warnings are printed whatever else the audit found, and they never change the exit
	// code: a journal written by more than one build is a fact a reader should hear, not damage.
	for _, note := range r.writerNotes {
		fmt.Fprintf(a.stderr, "warning: %s\n", note)
	}
	if remaining == 0 && len(fixed) == 0 {
		fmt.Fprint(a.stdout, "no problems found\n")
		return nil
	}
	r.printRows(a, fixed)
	fmt.Fprintf(a.stdout, "%d finding(s)", remaining)
	if len(fixed) > 0 {
		fmt.Fprintf(a.stdout, ", %d orphan(s) removed", len(fixed))
	}
	fmt.Fprintln(a.stdout)
	if !fix && r.fixable() > 0 {
		fmt.Fprintf(a.stdout, "run 'wp fsck --fix'\n")
	}
	if remaining > 0 {
		return a.reported()
	}
	return nil
}

// printRows writes the report: one indented line per finding, in the columns the shape promises -
// the stream, what kind of problem it is, the detail - on one flat line each, because the widths of
// stream names and findings differ per run and padding turns the report into a diagram.
func (r *fsckReport) printRows(a *app, fixed []fsckRow) {
	for _, row := range r.rows {
		fmt.Fprintf(a.stdout, "%s %s %s\n", row.Stream, row.Kind, row.detail())
	}
	for _, row := range fixed {
		fmt.Fprintf(a.stdout, "%s %s %s\n", row.Stream, fsckFixed, row.detail())
	}
}

// hasFixableFor asks whether one stream contributes a removable orphan.
func (r *fsckReport) hasFixableFor(feature string) bool {
	for _, row := range r.rows {
		if row.Fixable && row.Stream == feature {
			return true
		}
	}
	return false
}

// detail words one row for the text report: a record finding leads with its line, because the fix is
// to open the file at that line.
func (f fsckRow) detail() string {
	if f.Line > 0 {
		return fmt.Sprintf("line %d: %s", f.Line, f.Message)
	}
	return f.Message
}

// add records one row of the report.
func (r *fsckReport) add(row fsckRow) {
	r.rows = append(r.rows, row)
}

// splitBranchName reads wp/<feature>/<handle> back. A branch with another shape is wp's own naming
// mistake and is reported by the rule that follows, not guessed at here.
func splitBranchName(branch string) (feature, handle string, ok bool) {
	if !strings.HasPrefix(branch, workspace.BranchPrefix) {
		return "", "", false
	}
	parts := strings.Split(strings.TrimPrefix(branch, workspace.BranchPrefix), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func pathsOf(group []*fsckStream) []string {
	out := make([]string, 0, len(group))
	for _, s := range group {
		out = append(out, s.path)
	}
	return out
}

// sortRows puts the report in stream order, then file order, so a damaged journal lists its records
// by line and two runs of the same store print the same thing.
func sortRows(rows []fsckRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Stream != rows[j].Stream {
			return rows[i].Stream < rows[j].Stream
		}
		if rows[i].Line != rows[j].Line {
			return rows[i].Line < rows[j].Line
		}
		return rows[i].Kind < rows[j].Kind
	})
}
