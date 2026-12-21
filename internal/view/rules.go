package view

import (
	"maps"
	"slices"
)

// The view's rules. A view (e.g. "All Inboxes") is a folder that also holds every message of
// its sources (INBOX, Proton/INBOX, Gmail/INBOX): the same message, in two folders (one copy;
// read, starred, answered are one). What you do to a message in the view is done to it in its
// source, so the syncs carry it on to the provider:
//
//   - In a source, not in the view, never seen: added to the view.
//   - In the view and its source: in step (the folders it's also in are noted).
//   - Gone from its source (moved there, by you or a sync), still in the view: taken out of the
//     view.
//   - Taken out of the view (archived, deleted, moved, in a mail app), still in its source, and
//     now also somewhere new: taken out of its source, so it's only where you put it. Archived
//     (into Config.Archive) a message goes to its source's own archive instead, if it has one.
//   - Taken out of the view with nowhere new (removed from the view only): left in its source,
//     kept out of the view, until it's put back.
//   - In the view only (put there by hand): left alone.
//
// IDs here are JMAP ids: mailboxes', emails'.

// Rec is what the view remembers of a message it holds.
type Rec struct {
	Others    []string `json:"others,omitempty"` // mailboxes it's also in, besides sources and the view
	Dismissed bool     `json:"dismissed,omitempty"`
}

// Change is one message's change, decided by the rules.
type Change struct {
	Email string
	Kind  string          // add, drop (left its source), move-out (done in the view), dismiss
	Patch map[string]bool // mailboxes: true add, false remove
	From  []string        // move-out: the sources it's taken out of
	To    []string        // move-out: where it was put (after archive mapping)
}

// Box ids the rules need.
type Boxes struct {
	View     string
	Archive  string            // where a mail app archives (Config.Archive), "" if none
	Sources  map[string]bool   // source mailbox ids
	Archives map[string]string // source id -> its archive's id ("" none)
}

// decide applies the rules to every message in the view or a source (cur: its mailboxes) given
// what the view remembers (recs); it returns the changes and the records to keep.
func decide(b Boxes, cur map[string]map[string]bool, recs map[string]Rec) ([]Change, map[string]Rec, []string) {
	var changes []Change
	var viewOnly []string
	keep := map[string]Rec{}
	for _, id := range slices.Sorted(maps.Keys(cur)) {
		mbs := cur[id]
		var srcs, others []string
		for _, mb := range slices.Sorted(maps.Keys(mbs)) {
			switch {
			case !mbs[mb]:
			case b.Sources[mb]:
				srcs = append(srcs, mb)
			case mb != b.View:
				others = append(others, mb)
			}
		}
		inView := mbs[b.View]
		rec, known := recs[id]
		switch {
		case len(srcs) > 0 && inView:
			keep[id] = Rec{Others: others}
		case len(srcs) > 0 && !known:
			changes = append(changes, Change{Email: id, Kind: "add", Patch: map[string]bool{b.View: true}})
			keep[id] = Rec{Others: others}
		case len(srcs) > 0 && rec.Dismissed:
			keep[id] = Rec{Others: others, Dismissed: true}
		case len(srcs) > 0: // known, not in the view any more
			var put []string
			for _, mb := range others {
				if !slices.Contains(rec.Others, mb) {
					put = append(put, mb)
				}
			}
			if len(put) == 0 {
				changes = append(changes, Change{Email: id, Kind: "dismiss"})
				keep[id] = Rec{Others: others, Dismissed: true}
				continue
			}
			p := map[string]bool{}
			for _, s := range srcs {
				p[s] = false
			}
			to := put
			if b.Archive != "" && len(put) == 1 && put[0] == b.Archive {
				// archived: into its source's own archive, if it has one (the first source's)
				if a := b.Archives[srcs[0]]; a != "" && a != b.Archive {
					p[b.Archive], p[a] = false, true
					to = []string{a}
				}
			}
			changes = append(changes, Change{Email: id, Kind: "move-out", Patch: p, From: srcs, To: to})
		case inView && known: // left its sources
			changes = append(changes, Change{Email: id, Kind: "drop", Patch: map[string]bool{b.View: false}})
		case inView:
			viewOnly = append(viewOnly, id)
		}
	}
	return changes, keep, viewOnly
}
