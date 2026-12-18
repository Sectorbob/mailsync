package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

var opts = Options{ProviderTrash: "Trash", ProviderHas: func(f string) bool { return f != "HomeOnly" }}

func loc(folder string, uid uint32, flags ...string) Loc {
	return Loc{Folder: folder, UID: uid, Flags: flags}
}

func rec(folders []string, flags ...string) *Record { return &Record{Folders: folders, Flags: flags} }

// summary: the actions as short strings, in order.
func summary(acts []Action) []string {
	var out []string
	for _, a := range acts {
		s := string(a.Kind)
		if a.From != "" {
			s += " " + a.From
		}
		if a.To != "" {
			s += ">" + a.To
		}
		if len(a.Add) > 0 {
			s += " +" + strings.Join(a.Add, "+")
		}
		if len(a.Del) > 0 {
			s += " -" + strings.Join(a.Del, "-")
		}
		out = append(out, s)
	}
	return out
}

func recStr(r *Record) string {
	if r == nil {
		return "nil"
	}
	s := fmt.Sprintf("%v %v", r.Folders, r.Flags)
	if r.HomeGone {
		s += " gone"
	}
	return s
}

func TestDecide(t *testing.T) {
	in, ar := []string{"INBOX"}, []string{"Archive"}
	cases := []struct {
		name         string
		rec          *Record
		p, h         []Loc
		acts         []string
		record, pend string
	}{
		{"new mail is copied home", nil,
			[]Loc{loc("INBOX", 5, `\Seen`)}, nil,
			[]string{`copy-home INBOX>INBOX +\Seen`}, `[INBOX] [\Seen]`, "nil"},
		{"in step: nothing", rec(in),
			[]Loc{loc("INBOX", 5)}, []Loc{loc("INBOX", 9)},
			nil, "[INBOX] []", "[INBOX] []"},
		{"moved at the provider: moved at home, server-side", rec(in),
			[]Loc{loc("Archive", 6)}, []Loc{loc("INBOX", 9)},
			[]string{"move-home INBOX>Archive"}, "[Archive] []", "[Archive] []"},
		{"moved at home: moved at the provider", rec(in),
			[]Loc{loc("INBOX", 5)}, []Loc{loc("Archive", 9)},
			[]string{"move-provider INBOX>Archive"}, "[Archive] []", "[INBOX] []"},
		{"moved on both sides: the provider wins", rec(in),
			[]Loc{loc("Archive", 6)}, []Loc{loc("Folders/Work", 9)},
			[]string{"move-home Folders/Work>Archive"}, "[Archive] []", "[Archive] []"},
		{"moved at home into a folder the provider lacks: noted, not moved", rec(in),
			[]Loc{loc("INBOX", 5)}, []Loc{loc("HomeOnly", 9)},
			[]string{"note>HomeOnly"}, "[INBOX] []", "[INBOX] []"},
		{"deleted at home: to the provider's trash", rec(in),
			[]Loc{loc("INBOX", 5)}, nil,
			[]string{"move-provider INBOX>Trash"}, "[Trash] [] gone", "[INBOX] []"},
		{"deleted at home, already in the provider's trash: just remembered", rec([]string{"Trash"}),
			[]Loc{loc("Trash", 5)}, nil,
			nil, "[Trash] [] gone", "nil"},
		{"home-deleted, still in the provider's trash: not copied back", &Record{Folders: []string{"Trash"}, HomeGone: true},
			[]Loc{loc("Trash", 5)}, nil,
			nil, "[Trash] [] gone", "nil"},
		{"home-deleted, taken out of the trash at the provider: copied home again", &Record{Folders: []string{"Trash"}, HomeGone: true},
			[]Loc{loc("INBOX", 7)}, nil,
			[]string{"copy-home INBOX>INBOX"}, "[INBOX] []", "nil"},
		{"home-deleted, emptied from the provider's trash: forgotten", &Record{Folders: []string{"Trash"}, HomeGone: true},
			nil, nil, nil, "nil", "nil"},
		{"deleted for good at the provider: home copy to the home trash", rec(ar),
			nil, []Loc{loc("Archive", 9)},
			[]string{"trash-home Archive"}, "nil", "nil"},
		{"deleted at home, moved at the provider: the provider wins, copied home again", rec(in),
			[]Loc{loc("Archive", 6)}, nil,
			[]string{"copy-home Archive>Archive"}, "[Archive] []", "[Archive] []"},
		{"only at home, no record: never uploaded", nil,
			nil, []Loc{loc("INBOX", 9)},
			[]string{"note"}, "nil", "nil"},
		{"known to both, state lost: the provider's folders and flags", nil,
			[]Loc{loc("Archive", 6, `\Seen`)}, []Loc{loc("INBOX", 9)},
			[]string{"move-home INBOX>Archive", `flags-home INBOX +\Seen`}, `[Archive] [\Seen]`, "nil"},
		{"read at home: read at the provider", rec(in),
			[]Loc{loc("INBOX", 5)}, []Loc{loc("INBOX", 9, `\Seen`)},
			[]string{`flags-provider INBOX +\Seen`}, `[INBOX] [\Seen]`, "[INBOX] []"},
		{"starred at the provider: starred at home", rec(in, `\Seen`),
			[]Loc{loc("INBOX", 5, `\Seen`, `\Flagged`)}, []Loc{loc("INBOX", 9, `\Seen`)},
			[]string{`flags-home INBOX +\Flagged`}, `[INBOX] [\Seen \Flagged]`, `[INBOX] [\Seen \Flagged]`},
		{"flag changed on both sides: the provider wins", rec(in, `\Seen`),
			[]Loc{loc("INBOX", 5)}, []Loc{loc("INBOX", 9, `\Seen`, `\Flagged`)},
			[]string{`flags-home INBOX -\Seen`, `flags-provider INBOX +\Flagged`}, `[INBOX] [\Flagged]`, "[INBOX] []"},
		{"flags change before the move (the move changes the UID)", rec(in),
			[]Loc{loc("Archive", 6, `\Seen`)}, []Loc{loc("INBOX", 9)},
			[]string{`flags-home INBOX +\Seen`, "move-home INBOX>Archive"}, `[Archive] [\Seen]`, `[Archive] [\Seen]`},
		{"in two provider folders, deleted at home: left alone", rec([]string{"INBOX", "Sent"}),
			[]Loc{loc("INBOX", 5), loc("Sent", 3)}, nil,
			[]string{"note"}, "[INBOX Sent] []", "nil"},
		{"two provider folders: both copied home", nil,
			[]Loc{loc("INBOX", 5), loc("Sent", 3)}, nil,
			[]string{"copy-home INBOX>INBOX", "copy-home Sent>Sent"}, "[INBOX Sent] []", "nil"},
		{"extra home copy: to the home trash", rec(in),
			[]Loc{loc("INBOX", 5)}, []Loc{loc("INBOX", 9), loc("INBOX", 10)},
			[]string{"trash-home INBOX"}, "[INBOX] []", "[INBOX] []"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Decide("id", c.rec, c.p, c.h, opts)
			if got := summary(d.Actions); !slices.Equal(got, c.acts) {
				t.Errorf("actions\n got %q\nwant %q", got, c.acts)
			}
			if got := recStr(d.Record); got != c.record {
				t.Errorf("record: got %s, want %s", got, c.record)
			}
			if got := recStr(d.Pending); got != c.pend {
				t.Errorf("pending: got %s, want %s", got, c.pend)
			}
		})
	}
}

// Held back, then let through: a home move held back by pull mode is still seen next time and
// made once provider writes are allowed; nothing changes on its own in between.
func TestHeldBackHomeMoveIsKept(t *testing.T) {
	r := rec([]string{"INBOX"})
	p := []Loc{loc("INBOX", 5)}
	h := []Loc{loc("Archive", 9)}
	for range 3 { // pull mode: provider actions dropped, the pending record kept
		d := Decide("id", r, p, h, opts)
		if got := summary(d.Actions); !slices.Equal(got, []string{"move-provider INBOX>Archive"}) {
			t.Fatalf("pull pass: got %q", got)
		}
		r = d.Pending
	}
	d := Decide("id", r, p, h, opts) // full mode: done, and agreed
	if recStr(d.Record) != "[Archive] []" {
		t.Fatalf("record after the move: %s", recStr(d.Record))
	}
	d = Decide("id", d.Record, []Loc{loc("Archive", 8)}, h, opts)
	if len(d.Actions) != 0 {
		t.Fatalf("after the move: still %q", summary(d.Actions))
	}
}
