// Package engine decides how to bring a provider's mailbox (Proton, through Bridge) and its copy
// on the home server (Stalwart, under a prefix such as "Proton/") back in step, message by
// message. It does no I/O: it takes what each side holds now and what both last agreed on (the
// state), and returns actions. The caller applies them and records the new state.
//
// A message is identified by the provider's own stable ID (Proton: the X-Pm-Internal-Id header,
// which Bridge adds to every message and which the home copy keeps), never by IMAP UIDs, so a
// message moved between folders on either side is still the same message.
package engine

import (
	"slices"
	"sort"
)

// SyncedFlags are the IMAP flags kept in step. Others (\Recent, keywords) stay where they are.
var SyncedFlags = []string{`\Seen`, `\Flagged`, `\Answered`}

// Loc is one copy of a message: its folder (in the provider's naming, on both sides), its UID
// there and its flags.
type Loc struct {
	Folder string
	UID    uint32
	Flags  []string
}

// Record is what both sides last agreed on for a message.
type Record struct {
	Folders []string `json:"folders"`         // provider folders, sorted
	Flags   []string `json:"flags,omitempty"` // synced flags, sorted
	// HomeGone: deleted at home; the provider's copy was sent to its Trash and stays there
	// until the provider empties it. While it's in the provider's Trash it isn't copied home again.
	HomeGone bool `json:"home_gone,omitempty"`
}

// Kind of action.
type Kind string

const (
	CopyHome     Kind = "copy-home"     // fetch from the provider, append at home (new mail)
	MoveHome     Kind = "move-home"     // server-side move at home (the copy stays as stored)
	DupHome      Kind = "dup-home"      // server-side copy at home, for a second folder
	TrashHome    Kind = "trash-home"    // move the home copy to the home server's trash folder
	FlagsHome    Kind = "flags-home"    // set flags on a home copy
	MoveProvider Kind = "move-provider" // server-side move at the provider
	FlagsProv    Kind = "flags-provider"
	// PlaceProvider gives a message the provider holds in no folder (unplaced) a folder: a copy
	// from its all-mail view into the folder (Bridge: the folder's label is applied)
	PlaceProvider Kind = "place-provider"
	Note          Kind = "note" // nothing done; said in the log
)

// Action is one thing to do. Provider actions (MoveProvider, FlagsProv) write to the provider:
// they're the ones the modes, the breaker and the journal are about.
type Action struct {
	Kind   Kind     `json:"kind"`
	ID     string   `json:"id"`
	From   string   `json:"from,omitempty"` // folder
	UID    uint32   `json:"uid,omitempty"`  // in From
	To     string   `json:"to,omitempty"`   // folder
	Add    []string `json:"add,omitempty"`  // flags
	Del    []string `json:"del,omitempty"`  // flags
	Reason string   `json:"reason,omitempty"`
}

// Provider reports whether the action writes to the provider.
func (a Action) Provider() bool {
	return a.Kind == MoveProvider || a.Kind == FlagsProv || a.Kind == PlaceProvider
}

// Decision for one message: its actions, and the record to keep if they all succeed. Pending is
// the record to keep instead if the provider actions are held back (pull mode, the breaker), so
// the home side's change is still seen as a change next time. A nil record means forget it.
type Decision struct {
	Actions []Action
	Record  *Record
	Pending *Record
}

// Options that shape decisions.
type Options struct {
	ProviderTrash string                   // the provider's trash folder, e.g. "Trash"
	ProviderHas   func(folder string) bool // whether a folder exists at the provider
}

