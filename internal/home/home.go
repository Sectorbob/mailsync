// Package home works on the home server's folders only, over Stalwart's JMAP, a pass a
// minute: filters (Kyle's Sieve rules, run on new mail; filter.go) and a view (a unified inbox,
// "All Inboxes"; viewrules.go). Filters run first, so mail they file away never shows in the
// view. What they change reaches a provider only through its sync (mailsync's passes).
package home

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

// Config is the home service's configuration file.
type Config struct {
	Name         string     `json:"name,omitempty"` // in alerts' titles: "mailsync (home) failing"
	JMAP         string     `json:"jmap"`           // the home server's HTTP base, e.g. http://tailscale:8080
	User         string     `json:"user"`
	PasswordFile string     `json:"password_file"`
	Filters      []*Filter  `json:"filters,omitempty"`
	View         *View      `json:"view,omitempty"`
	Interval     string     `json:"interval"`
	Breaker      int        `json:"breaker"` // most messages taken out of their folder in one pass, per part
	DataDir      string     `json:"data_dir"`
	Ntfy         *pass.Ntfy `json:"ntfy,omitempty"`
	alerts       pass.Config
}

// View is a unified inbox: one folder holding every message of its sources (viewrules.go).
type View struct {
	Folder  string   `json:"folder"`  // top level, e.g. "All Inboxes"
	Archive string   `json:"archive"` // where your mail app archives, e.g. "Archive" (optional)
	Sources []Source `json:"sources"`
}

// Source is one folder the view holds, and its own archive (where a message archived from the
// view goes), if any.
type Source struct {
	Folder  string `json:"folder"`
	Archive string `json:"archive,omitempty"`
}

// Load reads and checks the configuration, and loads the filters' scripts (a relative script
// path is from the configuration file's folder).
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
	case len(c.Filters) == 0 && c.View == nil:
		return nil, errors.New("config: neither filters nor a view")
	case c.Breaker < 0:
		return nil, errors.New("config: breaker below 0")
	}
	seen := map[string]bool{}
	for _, f := range c.Filters {
		if f.Folder == "" || f.Script == "" || seen[f.Folder] {
			return nil, fmt.Errorf("config: filter %q: needs a folder (once) and a script", f.Folder)
		}
		if f.Root != "" && !strings.HasSuffix(f.Root, "/") {
			return nil, fmt.Errorf("config: filter %q: root %q must end in /", f.Folder, f.Root)
		}
		seen[f.Folder] = true
		if !filepath.IsAbs(f.Script) {
			f.Script = filepath.Join(filepath.Dir(file), f.Script)
		}
		if f.script, err = loadScript(f.Script); err != nil {
			return nil, err
		}
	}
	if v := c.View; v != nil {
		if v.Folder == "" || strings.Contains(v.Folder, "/") || strings.EqualFold(v.Folder, "INBOX") {
			return nil, fmt.Errorf("config: view folder %q: a top-level folder name, not INBOX", v.Folder)
		}
		if len(v.Sources) == 0 {
			return nil, errors.New("config: the view has no sources")
		}
		vs := map[string]bool{v.Folder: true}
		for _, s := range v.Sources {
			if s.Folder == "" || vs[s.Folder] {
				return nil, fmt.Errorf("config: view source %q: empty, the view, or twice", s.Folder)
			}
			vs[s.Folder] = true
		}
	}
	c.alerts = pass.Config{Name: c.Name, Ntfy: c.Ntfy, DataDir: c.DataDir}
	return &c, nil
}

// Alerts is the configuration pass.Notify and pass.Send take.
func (c *Config) Alerts() *pass.Config { return &c.alerts }

// state is what the service remembers between passes (data_dir/home.json).
type state struct {
	View string              `json:"view"` // the view mailbox's id: another one (recreated) starts over
	Recs map[string]Rec      `json:"recs"`
	Seen map[string][]string `json:"seen"` // per filtered mailbox id, the emails already filtered
}

