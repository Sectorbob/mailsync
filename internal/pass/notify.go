package pass

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Repeat is how long an alert isn't sent again with the same title, while its cause lasts:
// the run loop retries every few minutes, and the same alert each time would be noise.
const Repeat = 6 * time.Hour

var (
	mu   sync.Mutex
	sent = map[string]time.Time{} // title -> when last sent, in this process
)

// notified marks an error that has been sent already, so the run loop doesn't send it again.
type notified struct{ error }

func (n notified) Unwrap() error { return n.error }

// Notified says whether err was sent as an alert already.
func Notified(err error) bool {
	var n notified
	return errors.As(err, &n)
}

// notify sends an alert (high priority) unless the same title was sent within Repeat.
// Failures to send are logged, never fatal: the alert is also in the log.
func notify(c *Config, title, msg string) {
	mu.Lock()
	last, ok := sent[title]
	if ok && time.Since(last) < Repeat {
		mu.Unlock()
		log.Printf("ntfy: %q sent %s ago: not again yet", title, time.Since(last).Round(time.Minute))
		return
	}
	sent[title] = time.Now()
	mu.Unlock()
	if err := Send(c, title, msg, "high"); err != nil {
		log.Printf("ntfy: %v", err)
	}
}

// Notify is notify for the run loop: failure streaks.
func Notify(c *Config, title, msg string) { notify(c, title, msg) }

// Alerted says whether any alert was sent since the last Clear: the run loop then says when
// things work again.
func Alerted() bool {
	mu.Lock()
	defer mu.Unlock()
	return len(sent) > 0
}

// Clear forgets the alerts sent (after a clean pass), so a new problem is sent at once.
func Clear() {
	mu.Lock()
	defer mu.Unlock()
	clear(sent)
}

// Send posts one message to the configured ntfy topic. Without a topic it does nothing.
func Send(c *Config, title, msg, priority string) error {
	if c.Ntfy == nil || c.Ntfy.URL == "" {
		return nil
	}
	req, err := http.NewRequest(http.MethodPost, c.Ntfy.URL, strings.NewReader(msg))
	if err != nil {
		return err
	}
	if c.Name != "" { // "mailsync failing" -> "mailsync (gmail) failing": which one, when several run
		title = strings.Replace(title, "mailsync", "mailsync ("+c.Name+")", 1)
	}
	req.Header.Set("Title", title)
	req.Header.Set("Priority", priority)
	req.Header.Set("Tags", "envelope")
	if c.Ntfy.TokenFile != "" {
		tok, err := password(c.Ntfy.TokenFile)
		if err != nil {
			return fmt.Errorf("ntfy token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	// The default transport: it honours HTTPS_PROXY (in the Pi's stack, Tailscale's
	// outbound proxy, to reach ntfy over the tailnet)
	cl := &http.Client{Timeout: 20 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("ntfy: %s", resp.Status)
	}
	return nil
}
