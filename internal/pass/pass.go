package pass

import (
	"errors"
	"fmt"
	"log"
	"maps"
	"net/mail"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Sectorbob/mailsync/internal/engine"
	"github.com/Sectorbob/mailsync/internal/imapx"
	"github.com/Sectorbob/mailsync/internal/store"
)

// Result of one pass, for the log and the tests.
type Result struct {
	Mode            Mode
	Provider, Home  int // messages seen on each side
	HomeOnly        int // at home without an ID: never synced
	Unplaced        int // at the provider (all_folder) but in no synced folder: left alone
	NoID            int // at the provider without an ID (without_id skip): left alone
	Duplicates      int // IDs two different provider messages share: left alone on both sides
	Actions         map[engine.Kind]int
	ProviderHeld    int // provider changes held back (pull mode, the breaker)
	Failed          int
	BreakerTripped  bool
	ProviderPlanned int
}

func (r Result) String() string {
	var parts []string
	kinds := make([]string, 0, len(r.Actions))
	for k := range r.Actions {
		kinds = append(kinds, string(k))
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		parts = append(parts, fmt.Sprintf("%s %d", k, r.Actions[engine.Kind(k)]))
	}
	s := fmt.Sprintf("mode %s: provider %d, home %d messages", r.Mode, r.Provider, r.Home)
	if r.HomeOnly > 0 {
		s += fmt.Sprintf(" (+%d only at home)", r.HomeOnly)
	}
	if r.Unplaced > 0 {
		s += fmt.Sprintf(" (+%d unplaced at the provider: see plan)", r.Unplaced)
	}
	if r.NoID > 0 {
		s += fmt.Sprintf(" (+%d without an ID at the provider, left alone)", r.NoID)
	}
	if r.Duplicates > 0 {
		s += fmt.Sprintf(" (+%d IDs shared by different messages, left alone: see plan)", r.Duplicates)
	}
	if len(parts) > 0 {
		s += "; " + strings.Join(parts, ", ")
	} else {
		s += "; in step"
	}
	if r.ProviderHeld > 0 {
		s += fmt.Sprintf("; %d provider change(s) held back", r.ProviderHeld)
	}
	if r.Failed > 0 {
		s += fmt.Sprintf("; %d FAILED", r.Failed)
	}
	return s
}

