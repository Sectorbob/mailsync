package pass

import (
	"log"
	"time"

	"github.com/Sectorbob/mailsync/internal/engine"
)

// progressEvery: a long first pass (thousands of copies, hours) says how far it is every this
// many copies home; a pass with fewer copies says nothing until its summary.
const progressEvery = 500

// progress counts a pass's copies home and logs how far it is, with the arrival date it has
// reached (copies go oldest first).
type progress struct {
	total, done int
	log         func(format string, v ...any)
}

func newProgress(decisions map[string]engine.Decision, ids []string) *progress {
	return newProgressWith(decisions, ids, log.Printf)
}

func newProgressWith(decisions map[string]engine.Decision, ids []string, logf func(string, ...any)) *progress {
	p := &progress{log: logf}
	for _, id := range ids {
		for _, a := range decisions[id].Actions {
			if a.Kind == engine.CopyHome {
				p.total++
			}
		}
	}
	if p.total >= progressEvery {
		p.log("copying %d home, oldest first: progress every %d", p.total, progressEvery)
	}
	return p
}

// copied counts one copy home of a message that arrived at the provider at when.
func (p *progress) copied(when time.Time) {
	p.done++
	if p.total < progressEvery || p.done%progressEvery != 0 {
		return
	}
	at := ""
	if !when.IsZero() {
		at = ", up to " + when.UTC().Format("2006-01-02")
	}
	p.log("progress: copy-home %d of %d (%d%%)%s", p.done, p.total, p.done*100/p.total, at)
}
