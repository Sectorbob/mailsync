package pass

import (
	"fmt"
	"testing"
	"time"

	"github.com/Sectorbob/mailsync/internal/engine"
)

func TestProgress(t *testing.T) {
	decisions := map[string]engine.Decision{}
	var ids []string
	for i := 0; i < 1000; i++ {
		id := fmt.Sprint(i)
		ids = append(ids, id)
		decisions[id] = engine.Decision{Actions: []engine.Action{{Kind: engine.CopyHome, ID: id}}}
	}
	decisions["x"] = engine.Decision{Actions: []engine.Action{{Kind: engine.CopyHome}}} // not in ids: not counted
	var lines []string
	capture := func(f string, v ...any) { lines = append(lines, fmt.Sprintf(f, v...)) }

	p := newProgressWith(decisions, ids, capture)
	day := time.Date(2014, 6, 2, 9, 0, 0, 0, time.UTC)
	for range 1000 {
		p.copied(day)
	}
	want := []string{
		"copying 1000 home, oldest first: progress every 500",
		"progress: copy-home 500 of 1000 (50%), up to 2014-06-02",
		"progress: copy-home 1000 of 1000 (100%), up to 2014-06-02",
	}
	if fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Fatalf("got %q", lines)
	}

	lines = nil
	small := newProgressWith(decisions, ids[:10], capture)
	for range 10 {
		small.copied(day)
	}
	if len(lines) != 0 {
		t.Fatalf("a small pass logged %q", lines)
	}
}