// Decide what to do for message id, given its record (nil if unknown) and its copies at the
// provider (p) and at home (h).
func Decide(id string, rec *Record, p, h []Loc, o Options) Decision {
	pSet, hSet := folders(p), folders(h)
	pFlags, hFlags := flagsOf(p), flagsOf(h)

	if rec == nil {
		switch {
		case len(p) > 0 && len(h) == 0: // new mail: copy it home
			return Decision{Actions: copyHome(id, p), Record: &Record{Folders: pSet, Flags: pFlags}}
		case len(p) > 0: // known to both but not to us (state lost): the provider is right
			acts := placeHome(id, pSet, h, p)
			acts = append(acts, flagsHome(id, h, pFlags)...)
			return Decision{Actions: acts, Record: &Record{Folders: pSet, Flags: pFlags}}
		default: // only at home: never uploaded (it would go up as the encrypted copy)
			return Decision{Actions: []Action{{Kind: Note, ID: id, Reason: "only at home: not uploaded"}}}
		}
	}

	if rec.HomeGone {
		switch {
		case len(p) == 0: // the provider emptied its trash: gone everywhere
			return Decision{Record: nil}
		case slices.Equal(pSet, []string{o.ProviderTrash}): // still in the provider's trash
			return Decision{Record: rec}
		default: // taken out of the trash at the provider: it's wanted again
			return Decision{Actions: copyHome(id, p), Record: &Record{Folders: pSet, Flags: pFlags}}
		}
	}

	pChanged, hChanged := !slices.Equal(pSet, rec.Folders), !slices.Equal(hSet, rec.Folders)

	if len(p) == 0 { // deleted for good at the provider: the home copy goes to the home trash
		var acts []Action
		for _, l := range h {
			acts = append(acts, Action{Kind: TrashHome, ID: id, From: l.Folder, UID: l.UID, Reason: "deleted at the provider"})
		}
		return Decision{Actions: acts, Record: nil}
	}

	if len(h) == 0 && !pChanged { // deleted at home: to the provider's trash, never further
		if slices.Equal(pSet, []string{o.ProviderTrash}) {
			return Decision{Record: &Record{Folders: pSet, Flags: pFlags, HomeGone: true}}
		}
		if len(p) != 1 {
			return Decision{Actions: []Action{{Kind: Note, ID: id, Reason: "deleted at home, but in several provider folders: left alone"}}, Record: rec}
		}
		return Decision{
			Actions: []Action{{Kind: MoveProvider, ID: id, From: p[0].Folder, UID: p[0].UID, To: o.ProviderTrash, Reason: "deleted at home"}},
			Record:  &Record{Folders: []string{o.ProviderTrash}, Flags: pFlags, HomeGone: true},
			Pending: rec,
		}
	}

	// Where it should be: the side that changed wins; both changed, the provider wins.
	target := rec.Folders
	switch {
	case pChanged:
		target = pSet
	case hChanged:
		target = hSet
	}

	// Flags first, flag by flag (the side that changed wins; both changed, the provider wins):
	// before any move, as a move gives the copy a new UID.
	want := mergeFlags(rec.Flags, pFlags, hFlags)
	acts := flagsHome(id, h, want)
	pFlagActs := flagsProvider(id, p, want)
	acts = append(acts, pFlagActs...)

	held := false // a provider move is wanted but can't be made
	moving := false
	if len(h) == 0 {
		acts = append(acts, copyHome(id, p)...) // deleted at home but moved at the provider: the provider wins
	} else {
		acts = append(acts, placeHome(id, target, h, p)...)
	}
	if !slices.Equal(pSet, target) {
		switch {
		case len(p) != 1 || len(target) != 1:
			acts = append(acts, Action{Kind: Note, ID: id, Reason: "in several folders on one side: not moved at the provider"})
			held = true
		case o.ProviderHas != nil && !o.ProviderHas(target[0]):
			acts = append(acts, Action{Kind: Note, ID: id, To: target[0], Reason: "folder only at home: not moved at the provider"})
			held = true
		default:
			acts = append(acts, Action{Kind: MoveProvider, ID: id, From: p[0].Folder, UID: p[0].UID, To: target[0], Reason: "moved at home"})
			moving = true
		}
	}

	if held {
		// Keep the old folders, so the home change is noticed again next time (and nothing loops).
		return Decision{Actions: acts, Record: &Record{Folders: rec.Folders, Flags: want},
			Pending: &Record{Folders: rec.Folders, Flags: pendingFlags(rec.Flags, want, pFlagActs)}}
	}
	// If provider actions are held back: a provider move not made leaves the old folders; a
	// change already true at the provider stays.
	pending := &Record{Folders: target, Flags: pendingFlags(rec.Flags, want, pFlagActs)}
	if moving {
		pending.Folders = rec.Folders
	}
	return Decision{Actions: acts, Record: &Record{Folders: target, Flags: want}, Pending: pending}
}

// copyHome: one copy from the provider into each of its folders at home.
func copyHome(id string, p []Loc) []Action {
	var acts []Action
	for _, l := range p {
		acts = append(acts, Action{Kind: CopyHome, ID: id, From: l.Folder, UID: l.UID, To: l.Folder, Add: syncedOnly(l.Flags)})
	}
	return acts
}

