package ledger

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// maxLineBytes bounds one JSONL record: 32 KiB of captured output plus overhead.
const maxLineBytes = 4 << 20

// CorruptError names the line of a journal that cannot be parsed. State is
// rebuilt from the journal on every run, so a damaged line must be reported
// precisely instead of being skipped.
type CorruptError struct {
	Path string
	Line int
	Err  error
}

func (e *CorruptError) Error() string {
	return fmt.Sprintf("ledger: journal %s line %d: %v", e.Path, e.Line, e.Err)
}

func (e *CorruptError) Unwrap() error { return e.Err }

// IsCorrupt reports whether err comes from a damaged journal line.
func IsCorrupt(err error) bool {
	var ce *CorruptError
	return errors.As(err, &ce)
}

// JSONL stores a journal as one JSON object per line.
type JSONL struct {
	Path string
}

// NewJSONL returns storage for the given file.
func NewJSONL(path string) *JSONL { return &JSONL{Path: path} }

var _ Storage = (*JSONL)(nil)

// Exists reports whether the file is present.
func (s *JSONL) Exists() (bool, error) {
	_, err := os.Stat(s.Path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}

// Load parses every record of the file. A missing file is an empty journal.
//
// Reading takes the shared lock: a record lands with one append call, but the operating
// system still lets a concurrent reader observe it half-written, and such a line is
// indistinguishable from a damaged journal. Waiting for the writer turns "corrupt journal"
// into a statement about the content rather than about timing.
func (s *JSONL) Load() ([]Event, error) {
	release, err := lockStream(s.Path, false)
	if err != nil {
		return nil, fmt.Errorf("cannot lock stream for reading: %w", err)
	}
	defer release()
	return s.load()
}

// load is the unlocked body of Load. It must not be called while the caller already holds
// Exclusive(): advisory locks are per file description, so the same process would block on
// its own lock.
func (s *JSONL) load() ([]Event, error) {
	f, err := os.Open(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	events, line := make([]Event, 0, 64), 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), maxLineBytes)
	for scanner.Scan() {
		line++
		text := trimSpaceCR(scanner.Text())
		if text == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(text), &e); err != nil {
			return nil, &CorruptError{Path: s.Path, Line: line, Err: err}
		}
		events = append(events, e)
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, &CorruptError{Path: s.Path, Line: line + 1,
				Err: fmt.Errorf("record longer than %d bytes", maxLineBytes)}
		}
		return nil, err
	}
	return events, nil
}

// Exclusive takes an advisory write lock on the stream and returns its release function.
// A caller that must read the current end of the journal and append to it without a race
// takes the lock around both calls.
func (s *JSONL) Exclusive() (func() error, error) {
	return lockStream(s.Path, true)
}

// AppendLocked writes a record while the caller holds Exclusive().
func (s *JSONL) AppendLocked(e Event) error { return s.append(e) }

// Append writes one record under the stream lock, creating the parent directory.
func (s *JSONL) Append(e Event) error {
	release, err := s.Exclusive()
	if err != nil {
		return fmt.Errorf("cannot lock stream for append: %w", err)
	}
	defer release()
	return s.append(e)
}

// append performs the single write call that puts one record at the end of the file.
func (s *JSONL) append(e Event) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(s.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		return err
	}
	return f.Sync()
}

// lastSeqWindow is how much of the journal tail LastSeq reads before widening. A record with
// a stored invariant failure fits in it, so the normal case is one small read.
const lastSeqWindow = 64 << 10

// LastSeq returns the sequence number of the final record without loading the whole journal.
//
// It reads a window at the end of the file and drops the first line of that window: a boundary
// in the middle of a record is not a record, and parsing the fragment reports a damaged
// journal that is perfectly fine. When one record is larger than the window the read widens
// rather than guessing, so the number the next append continues from is always correct.
func (s *JSONL) LastSeq() (int64, error) {
	f, err := os.Open(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := info.Size()
	if size == 0 {
		return 0, nil
	}

	window := int64(lastSeqWindow)
	for {
		take := window
		if take > size {
			take = size
		}
		offset := size - take
		buf := make([]byte, take)
		if _, err := f.ReadAt(buf, offset); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if offset > 0 {
			cut := bytes.IndexByte(buf, '\n')
			if cut < 0 {
				if window >= maxLineBytes {
					return 0, fmt.Errorf("the final record is larger than %d bytes", maxLineBytes)
				}
				window *= 4
				continue
			}
			buf = buf[cut+1:]
		}
		lines := bytes.Split(bytes.TrimRight(buf, "\n"), []byte("\n"))
		for i := len(lines) - 1; i >= 0; i-- {
			line := bytes.TrimSpace(lines[i])
			if len(line) == 0 {
				continue
			}
			var probe struct {
				Seq int64 `json:"seq"`
			}
			if err := json.Unmarshal(line, &probe); err != nil {
				return 0, &CorruptError{Path: s.Path, Err: err}
			}
			return probe.Seq, nil
		}
		if window >= maxLineBytes {
			return 0, nil
		}
		window *= 4
	}
}

// Move relocates the journal under the stream lock, refusing to overwrite an existing
// archive.
func (s *JSONL) Move(dest string) error {
	release, err := s.Exclusive()
	if err != nil {
		return fmt.Errorf("cannot lock stream for archiving: %w", err)
	}
	defer release()
	return s.move(dest)
}

// LockFile names the advisory lock file belonging to a journal path. Exported for the caller that
// removes a stream: a journal deleted with its lock left behind is a file nobody owns, and it shows
// up in listings and in snapshots long after the stream is gone.
func LockFile(path string) string { return lockPathOf(path) }

// lockPathOf is the advisory lock file that belongs to a journal path.
func lockPathOf(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".lock")
}

// move is the unlocked body of Move.
func (s *JSONL) move(dest string) error {
	ok, err := s.Exists()
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("journal %s does not exist", s.Path)
	}
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("%s already exists", dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := os.Rename(s.Path, dest); err != nil {
		return err
	}
	// The stream is finished, so its lock is trash: leaving it behind dirties the journal
	// directories with files that no longer protect anything.
	_ = os.Remove(lockPathOf(s.Path))
	_ = os.Remove(lockPathOf(dest))
	return nil
}

// trimSpaceCR trims a line and tolerates CRLF journals edited on Windows.
func trimSpaceCR(text string) string {
	for len(text) > 0 && (text[len(text)-1] == '\n' || text[len(text)-1] == '\r') {
		text = text[:len(text)-1]
	}
	return text
}
