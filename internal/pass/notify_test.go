package pass

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestNotifyRepeatAndClear(t *testing.T) {
	var got atomic.Int32
	var auth, title string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Add(1)
		auth, title = r.Header.Get("Authorization"), r.Header.Get("Title")
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	os.WriteFile(tok, []byte("tk_test\n"), 0o600)
	c := &Config{Ntfy: &Ntfy{URL: srv.URL + "/mail", TokenFile: tok}}
	Clear()

	notify(c, "mailsync: breaker tripped", "30 changes")
	notify(c, "mailsync: breaker tripped", "31 changes") // same title, within Repeat: not sent
	if n := got.Load(); n != 1 {
		t.Fatalf("sent %d, want 1", n)
	}
	if auth != "Bearer tk_test" || title != "mailsync: breaker tripped" {
		t.Fatalf("auth %q title %q", auth, title)
	}
	notify(c, "mailsync stopped", "other") // another title: sent
	if !Alerted() || got.Load() != 2 {
		t.Fatalf("alerted %v, sent %d", Alerted(), got.Load())
	}
	Clear() // a clean pass: the next trip is sent at once
	notify(c, "mailsync: breaker tripped", "32 changes")
	if n := got.Load(); n != 3 {
		t.Fatalf("after Clear sent %d, want 3", n)
	}
	if Notified(notified{os.ErrClosed}) != true || Notified(os.ErrClosed) {
		t.Fatal("Notified")
	}
}

func TestNameInTitle(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("Title") }))
	defer srv.Close()
	c := &Config{Name: "gmail", Ntfy: &Ntfy{URL: srv.URL}}
	if err := Send(c, "mailsync failing", "x", "high"); err != nil {
		t.Fatal(err)
	}
	if got != "mailsync (gmail) failing" {
		t.Fatalf("title %q", got)
	}
}