// Run does one pass in mode m (the config's mode unless overridden). In Plan mode it writes
// nothing, and prints each action if printPlan (the plan command; the service only logs counts).
func Run(c *Config, m Mode, printPlan bool) (Result, error) {
	res := Result{Mode: m, Actions: map[engine.Kind]int{}}
	ppw, err := password(c.Provider.PasswordFile)
	if err != nil {
		return res, err
	}
	hpw, err := password(c.Home.PasswordFile)
	if err != nil {
		return res, err
	}
	st, err := store.LoadState(c.DataDir)
	if err != nil {
		return res, err
	}

	puser, err := c.Provider.login()
	if err != nil {
		return res, err
	}
	huser, err := c.Home.login()
	if err != nil {
		return res, err
	}
	prov, err := imapx.Dial("provider", c.Provider.Addr, puser, ppw, c.Provider.RequestsPerMinute, c.Provider.TLS)
	if err != nil {
		return res, err
	}
	defer prov.Close()
	home, err := imapx.Dial("home", c.Home.Addr, huser, hpw, c.Home.RequestsPerMinute, c.Home.TLS)
	if err != nil {
		return res, err
	}
	defer home.Close()

	// What each side holds now, by message ID, in the provider's folder names.
	pAll, err := prov.Folders("*")
	if err != nil {
		return res, err
	}
	pFolders := slices.DeleteFunc(slices.Clone(pAll), c.excluded)
	if !slices.Contains(pFolders, c.ProviderTrash) {
		return res, fmt.Errorf("provider: no trash folder %q", c.ProviderTrash)
	}
	if err := c.checkNames(pFolders); err != nil {
		return res, err
	}
	pView := map[string][]engine.Loc{}
	// dups: IDs that two different provider messages share (one folder holding the ID twice, or
	// the all-mail view). Merging them would keep one and lose the other at home: left alone.
	dups := map[string][]string{}   // ID -> where it was seen twice
	dated := map[string]time.Time{} // ID -> its earliest arrival at the provider: copies go oldest first
	seen := func(id string, when time.Time) {
		if d, ok := dated[id]; !ok || when.Before(d) {
			dated[id] = when
		}
	}
	for _, f := range pFolders {
		msgs, err := prov.Scan(f, c.IDHeader)
		if err != nil {
			return res, err
		}
		here := map[string]bool{}
		for _, m := range msgs {
			if m.ID == "" {
				if c.WithoutID != "skip" {
					return res, fmt.Errorf("provider: %q uid %d has no %s header", f, m.UID, c.IDHeader)
				}
				res.NoID++
				continue
			}
			if here[m.ID] {
				dups[m.ID] = append(dups[m.ID], f)
			}
			here[m.ID] = true
			pView[m.ID] = append(pView[m.ID], engine.Loc{Folder: f, UID: m.UID, Flags: m.Flags})
			seen(m.ID, m.Date)
			res.Provider++
		}
	}
	// Every message the provider has, from its all-mail view: those in no synced folder are
	// unplaced (snoozed, scheduled, ...): still there, so never taken for deleted.
	unplaced := map[string]engine.Loc{} // ID -> where it is in the all-mail view
	if c.AllFolder != "" {
		if !slices.Contains(pAll, c.AllFolder) {
			return res, fmt.Errorf("provider: no all_folder %q", c.AllFolder)
		}
		if c.UnplacedHome != "" && slices.Contains(pFolders, c.UnplacedHome) {
			return res, fmt.Errorf("provider: has a folder %q, the name of unplaced_home: choose another", c.UnplacedHome)
		}
		msgs, err := prov.Scan(c.AllFolder, c.IDHeader)
		if err != nil {
			return res, err
		}
		inAll := map[string]bool{}
		for _, m := range msgs {
			if m.ID == "" {
				continue
			}
			if inAll[m.ID] {
				dups[m.ID] = append(dups[m.ID], c.AllFolder)
			}
			inAll[m.ID] = true
			seen(m.ID, m.Date)
			if _, ok := pView[m.ID]; !ok {
				unplaced[m.ID] = engine.Loc{Folder: c.AllFolder, UID: m.UID, Flags: m.Flags}
			}
		}
	}
	for id := range dups {
		res.Provider -= len(pView[id])
		delete(pView, id)
		delete(unplaced, id)
	}
	res.Duplicates = len(dups)
	res.Unplaced = len(unplaced)
	hFolders, err := home.Folders(c.HomePrefix + "*")
	if err != nil {
		return res, err
	}
	hView := map[string][]engine.Loc{}
	for _, hf := range hFolders {
		f := c.providerName(strings.TrimPrefix(hf, c.HomePrefix))
		msgs, err := home.Scan(hf, c.IDHeader)
		if err != nil {
			return res, err
		}
		for _, m := range msgs {
			if m.ID == "" {
				res.HomeOnly++
				continue
			}
			hView[m.ID] = append(hView[m.ID], engine.Loc{Folder: f, UID: m.UID, Flags: m.Flags})
			res.Home++
		}
	}

	// Sanity: if the provider suddenly shows far fewer messages than we know of, something is
	// wrong there (a half-synced Bridge, a login to the wrong account): touch nothing.
	if n := len(st.Records); n > 20 && len(pView)+len(unplaced) < n/2 {
		err := fmt.Errorf("the provider shows %d messages, %d were known: nothing done (check the provider, then run again)", len(pView), n)
		notify(c, "mailsync stopped", err.Error())
		return res, notified{err}
	}

	// Decide, for every message either side or the state knows.
	ids := map[string]bool{}
	for id := range st.Records {
		ids[id] = true
	}
	for id := range pView {
		ids[id] = true
	}
	for id := range hView {
		ids[id] = true
	}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		if _, ok := unplaced[id]; ok {
			continue // where it is at the provider is unknown: nothing to decide; its record stays
		}
		if _, ok := dups[id]; ok {
			continue // two messages, one ID: left alone on both sides; its record stays
		}
		sorted = append(sorted, id)
	}
	byDate := func() { // oldest first, so a mailbox's first copy is stored in date order
		slices.SortFunc(sorted, func(a, b string) int {
			if c := dated[a].Compare(dated[b]); c != 0 {
				return c
			}
			return strings.Compare(a, b)
		})
	}
	byDate()
	o := engine.Options{ProviderTrash: c.ProviderTrash, ProviderHas: func(f string) bool { return slices.Contains(pFolders, f) }}
	decisions := map[string]engine.Decision{}
	for _, id := range sorted {
		d := engine.Decide(id, st.Records[id], pView[id], hView[id], o)
		decisions[id] = d
		for _, a := range d.Actions {
			if a.Provider() {
				res.ProviderPlanned++
			}
		}
	}
	// Unplaced, never seen before and not at home: copied into unplaced_home, one way. Its record
	// says it's in the provider folder unplaced_home (which the provider doesn't have): if it gets a
	// real folder there, that's a move at the provider, and the home copy follows. Unplaced and
	// known (or at home already): nothing, whatever happens to it at home.
	if c.UnplacedHome != "" {
		for id, l := range unplaced {
			rec := st.Records[id]
			// Copied home as unplaced, and moved at home into a synced provider folder: given
			// that folder at the provider (in full mode, as any provider change)
			if rec != nil && slices.Equal(rec.Folders, []string{c.UnplacedHome}) && len(hView[id]) == 1 {
				to := hView[id][0].Folder
				if to != c.UnplacedHome && slices.Contains(pFolders, to) {
					placed := *rec
					placed.Folders = []string{to}
					decisions[id] = engine.Decision{
						Actions: []engine.Action{{Kind: engine.PlaceProvider, ID: id, From: c.AllFolder, UID: l.UID, To: to,
							Reason: "unplaced, moved at home: given this folder at the provider"}},
						Record:  &placed,
						Pending: rec,
					}
					res.ProviderPlanned++
					sorted = append(sorted, id)
				}
				continue
			}
			if rec != nil {
				continue
			}
			if len(hView[id]) > 0 {
				// At home without a record: its copy went in, and the pass stopped before the record
				// was kept (a connection lost). Kept now as the unplaced copy it is.
				flags := slices.DeleteFunc(slices.Clone(l.Flags), func(f string) bool { return !slices.Contains(engine.SyncedFlags, f) })
				slices.Sort(flags)
				decisions[id] = engine.Decision{Record: &engine.Record{Folders: []string{c.UnplacedHome}, Flags: flags}}
				sorted = append(sorted, id)
				continue
			}
			flags := slices.DeleteFunc(slices.Clone(l.Flags), func(f string) bool { return !slices.Contains(engine.SyncedFlags, f) })
			slices.Sort(flags)
			decisions[id] = engine.Decision{
				Actions: []engine.Action{{Kind: engine.CopyHome, ID: id, From: c.AllFolder, UID: l.UID, To: c.UnplacedHome, Add: flags,
					Reason: "unplaced at the provider: copied one way"}},
				Record: &engine.Record{Folders: []string{c.UnplacedHome}, Flags: flags},
			}
			sorted = append(sorted, id)
		}
		byDate()
	}

	if m == Plan {
		for _, id := range sorted {
			for _, a := range decisions[id].Actions {
				res.Actions[a.Kind]++
				if printPlan {
					fmt.Println(describe(a))
				}
			}
		}
		if printPlan && len(unplaced) > 0 {
			if err := printUnplaced(c, prov, pAll, unplaced); err != nil {
				return res, err
			}
		}
		if printPlan && len(dups) > 0 {
			ids := slices.Sorted(maps.Keys(dups))
			fmt.Printf("-- %d IDs shared by different messages at the provider; left alone on both sides:\n", len(ids))
			for _, id := range ids {
				fmt.Printf("duplicate      %s  twice in %s\n", id, strings.Join(slices.Compact(slices.Sorted(slices.Values(dups[id]))), ", "))
			}
		}
		return res, nil
	}

	// May the provider be written to this pass?
	allowProvider := m == Full
	if allowProvider && res.ProviderPlanned > c.Breaker {
		if ok := store.Approved(c.DataDir); ok >= res.ProviderPlanned {
			log.Printf("breaker: %d provider changes, approved up to %d", res.ProviderPlanned, ok)
			defer store.UseApproval(c.DataDir)
		} else {
			allowProvider = false
			res.BreakerTripped = true
			msg := fmt.Sprintf("%d changes at the provider in one pass (more than %d): none made. See `mailsync plan`; to let them through: `mailsync approve %d`.", res.ProviderPlanned, c.Breaker, res.ProviderPlanned)
			log.Printf("breaker: %s", msg)
			notify(c, "mailsync: breaker tripped", msg)
		}
	}

	var journal *store.Journal
	if allowProvider && res.ProviderPlanned > 0 {
		if journal, err = store.OpenJournal(c.DataDir); err != nil {
			return res, err
		}
		defer journal.Close()
	}

	ap := applier{c: c, prov: prov, home: home, journal: journal}
	pr := newProgress(decisions, sorted)
	for n, id := range sorted {
		// Save now and then: a long first pass interrupted keeps what it did.
		if n > 0 && n%200 == 0 {
			if err := st.Save(c.DataDir); err != nil {
				return res, err
			}
		}
		d := decisions[id]
		ok, heldBack := true, false
		for _, a := range d.Actions {
			if a.Kind == engine.Note {
				res.Actions[a.Kind]++
				log.Printf("%s", describe(a))
				continue
			}
			if a.Provider() && !allowProvider {
				heldBack = true
				res.ProviderHeld++
				continue
			}
			if err := ap.apply(a); err != nil {
				log.Printf("FAILED %s: %v", describe(a), err)
				res.Failed++
				if imapx.ConnLost(err) {
					// Everything after this would fail too: stop, keep what's done; the next pass
					// carries on from here
					if serr := st.Save(c.DataDir); serr != nil {
						log.Printf("state: %v", serr)
					}
					return res, fmt.Errorf("pass stopped after %d of %d messages, the connection is lost (the next pass carries on): %w", n, len(sorted), err)
				}
				if ue := (*unencryptedError)(nil); errors.As(err, &ue) {
					// Stop everything: nothing more goes home until the key is fixed.
					notify(c, "mailsync stopped: mail stored unencrypted", ue.Error())
					if serr := st.Save(c.DataDir); serr != nil {
						log.Printf("state: %v", serr)
					}
					return res, notified{err}
				}
				ok = false
				break // the rest of this message waits for the next pass
			}
			res.Actions[a.Kind]++
			if a.Kind == engine.CopyHome {
				pr.copied(dated[id])
			}
		}
		switch {
		case !ok: // keep the old record: the next pass sees the same difference and tries again
		case heldBack:
			setRecord(st, id, d.Pending)
		default:
			setRecord(st, id, d.Record)
		}
	}
	if err := st.Save(c.DataDir); err != nil {
		return res, err
	}
	if res.Failed > 0 {
		return res, fmt.Errorf("%d action(s) failed", res.Failed)
	}
	return res, nil
}