func loadState(dir string) (*state, error) {
	st := &state{}
	b, err := os.ReadFile(filepath.Join(dir, "home.json"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(b, st); err != nil {
			return nil, fmt.Errorf("home.json: %w", err)
		}
	}
	if st.Recs == nil {
		st.Recs = map[string]Rec{}
	}
	if st.Seen == nil {
		st.Seen = map[string][]string{}
	}
	return st, nil
}

func (st *state) save(dir string) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	f := filepath.Join(dir, "home.json")
	if err := os.WriteFile(f+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(f+".new", f)
}

// Result is one pass's summary.
type Result struct {
	Plan                  bool
	New, Filtered         int // filters: new messages, and those the rules changed
	View                  string
	Messages              int
	Added, Dropped, Moved int
	Kept, ViewOnly        int
	Held                  int // changes held back by a breaker
	Failed                int
	Missing               []string // folders that don't exist (yet)
	BreakerTripped        bool
}

// Changed reports whether the pass changed (or, planning, would change) anything.
func (r Result) Changed() bool {
	return r.Filtered+r.Added+r.Dropped+r.Moved+r.Kept+r.Failed+r.Held > 0
}

func (r Result) String() string {
	var parts []string
	if r.New > 0 || r.Filtered > 0 {
		parts = append(parts, fmt.Sprintf("filters: %d new, %d changed by the rules", r.New, r.Filtered))
	}
	if r.View != "" {
		var v []string
		for _, p := range []struct {
			n    int
			what string
		}{{r.Added, "added"}, {r.Dropped, "taken out (left their source)"}, {r.Moved, "taken out of their source (done in the view)"}, {r.Kept, "kept out (removed from the view only)"}} {
			if p.n > 0 {
				v = append(v, fmt.Sprintf("%d %s", p.n, p.what))
			}
		}
		if len(v) == 0 {
			v = []string{"in step"}
		}
		s := fmt.Sprintf("view %q: %d messages; %s", r.View, r.Messages, strings.Join(v, ", "))
		if r.ViewOnly > 0 {
			s += fmt.Sprintf(" (+%d only in the view, left alone)", r.ViewOnly)
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 {
		parts = []string{"nothing new"}
	}
	s := strings.Join(parts, "; ")
	if r.Plan {
		s = "plan: " + s
	}
	if r.Failed > 0 {
		s += fmt.Sprintf(" (%d FAILED: see the log)", r.Failed)
	}
	if r.Held > 0 {
		s += fmt.Sprintf(" (breaker: %d held back)", r.Held)
	}
	if len(r.Missing) > 0 {
		s += fmt.Sprintf(" (no folder %s yet)", strings.Join(r.Missing, ", "))
	}
	return s
}

// session is one pass's connection and the folders by name and id.
type session struct {
	cl    *client
	paths map[string]string // id -> name
	ids   map[string]string // name -> id
}

func open(c *Config) (*session, error) {
	pw, err := pass.Secret(c.PasswordFile)
	if err != nil {
		return nil, err
	}
	cl, err := dial(c.JMAP, c.User, pw)
	if err != nil {
		return nil, err
	}
	paths, err := cl.mailboxes()
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for id, p := range paths {
		ids[p] = id
	}
	return &session{cl, paths, ids}, nil
}

func prefix(plan bool) string {
	if plan {
		return "plan:"
	}
	return "home:"
}

// Run makes one pass: the filters, then the view. plan: decide and log, change nothing.
func Run(c *Config, plan bool) (Result, error) {
	res := Result{Plan: plan}
	s, err := open(c)
	if err != nil {
		return res, err
	}
	st, err := loadState(c.DataDir)
	if err != nil {
		return res, err
	}
	if err := filters(c, s, st, &res); err != nil {
		return res, err
	}
	if c.View != nil {
		if err := view(c, s, st, &res); err != nil {
			return res, err
		}
	}
	if plan {
		return res, nil
	}
	if err := st.save(c.DataDir); err != nil {
		return res, err
	}
	if res.Failed > 0 {
		return res, fmt.Errorf("%d change(s) failed", res.Failed)
	}
	return res, nil
}

// apply makes patches (none when planning); refused ones are logged and counted.
func apply(s *session, plan bool, patches map[string]map[string]any, res *Result) (map[string]string, error) {
	if plan || len(patches) == 0 {
		return nil, nil
	}
	refused, err := s.cl.patch(patches)
	if err != nil {
		return nil, err
	}
	for id, why := range refused {
		log.Printf("FAILED %s: %s", id, why)
		res.Failed++
	}
	return refused, nil
}

// filters runs each filter on the messages new in its folder since the last pass. The first
// pass on a folder only notes what's there: rules apply to new mail (`home test` shows what
// they'd do to the rest).
func filters(c *Config, s *session, st *state, res *Result) error {
	type todo struct {
		f    *Filter
		fid  string
		now  []string
		news []string
	}
	var work []todo
	for _, f := range c.Filters {
		fid := s.ids[f.Folder]
		if fid == "" {
			res.Missing = append(res.Missing, f.Folder)
			continue
		}
		now, err := s.cl.inMailbox(fid)
		if err != nil {
			return err
		}
		before, known := st.Seen[fid]
		if !known {
			log.Printf("%s filter %s: %d messages there already, left as they are: the rules apply to new mail", prefix(res.Plan), f.Folder, len(now))
			st.Seen[fid] = now
			continue
		}
		var news []string
		for _, id := range now {
			if !slices.Contains(before, id) {
				news = append(news, id)
			}
		}
		work = append(work, todo{f, fid, now, news})
	}

	patches := map[string]map[string]any{}
	moves := 0
	type decided struct {
		about string
		o     Outcome
		f     *Filter
	}
	plans := map[string]decided{}
	for _, w := range work {
		res.New += len(w.news)
		if len(w.news) == 0 {
			continue
		}
		hs, err := s.cl.headers(w.news)
		if err != nil {
			return err
		}
		for _, id := range w.news {
			h, ok := hs[id]
			if !ok {
				continue // gone already
			}
			o, err := w.f.run(newMsg(h.fields, h.size))
			if err != nil {
				log.Printf("FAILED filter %s: %s: %v", w.f.Folder, h.about, err)
				res.Failed++
				continue
			}
			if !o.Changes() {
				if len(o.Ignored) > 0 {
					log.Printf("%s filter %s: %s: %s", prefix(res.Plan), w.f.Folder, h.about, o)
				}
				continue
			}
			p := map[string]any{}
			missing := ""
			for _, to := range o.Into {
				tid := s.ids[to]
				if tid == "" {
					missing = to
					break
				}
				p["mailboxIds/"+tid] = true
			}
			if missing != "" {
				log.Printf("FAILED filter %s: %s: no folder %q (make it, then the rule works on new mail)", w.f.Folder, h.about, missing)
				res.Failed++
				continue
			}
			if !o.Keep {
				p["mailboxIds/"+w.fid] = nil
				moves++
			}
			for _, k := range o.Flags {
				p["keywords/"+k] = true
			}
			patches[id] = p
			plans[id] = decided{h.about, o, w.f}
		}
	}
	if moves > c.Breaker {
		res.BreakerTripped = true
		res.Held += len(patches)
		msg := fmt.Sprintf("the rules would take %d new messages out of their folders in one pass (more than %d): none changed. See `mailsync home plan`; if that's right, raise \"breaker\" for one pass.", moves, c.Breaker)
		log.Printf("breaker: %s", msg)
		if !res.Plan {
			pass.Notify(c.Alerts(), "mailsync: breaker tripped", msg)
		}
		for _, w := range work { // decided again next pass
			var keep []string
			for _, id := range w.now {
				if _, held := patches[id]; !held {
					keep = append(keep, id)
				}
			}
			st.Seen[w.fid] = keep
		}
		return nil
	}
	for _, id := range slices.Sorted(func(yield func(string) bool) {
		for id := range plans {
			if !yield(id) {
				return
			}
		}
	}) {
		d := plans[id]
		log.Printf("%s filter %s: %s: %s", prefix(res.Plan), d.f.Folder, d.about, d.o)
	}
	refused, err := apply(s, res.Plan, patches, res)
	if err != nil {
		return err // nothing noted as filtered: decided again next pass
	}
	res.Filtered += len(patches) - len(refused)
	for _, w := range work {
		st.Seen[w.fid] = w.now // refused ones too: logged once, not retried every minute
	}
	return nil
}

// view keeps the view folder in step with its sources (viewrules.go).
func view(c *Config, s *session, st *state, res *Result) error {
	v := c.View
	res.View = v.Folder
	viewID := s.ids[v.Folder]
	if viewID == "" {
		if res.Plan {
			log.Printf("plan: would make the folder %q", v.Folder)
		} else {
			var err error
			if viewID, err = s.cl.createMailbox(v.Folder); err != nil {
				return err
			}
			log.Printf("made the folder %q", v.Folder)
		}
	}
	if viewID != st.View {
		st.View, st.Recs = viewID, map[string]Rec{} // a new view: start over
	}
	b := Boxes{View: viewID, Archive: s.ids[v.Archive], Sources: map[string]bool{}, Archives: map[string]string{}}
	var look []string
	if viewID != "" {
		look = append(look, viewID)
	}
	for _, src := range v.Sources {
		id := s.ids[src.Folder]
		if id == "" {
			res.Missing = append(res.Missing, src.Folder)
			continue
		}
		b.Sources[id] = true
		b.Archives[id] = s.ids[src.Archive]
		look = append(look, id)
	}
	var all []string
	for _, mb := range look {
		e, err := s.cl.inMailbox(mb)
		if err != nil {
			return err
		}
		all = append(all, e...)
	}
	slices.Sort(all)
	cur, err := s.cl.mailboxIDs(slices.Compact(all))
	if err != nil {
		return err
	}
	changes, keep, viewOnly := decide(b, cur, st.Recs)
	res.ViewOnly = len(viewOnly)
	for _, mbs := range cur {
		for src := range b.Sources {
			if mbs[src] {
				res.Messages++
				break
			}
		}
	}
	name := func(ids []string) string {
		var n []string
		for _, id := range ids {
			n = append(n, s.paths[id])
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
		msg := fmt.Sprintf("%d messages to take out of their source folders in one pass (more than %d): none taken. If that's what you did in %q, raise \"breaker\" for one pass.", moves, c.Breaker, v.Folder)
		log.Printf("breaker: %s", msg)
		if !res.Plan {
			pass.Notify(c.Alerts(), "mailsync: breaker tripped", msg)
		}
	}
	var noted []string
	for _, ch := range changes {
		if ch.Kind == "dismiss" || ch.Kind == "move-out" && !tripped {
			noted = append(noted, ch.Email)
		}
	}
	about, err := s.cl.describe(noted)
	if err != nil {
		about = map[string]string{}
	}
	label := func(id string) string {
		if a := about[id]; a != "" {
			return a
		}
		return id
	}
	patches := map[string]map[string]any{}
	for _, ch := range changes {
		switch {
		case ch.Kind == "move-out" && tripped:
			if r, ok := st.Recs[ch.Email]; ok {
				keep[ch.Email] = r // unchanged: decided again next pass
			}
			res.Held++
			continue
		case ch.Kind == "move-out":
			log.Printf("%s %s: done in %q, so out of %s too (now in %s)", prefix(res.Plan), label(ch.Email), v.Folder, name(ch.From), name(ch.To))
			res.Moved++
		case ch.Kind == "add":
			res.Added++
		case ch.Kind == "drop":
			res.Dropped++
		case ch.Kind == "dismiss":
			log.Printf("%s %s: removed from %q only: kept out of it, left in its folder", prefix(res.Plan), label(ch.Email), v.Folder)
			res.Kept++
		}
		if len(ch.Patch) > 0 {
			p := map[string]any{}
			for mb, add := range ch.Patch {
				if add {
					p["mailboxIds/"+mb] = true
				} else {
					p["mailboxIds/"+mb] = nil
				}
			}
			patches[ch.Email] = p
		}
	}
	refused, err := apply(s, res.Plan, patches, res)
	if err != nil {
		return err // nothing saved: decided again next pass
	}
	for id := range refused {
		if r, ok := st.Recs[id]; ok {
			keep[id] = r
		} else {
			delete(keep, id)
		}
	}
	if !res.Plan {
		st.Recs = keep
	}
	return nil
}

// Test runs a filter's script (or another script, "-" for standard input) on a folder's newest
// n messages and reports what it would do to each it changes. Changes nothing.
func Test(c *Config, folder, scriptFile string, n int) error {
	var f *Filter
	for _, x := range c.Filters { // the folder's own filter, else the one whose root is longest
		if x.Folder == folder {
			f = x
			break
		}
		if strings.HasPrefix(folder, x.Root) && (f == nil || len(x.Root) > len(f.Root)) {
			f = x
		}
	}
	if f == nil {
		if scriptFile == "" {
			return fmt.Errorf("no filter for %q: give -script", folder)
		}
		f = &Filter{Folder: folder}
	}
	t := *f
	t.Folder = folder
	if scriptFile != "" {
		sc, err := loadScript(scriptFile)
		if err != nil {
			return err
		}
		t.script = sc
	}
	s, err := open(c)
	if err != nil {
		return err
	}
	fid := s.ids[folder]
	if fid == "" {
		return fmt.Errorf("no folder %q", folder)
	}
	ids, err := s.cl.latest(fid, n)
	if err != nil {
		return err
	}
	hs, err := s.cl.headers(ids)
	if err != nil {
		return err
	}
	matched := 0
	for _, id := range ids {
		h, ok := hs[id]
		if !ok {
			continue
		}
		o, err := t.run(newMsg(h.fields, h.size))
		switch {
		case err != nil:
			fmt.Printf("%s\n    error: %v\n", h.about, err)
		case o.Changes() || len(o.Ignored) > 0:
			matched++
			fmt.Printf("%s\n    %s\n", h.about, o)
		}
	}
	root := t.Root
	if root == "" {
		root = "(top level)"
	}
	fmt.Printf("-- %d of the newest %d in %s matched (folder names from %s)\n", matched, len(ids), folder, root)
	return nil
}
