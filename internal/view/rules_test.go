package view

import (
	"fmt"
	"testing"
)

func set(mbs ...string) map[string]bool {
	m := map[string]bool{}
	for _, mb := range mbs {
		m[mb] = true
	}
	return m
}

func TestRules(t *testing.T) {
	b := Boxes{View: "V", Archive: "Arch", Sources: set("P", "G"), Archives: map[string]string{"P": "PArch", "G": ""}}
	cur := map[string]map[string]bool{
		"new":      set("P"),               // add
		"step":     set("P", "V"),          // in step
		"label":    set("G", "work"),       // new, with a label: add, noting work
		"left":     set("PArch", "V"),      // left its source: drop
		"deleted":  set("P", "Trash"),      // deleted from the view: move-out
		"archived": set("P", "Arch"),       // archived from the view: into PArch
		"garch":    set("G", "Arch"),       // archived, source without its own: stays in Arch
		"keeplbl":  set("G", "work"),       // taken out of the view, label known: dismiss
		"dismiss":  set("P"),               // already dismissed: stays out
		"back":     set("P", "V"),          // dismissed, put back: in step again
		"handput":  set("V"),               // in the view only, never known: alone
		"twosrc":   set("P", "G", "Trash"), // in two sources, deleted from the view
	}
	recs := map[string]Rec{
		"step": {}, "left": {}, "deleted": {}, "archived": {}, "garch": {},
		"keeplbl": {Others: []string{"work"}}, "dismiss": {Dismissed: true}, "back": {Dismissed: true}, "twosrc": {},
		"gone": {}, // no longer anywhere: forgotten
	}
	changes, keep, viewOnly := decide(b, cur, recs)
	got := map[string]string{}
	for _, c := range changes {
		got[c.Email] = fmt.Sprintf("%s %v %v", c.Kind, c.Patch, c.To)
	}
	want := map[string]string{
		"new":      "add map[V:true] []",
		"label":    "add map[V:true] []",
		"left":     "drop map[V:false] []",
		"deleted":  "move-out map[P:false] [Trash]",
		"archived": "move-out map[Arch:false P:false PArch:true] [PArch]",
		"garch":    "move-out map[G:false] [Arch]",
		"keeplbl":  "dismiss map[] []",
		"twosrc":   "move-out map[G:false P:false] [Trash]",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("changes\n got %v\nwant %v", got, want)
	}
	if fmt.Sprint(viewOnly) != "[handput]" {
		t.Errorf("view only %v", viewOnly)
	}
	for id, r := range map[string]Rec{"new": {}, "label": {Others: []string{"work"}}, "step": {}, "keeplbl": {Others: []string{"work"}, Dismissed: true}, "dismiss": {Dismissed: true}, "back": {}} {
		if fmt.Sprint(keep[id]) != fmt.Sprint(r) {
			t.Errorf("keep[%s] = %v, want %v", id, keep[id], r)
		}
	}
	for _, id := range []string{"gone", "left", "deleted", "archived", "handput"} {
		if _, ok := keep[id]; ok {
			t.Errorf("%s kept", id)
		}
	}
}