func setRecord(st *store.State, id string, r *engine.Record) {
	if r == nil {
		delete(st.Records, id)
	} else {
		st.Records[id] = r
	}
}

type applier struct {
	c          *Config
	prov, home *imapx.Conn
	journal    *store.Journal
	created    map[string]bool
}

func (ap *applier) ensureHome(folder string) error {
	if ap.created == nil {
		ap.created = map[string]bool{}
	}
	if ap.created[folder] {
		return nil
	}
	if err := ap.home.Create(folder); err != nil {
		return err
	}
	ap.created[folder] = true
	return nil
}

func (ap *applier) apply(a engine.Action) error {
	at := func(provider string) string { return ap.c.HomePrefix + ap.c.homeName(provider) } // its home folder
	switch a.Kind {
	case engine.CopyHome:
		body, when, err := ap.prov.Fetch(a.From, a.UID)
		if err != nil {
			return err
		}
		if err := ap.ensureHome(at(a.To)); err != nil {
			return err
		}
		uid, err := ap.home.Append(at(a.To), body, a.Add, when)
		if err != nil || !ap.c.RequireEncrypted {
			return err
		}
		ct, err := ap.home.ContentType(at(a.To), uid)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(strings.ToLower(ct), "multipart/encrypted") {
			derr := ap.home.Destroy(at(a.To), uid)
			return &unencryptedError{folder: at(a.To), deleteErr: derr}
		}
		return nil
	case engine.MoveHome:
		if err := ap.ensureHome(at(a.To)); err != nil {
			return err
		}
		return ap.home.Move(at(a.From), a.UID, at(a.To))
	case engine.DupHome:
		if err := ap.ensureHome(at(a.To)); err != nil {
			return err
		}
		return ap.home.Copy(at(a.From), a.UID, at(a.To))
	case engine.TrashHome:
		if err := ap.ensureHome(ap.c.HomeTrash); err != nil {
			return err
		}
		return ap.home.Move(at(a.From), a.UID, ap.c.HomeTrash)
	case engine.FlagsHome:
		return ap.home.SetFlags(at(a.From), a.UID, a.Add, a.Del)
	case engine.MoveProvider, engine.FlagsProv, engine.PlaceProvider:
		var err error
		switch a.Kind {
		case engine.MoveProvider:
			err = ap.prov.Move(a.From, a.UID, a.To)
		case engine.PlaceProvider:
			err = ap.prov.Copy(a.From, a.UID, a.To)
		default:
			err = ap.prov.SetFlags(a.From, a.UID, a.Add, a.Del)
		}
		result := "ok"
		if err != nil {
			result = err.Error()
		}
		if jerr := ap.journal.Add(store.Entry{Time: time.Now().UTC(), Action: a, Result: result}); jerr != nil && err == nil {
			err = fmt.Errorf("journal: %w", jerr)
		}
		if err == nil {
			log.Printf("%s", describe(a))
		}
		return err
	}
	return fmt.Errorf("unknown action %q", a.Kind)
}

