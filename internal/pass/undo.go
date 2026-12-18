package pass

import (
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/Sectorbob/mailsync/internal/engine"
	"github.com/Sectorbob/mailsync/internal/imapx"
	"github.com/Sectorbob/mailsync/internal/store"
)

// Undo reverses the provider changes journaled since a time, newest first: a move goes back
// (the message is found by its ID in the folder it was moved to), flags are set back. Undo
// steps are journaled too (marked undo), and aren't undone themselves. With dry, it only
// prints what it would do. The next pass then brings the home side along (the provider changed).
func Undo(c *Config, since time.Time, dry bool) error {
	entries, err := store.ReadJournal(c.DataDir, since)
	if err != nil {
		return err
	}
	var todo []engine.Action
	for _, e := range slices.Backward(entries) {
		if e.Result != "ok" || e.Undo {
			continue
		}
		a := e.Action
		switch a.Kind {
		case engine.MoveProvider:
			todo = append(todo, engine.Action{Kind: engine.MoveProvider, ID: a.ID, From: a.To, To: a.From, Reason: "undo of " + e.Time.Format(time.RFC3339)})
		case engine.FlagsProv:
			todo = append(todo, engine.Action{Kind: engine.FlagsProv, ID: a.ID, From: a.From, Add: a.Del, Del: a.Add, Reason: "undo of " + e.Time.Format(time.RFC3339)})
		case engine.PlaceProvider:
			// The provider can't take a message's folder away again (Bridge refuses moves to its
			// all-mail view): said, not done
			fmt.Printf("can't undo: %s was given the folder %q at the provider (%s): the provider can't make it unplaced again. To file it elsewhere, move it (in full mode, a move at home is a move at the provider)\n",
				a.ID, a.To, e.Time.Format(time.RFC3339))
		}
	}
	if len(todo) == 0 {
		fmt.Println("nothing to undo since", since.Format(time.RFC3339))
		return nil
	}
	if dry {
		for _, a := range todo {
			fmt.Println(describe(a))
		}
		return nil
	}

	ppw, err := password(c.Provider.PasswordFile)
	if err != nil {
		return err
	}
	user, err := c.Provider.login()
	if err != nil {
		return err
	}
	prov, err := imapx.Dial("provider", c.Provider.Addr, user, ppw, c.Provider.RequestsPerMinute, c.Provider.TLS)
	if err != nil {
		return err
	}
	defer prov.Close()
	j, err := store.OpenJournal(c.DataDir)
	if err != nil {
		return err
	}
	defer j.Close()

	failed := 0
	for _, a := range todo {
		// Where is it now? UIDs change on every move: find it by its ID.
		uid, err := find(prov, a.From, c.IDHeader, a.ID)
		if err == nil {
			a.UID = uid
			if a.Kind == engine.MoveProvider {
				err = prov.Move(a.From, uid, a.To)
			} else {
				err = prov.SetFlags(a.From, uid, a.Add, a.Del)
			}
		}
		result := "ok"
		if err != nil {
			result = err.Error()
			failed++
			log.Printf("undo FAILED %s: %v", describe(a), err)
		} else {
			log.Printf("undone: %s", describe(a))
		}
		if jerr := j.Add(store.Entry{Time: time.Now().UTC(), Action: a, Result: result, Undo: true}); jerr != nil {
			return jerr
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d undo step(s) failed", failed)
	}
	return nil
}

func find(c *imapx.Conn, folder, header, id string) (uint32, error) {
	msgs, err := c.Scan(folder, header)
	if err != nil {
		return 0, err
	}
	for _, m := range msgs {
		if m.ID == id {
			return m.UID, nil
		}
	}
	return 0, fmt.Errorf("%s not in %q any more", id, folder)
}
