package view

import "testing"

func TestExampleLoads(t *testing.T) {
	c, err := Load("../../mailsync.view.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if c.View != "All Inboxes" || len(c.Sources) != 3 {
		t.Fatalf("%+v", c)
	}
}