// unencryptedError: home stored a copy in plain text. The pass stops at once.
type unencryptedError struct {
	folder    string
	deleteErr error
}

func (e *unencryptedError) Error() string {
	s := fmt.Sprintf("home stored a copy in %q UNENCRYPTED (check the account's at-rest key: expired? replaced?)", e.folder)
	if e.deleteErr != nil {
		return s + "; deleting that copy FAILED: " + e.deleteErr.Error()
	}
	return s + "; that copy was deleted"
}

// describe: one line for an action, for people.
func describe(a engine.Action) string {
	s := fmt.Sprintf("%-14s %s", a.Kind, a.ID)
	switch {
	case a.From != "" && a.To != "":
		s += fmt.Sprintf("  %s -> %s", a.From, a.To)
	case a.From != "":
		s += "  " + a.From
	case a.To != "":
		s += "  -> " + a.To
	}
	if len(a.Add) > 0 {
		s += "  +" + strings.Join(a.Add, " +")
	}
	if len(a.Del) > 0 {
		s += "  -" + strings.Join(a.Del, " -")
	}
	if a.Reason != "" {
		s += "  (" + a.Reason + ")"
	}
	return s
}

// notify posts to the ntfy topic, if one is configured; failures are only logged.

// printUnplaced lists the unplaced messages (date, sender, subject) and which excluded views
// (labels, starred, ...) they're in, for the plan command: to see what they are.
func printUnplaced(c *Config, prov *imapx.Conn, pAll []string, unplaced map[string]engine.Loc) error {
	views := map[string][]string{}
	for _, f := range pAll {
		if f == c.AllFolder || !c.excluded(f) {
			continue
		}
		msgs, err := prov.Scan(f, c.IDHeader)
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if _, ok := unplaced[m.ID]; ok {
				views[m.ID] = append(views[m.ID], f)
			}
		}
	}
	uids := make([]uint32, 0, len(unplaced))
	for _, l := range unplaced {
		uids = append(uids, l.UID)
	}
	hs, err := prov.Headers(c.AllFolder, uids, "Date", "From", "Subject")
	if err != nil {
		return err
	}
	type row struct {
		when time.Time
		line string
	}
	rows := make([]row, 0, len(unplaced))
	for id, l := range unplaced {
		h := hs[l.UID]
		when, _ := mail.ParseDate(h.Get("Date"))
		in := "no other view"
		if v := views[id]; len(v) > 0 {
			in = strings.Join(v, ", ")
		}
		day := "?"
		if !when.IsZero() {
			day = when.Format("2006-01-02")
		}
		rows = append(rows, row{when, fmt.Sprintf("unplaced       %s  %-10s  %.40s  %.60s  [%s]", short(id), day, h.Get("From"), h.Get("Subject"), in)})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].when.Before(rows[j].when) })
	fmt.Printf("-- %d unplaced: in %q but in no synced folder; left alone:\n", len(rows), c.AllFolder)
	for _, r := range rows {
		fmt.Println(r.line)
	}
	return nil
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12] + "…"
	}
	return id
}
