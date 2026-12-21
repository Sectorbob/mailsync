// Package view keeps a home folder holding every message of some others: a unified inbox
// ("All Inboxes": INBOX, Proton/INBOX, Gmail/INBOX), over Stalwart's JMAP. See rules.go.
package view

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Sectorbob/mailsync/internal/pass"
)

// Config is a view's configuration file.
type Config struct {
	Name         string      `json:"name,omitempty"` // in alerts' titles: "mailsync (inbox) failing"
	JMAP         string      `json:"jmap"`           // the home server's HTTP base, e.g. http://tailscale:8080
	User         string      `json:"user"`
	PasswordFile string      `json:"password_file"`
	View         string      `json:"view"`    // the view folder, top level, e.g. "All Inboxes"
	Sources      []Source    `json:"sources"` // the folders it holds
	Archive      string      `json:"archive"` // where your mail app archives, e.g. "Archive" (optional)
	Interval     string      `json:"interval"`
	Breaker      int         `json:"breaker"` // most messages taken out of their source in one pass
	DataDir      string      `json:"data_dir"`
	Ntfy         *pass.Ntfy  `json:"ntfy,omitempty"`
	alerts       pass.Config // for pass.Notify: name, ntfy, data_dir
}

// Source is one folder the view holds, and its own archive (where a message archived from the
// view goes), if any.
type Source struct {
	Folder  string `json:"folder"`
	Archive string `json:"archive,omitempty"`
}

// Load reads and checks a view's configuration.
func Load(file string) (*Config, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var c Config
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if c.Interval == "" {
		c.Interval = "1m"
	}
	if c.Breaker == 0 {
		c.Breaker = 200
	}
	switch every, err := time.ParseDuration(c.Interval); {
	case err != nil || every < 10*time.Second:
		return nil, fmt.Errorf("config: interval %q: at least 10s", c.Interval)
	case c.JMAP == "" || c.User == "" || c.PasswordFile == "" || c.DataDir == "":
		return nil, errors.New("config: jmap, user, password_file and data_dir are needed")
	case c.View == "" || strings.Contains(c.View, "/") || strings.EqualFold(c.View, "INBOX"):
		return nil, fmt.Errorf("config: view %q: a top-level folder name, not INBOX", c.View)
	case len(c.Sources) == 0:
		return nil, errors.New("config: no sources")
	case c.Breaker < 0:
		return nil, errors.New("config: breaker below 0")
	}
	seen := map[string]bool{c.View: true}
	for _, s := range c.Sources {
		if s.Folder == "" || seen[s.Folder] {
			return nil, fmt.Errorf("config: source %q: empty, the view, or twice", s.Folder)
		}
		seen[s.Folder] = true
	}
	c.alerts = pass.Config{Name: c.Name, Ntfy: c.Ntfy, DataDir: c.DataDir}
	return &c, nil
}

// Alerts is the configuration pass.Notify and pass.Send take.
func (c *Config) Alerts() *pass.Config { return &c.alerts }

// state is what the view remembers between passes (data_dir/view.json).
type state struct {
	View string         `json:"view"` // the view mailbox's id: another one (recreated) starts over
	Recs map[string]Rec `json:"recs"`
}

func loadState(dir string) (*state, error) {
	st := &state{Recs: map[string]Rec{}}
	b, err := os.ReadFile(filepath.Join(dir, "view.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("view.json: %w", err)
	}
	if st.Recs == nil {
		st.Recs = map[string]Rec{}
	}
	return st, nil
}

func (st *state) save(dir string) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	f := filepath.Join(dir, "view.json")
	if err := os.WriteFile(f+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(f+".new", f)
}

// Result is one pass's summary.
type Result struct {
	View                                  string
	Messages, Added, Dropped, Moved, Kept int
	ViewOnly, Held                        int
	Missing                               []string // sources that don't exist (yet)
	BreakerTripped, Plan                  bool
}

func (r Result) String() string {
	s := fmt.Sprintf("view %q: %d messages", r.View, r.Messages)
	if r.Plan {
		s = "plan: " + s
	}
	var parts []string
	for _, p := range []struct {
		n    int
		what string
	}{{r.Added, "added"}, {r.Dropped, "taken out (left their source)"}, {r.Moved, "taken out of their source (done in the view)"}, {r.Kept, "kept out (removed from the view only)"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.what))
		}
	}
	if len(parts) == 0 {
		parts = []string{"in step"}
	}
	s += "; " + strings.Join(parts, ", ")
	if r.Held > 0 {
		s += fmt.Sprintf(" (breaker: %d held back)", r.Held)
	}
	if r.ViewOnly > 0 {
		s += fmt.Sprintf(" (+%d only in the view, left alone)", r.ViewOnly)
	}
	if len(r.Missing) > 0 {
		s += fmt.Sprintf(" (no folder %s yet)", strings.Join(r.Missing, ", "))
	}
	return s
}

