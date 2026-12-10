package ledger

import (
	"fmt"
	"path/filepath"
	"sync"
	"time"
	"uuid"
)

// Storage is the persistence boundary of a journal. Declaring it here keeps the
// ledger independent of the file system layout, and the CLI wires one Ledger to
// the concrete stream file of the active feature.
type Storage interface {
	// Exists reports whether the journal file is present.
	Exists() (bool, error)
	// Load returns every record in order. A missing file is an empty journal.
	Load() ([]Event, error)
	// Append writes one record, taking the stream lock.
	Append(Event) error
	// AppendLocked writes a record while the caller holds Exclusive.
	AppendLocked(Event) error
	// LastSeq returns the sequence number of the final record, zero for an empty stream.
	LastSeq() (int64, error)
	// Exclusive serialises writers on the stream and returns its release function.
	Exclusive() (func() error, error)
	// Move relocates the journal file, refusing to overwrite.
	Move(dest string) error
}

// Ledger is the journal of one feature stream: append-only writes plus replay.
type Ledger struct {
	feature string
	path    string
	storage Storage

	mu     sync.Mutex
	loaded bool
	events []Event
}

// New returns a ledger for a feature, backed by storage. path is only used for
// messages and archive destinations.
func New(feature, path string, storage Storage) *Ledger {
	return &Ledger{feature: feature, path: path, storage: storage}
}

// Feature is the stream name this ledger belongs to.
func (l *Ledger) Feature() string { return l.feature }

// Path is the journal location the ledger was created for.
func (l *Ledger) Path() string { return l.path }

// Exists reports whether the stream has any records yet.
func (l *Ledger) Exists() (bool, error) { return l.storage.Exists() }

// ReplayAll projects nothing: it returns the raw journal in stored order. The
// caller turns the records into a graph, so a stream can be read without this
// package knowing what a node is.
func (l *Ledger) ReplayAll() ([]Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.ensureLoaded(); err != nil {
		return nil, err
	}
	out := make([]Event, len(l.events))
	copy(out, l.events)
	return out, nil
}

// Count returns the number of records currently loaded.
func (l *Ledger) Count() (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.ensureLoaded(); err != nil {
		return 0, err
	}
	return len(l.events), nil
}

// Record appends one fact to the journal and returns it with the assigned
// sequence number and timestamp.
func (l *Ledger) Record(kind Kind, node uuid.UUID, data any) (Event, error) {
	payload, err := payloadFor(kind, data)
	if err != nil {
		return Event{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.ensureLoaded(); err != nil {
		return Event{}, err
	}
	// The lock spans reading the end of the journal and appending, so two wp processes
	// writing one stream cannot mint the same record number.
	release, err := l.storage.Exclusive()
	if err != nil {
		return Event{}, fmt.Errorf("ledger: cannot lock stream %q: %w", l.feature, err)
	}
	defer release()

	next, err := l.storage.LastSeq()
	if err != nil {
		return Event{}, fmt.Errorf("ledger: cannot read the end of stream %q: %w", l.feature, err)
	}
	if n := len(l.events); n > 0 && l.events[n-1].Seq >= next {
		next = l.events[n-1].Seq
	}
	e := Event{
		Seq:  next + 1,
		TS:   now(),
		Kind: kind,
		Node: node,
		Data: payload,
	}
	if err := l.storage.AppendLocked(e); err != nil {
		return Event{}, fmt.Errorf("ledger: append %s: %w", kind, err)
	}
	l.events = append(l.events, e)
	return e, nil
}

// Archive moves the journal into dir (usually .waypoint/archive) after a merge,
// and returns the destination path.
func (l *Ledger) Archive(dir string) (string, error) {
	dest := filepath.Join(dir, l.feature+".jsonl")
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.storage.Move(dest); err != nil {
		return "", fmt.Errorf("ledger: archive stream %q: %w", l.feature, err)
	}
	l.events = nil
	l.loaded = false
	return dest, nil
}

// ensureLoaded reads the journal once per process run.
func (l *Ledger) ensureLoaded() error {
	if l.loaded {
		return nil
	}
	events, err := l.storage.Load()
	if err != nil {
		return err
	}
	l.events = events
	l.loaded = true
	return nil
}

// now is a single clock source so records of one run are ordered consistently.
func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }
