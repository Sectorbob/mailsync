// Package store keeps mailsync's files in its data directory:
//
//	state.json     what both sides last agreed on, per message ID (written atomically)
//	journal.jsonl  every change made at the provider, one JSON object per line, appended
//	approve        written by `mailsync approve N`: lets the next pass make up to N provider
//	               changes past the breaker; removed when used
package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Sectorbob/mailsync/internal/engine"
)

// State is what both sides last agreed on.
type State struct {
	Version int                       `json:"version"`
	Records map[string]*engine.Record `json:"records"`
}

// LoadState reads the state; a missing file is an empty state.
func LoadState(dir string) (*State, error) {
	st := &State{Version: 1, Records: map[string]*engine.Record{}}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("state.json: %w", err)
	}
	if st.Records == nil {
		st.Records = map[string]*engine.Record{}
	}
	return st, nil
}

// Save writes the state atomically: a new file, synced, renamed over the old.
func (st *State) Save(dir string) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, "state.json"), b)
}

func writeAtomic(path string, b []byte) error {
	tmp := path + ".new"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Entry is one journal line: a change made (or tried) at the provider.
type Entry struct {
	Time   time.Time     `json:"time"`
	Action engine.Action `json:"action"`
	Result string        `json:"result"` // "ok", or the error
	Undo   bool          `json:"undo,omitempty"`
}

// Journal appends entries to journal.jsonl, each synced to disk before the next change.
type Journal struct{ f *os.File }

// OpenJournal opens journal.jsonl for appending.
func OpenJournal(dir string) (*Journal, error) {
	f, err := os.OpenFile(filepath.Join(dir, "journal.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &Journal{f: f}, nil
}

// Add appends one entry and syncs it.
func (j *Journal) Add(e Entry) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := j.f.Write(append(b, '\n')); err != nil {
		return err
	}
	return j.f.Sync()
}

// Close closes the journal.
func (j *Journal) Close() error { return j.f.Close() }

// ReadJournal returns the entries at or after since, oldest first.
func ReadJournal(dir string, since time.Time) ([]Entry, error) {
	f, err := os.Open(filepath.Join(dir, "journal.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for n := 1; sc.Scan(); n++ {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("journal.jsonl line %d: %w", n, err)
		}
		if !e.Time.Before(since) {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// Approve lets the next pass make up to n provider changes past the breaker.
func Approve(dir string, n int) error {
	return writeAtomic(filepath.Join(dir, "approve"), []byte(strconv.Itoa(n)+"\n"))
}

// Approved returns the approved number of provider changes (0 if none).
func Approved(dir string) int {
	b, err := os.ReadFile(filepath.Join(dir, "approve"))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

// UseApproval removes the approval once a pass has used it.
func UseApproval(dir string) error {
	err := os.Remove(filepath.Join(dir, "approve"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
