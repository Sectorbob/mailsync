package engine

import "testing"

// A message copied home as unplaced has the record {Folders: [Unplaced]}: the provider never has
// that folder. When it gets a real folder at the provider, the home copy follows it.
func TestUnplacedGetsAFolder(t *testing.T) {
	rec := &Record{Folders: []string{"Unplaced"}}
	o := Options{ProviderTrash: "Trash", ProviderHas: func(f string) bool { return f != "Unplaced" }}
	p := []Loc{{Folder: "Archive", UID: 7}}

	// Still in Unplaced at home: moved home to Archive
	d := Decide("u1", rec, p, []Loc{{Folder: "Unplaced", UID: 3}}, o)
	if len(d.Actions) != 1 || d.Actions[0].Kind != MoveHome || d.Actions[0].To != "Archive" || d.Actions[0].From != "Unplaced" {
		t.Fatalf("in Unplaced at home: %+v", d.Actions)
	}
	// Moved at home meanwhile (to Folders/x): the provider wins, as for any message
	d = Decide("u1", rec, p, []Loc{{Folder: "Folders/x", UID: 3}}, o)
	if len(d.Actions) != 1 || d.Actions[0].Kind != MoveHome || d.Actions[0].To != "Archive" {
		t.Fatalf("moved at home: %+v", d.Actions)
	}
	for _, a := range d.Actions {
		if a.Provider() {
			t.Fatalf("a provider action for an unplaced message: %+v", a)
		}
	}
	// Deleted at home meanwhile: whatever the rules say, never a provider action out of Unplaced
	d = Decide("u1", rec, p, nil, o)
	for _, a := range d.Actions {
		if a.Provider() && a.From == "Unplaced" {
			t.Fatalf("provider action from Unplaced: %+v", a)
		}
	}
	t.Logf("deleted at home, then placed at the provider: %+v", d.Actions)
}