// Run makes one pass; plan: decide and log, change nothing.
func Run(c *Config, plan bool) (Result, error) {
	res := Result{View: c.View, Plan: plan}
	pw, err := pass.Secret(c.PasswordFile)
	if err != nil {
		return res, err
	}
	cl, err := dial(c.JMAP, c.User, pw)
	if err != nil {
		return res, err
	}
	paths, err := cl.mailboxes()
	if err != nil {
		return res, err
	}
	ids := map[string]string{}
	for id, p := range paths {
		ids[p] = id
	}
	st, err := loadState(c.DataDir)
	if err != nil {
		return res, err
	}
	viewID := ids[c.View]
	if viewID == "" {
		if plan {
			log.Printf("plan: would make the folder %q", c.View)
		} else {
			if viewID, err = cl.createMailbox(c.View); err != nil {
				return res, err
			}
			log.Printf("made the folder %q", c.View)
		}
	}
	if viewID != st.View {
		st = &state{View: viewID, Recs: map[string]Rec{}} // a new view: start over
	}
	b := Boxes{View: viewID, Archive: ids[c.Archive], Sources: map[string]bool{}, Archives: map[string]string{}}
	look := []string{}
	if viewID != "" {
		look = append(look, viewID)
	}
	for _, s := range c.Sources {
		id := ids[s.Folder]
		if id == "" {
			res.Missing = append(res.Missing, s.Folder)
			continue
		}
		b.Sources[id] = true
		b.Archives[id] = ids[s.Archive]
		look = append(look, id)
	}
	var all []string
	for _, mb := range look {
		e, err := cl.inMailbox(mb)
		if err != nil {
			return res, err
		}
		all = append(all, e...)
	}
	slices.Sort(all)
	cur, err := cl.mailboxIDs(slices.Compact(all))
	if err != nil {
		return res, err
	}
	changes, keep, viewOnly := decide(b, cur, st.Recs)
	res.ViewOnly = len(viewOnly)
	for _, mbs := range cur {
		for s := range b.Sources {
			if mbs[s] {
				res.Messages++
				break
			}
		}
	}

	name := func(ids []string) string {
		var n []string
		for _, id := range ids {
			n = append(n, paths[id])
		}
		return strings.Join(n, ", ")
	}
	moves := 0
	for _, ch := range changes {
		if ch.Kind == "move-out" {
			moves++
		}
	}
	tripped := moves > c.Breaker
	if tripped {
		res.BreakerTripped = true
		msg := fmt.Sprintf("%d messages to take out of their source folders in one pass (more than %d): none taken. If that's what you did in %q, raise \"breaker\" for one pass.", moves, c.Breaker, c.View)
		log.Printf("breaker: %s", msg)
		if !plan {
			pass.Notify(c.Alerts(), "mailsync: breaker tripped", msg)
		}
	}
	var noted []string // changes the log names, by date, sender and subject
	for _, ch := range changes {
		if ch.Kind == "dismiss" || ch.Kind == "move-out" && !tripped {
			noted = append(noted, ch.Email)
		}
	}
	about, err := cl.describe(noted)
	if err != nil {
		about = map[string]string{} // the ids, then
	}
	label := func(id string) string {
		if a := about[id]; a != "" {
			return a
		}
		return id
	}
	patch := map[string]map[string]bool{}
	for _, ch := range changes {
		switch {
		case ch.Kind == "move-out" && tripped:
			keep[ch.Email] = st.Recs[ch.Email] // unchanged: decided again next pass
			res.Held++
			continue
		case ch.Kind == "move-out":
			log.Printf("%s %s: done in %q, so out of %s too (now in %s)", prefix(plan), label(ch.Email), c.View, name(ch.From), name(ch.To))
			res.Moved++
		case ch.Kind == "add":
			res.Added++
		case ch.Kind == "drop":
			res.Dropped++
		case ch.Kind == "dismiss":
			log.Printf("%s %s: removed from %q only: kept out of it, left in its folder", prefix(plan), label(ch.Email), c.View)
			res.Kept++
		}
		if len(ch.Patch) > 0 {
			patch[ch.Email] = ch.Patch
		}
	}
	if plan {
		return res, nil
	}
	if len(patch) > 0 {
		refused, err := cl.patch(patch)
		if err != nil {
			return res, err // nothing saved: the next pass decides again
		}
		for id, why := range refused {
			log.Printf("FAILED %s: %s", id, why)
			if r, ok := st.Recs[id]; ok {
				keep[id] = r
			} else {
				delete(keep, id)
			}
		}
		if len(refused) > 0 {
			err = fmt.Errorf("%d change(s) refused", len(refused))
		}
		st.Recs = keep
		if serr := st.save(c.DataDir); serr != nil {
			return res, serr
		}
		return res, err
	}
	st.Recs = keep
	return res, st.save(c.DataDir)
}

func prefix(plan bool) string {
	if plan {
		return "plan:"
	}
	return "view:"
}