// placeHome makes the home copies sit in exactly the target folders: copies in other folders
// are moved into missing ones; missing ones left over get a server-side copy, or one from the
// provider if there's no home copy; copies still left over go to the home trash.
func placeHome(id string, target []string, h, p []Loc) []Action {
	var acts []Action
	var spare []Loc
	have := map[string]bool{}
	for _, l := range h {
		if slices.Contains(target, l.Folder) && !have[l.Folder] {
			have[l.Folder] = true
		} else {
			spare = append(spare, l)
		}
	}
	for _, f := range target {
		if have[f] {
			continue
		}
		switch {
		case len(spare) > 0:
			acts = append(acts, Action{Kind: MoveHome, ID: id, From: spare[0].Folder, UID: spare[0].UID, To: f})
			spare = spare[1:]
		case len(h) > 0:
			acts = append(acts, Action{Kind: DupHome, ID: id, From: h[0].Folder, UID: h[0].UID, To: f})
		default:
			src := p[0]
			for _, l := range p {
				if l.Folder == f {
					src = l
				}
			}
			acts = append(acts, Action{Kind: CopyHome, ID: id, From: src.Folder, UID: src.UID, To: f, Add: syncedOnly(src.Flags)})
		}
	}
	for _, l := range spare {
		acts = append(acts, Action{Kind: TrashHome, ID: id, From: l.Folder, UID: l.UID, Reason: "extra copy at home"})
	}
	return acts
}

func flagsHome(id string, h []Loc, want []string) []Action {
	var acts []Action
	for _, l := range h {
		if add, del := diff(syncedOnly(l.Flags), want); len(add)+len(del) > 0 {
			acts = append(acts, Action{Kind: FlagsHome, ID: id, From: l.Folder, UID: l.UID, Add: add, Del: del})
		}
	}
	return acts
}

func flagsProvider(id string, p []Loc, want []string) []Action {
	var acts []Action
	for _, l := range p {
		if add, del := diff(syncedOnly(l.Flags), want); len(add)+len(del) > 0 {
			acts = append(acts, Action{Kind: FlagsProv, ID: id, From: l.Folder, UID: l.UID, Add: add, Del: del})
		}
	}
	return acts
}

// mergeFlags: for each synced flag, the provider's value if it changed since last, else home's.
func mergeFlags(last, p, h []string) []string {
	var out []string
	for _, f := range SyncedFlags {
		l, pv, hv := slices.Contains(last, f), slices.Contains(p, f), slices.Contains(h, f)
		v := l
		switch {
		case pv != l:
			v = pv
		case hv != l:
			v = hv
		}
		if v {
			out = append(out, f)
		}
	}
	return out
}

// pendingFlags: the flags to remember if provider flag changes are held back: the old value for
// each flag a provider action would change, so the home change is still seen next time.
func pendingFlags(last, want []string, provActs []Action) []string {
	changing := map[string]bool{}
	for _, a := range provActs {
		for _, f := range append(slices.Clone(a.Add), a.Del...) {
			changing[f] = true
		}
	}
	var out []string
	for _, f := range SyncedFlags {
		v := slices.Contains(want, f)
		if changing[f] {
			v = slices.Contains(last, f)
		}
		if v {
			out = append(out, f)
		}
	}
	return out
}

func folders(ls []Loc) []string {
	var out []string
	for _, l := range ls {
		if !slices.Contains(out, l.Folder) {
			out = append(out, l.Folder)
		}
	}
	sort.Strings(out)
	return out
}

// flagsOf: a synced flag counts as set if any copy has it.
func flagsOf(ls []Loc) []string {
	var out []string
	for _, f := range SyncedFlags {
		for _, l := range ls {
			if slices.Contains(l.Flags, f) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

func syncedOnly(flags []string) []string {
	var out []string
	for _, f := range SyncedFlags {
		if slices.Contains(flags, f) {
			out = append(out, f)
		}
	}
	return out
}

func diff(have, want []string) (add, del []string) {
	for _, f := range want {
		if !slices.Contains(have, f) {
			add = append(add, f)
		}
	}
	for _, f := range have {
		if !slices.Contains(want, f) {
			del = append(del, f)
		}
	}
	return add, del
}
