package pass

import (
	"strings"
	"testing"
)

func base() *Config {
	return &Config{
		Provider: Server{Addr: "imap.example.org:993", TLS: true, UserFile: "/secrets/u", PasswordFile: "/secrets/p"},
		Home:     Server{Addr: "home:1143", User: "me@example.org", PasswordFile: "/secrets/h"},
		IDHeader: "Message-ID", HomePrefix: "Gmail/", HomeTrash: "Deleted Items", ProviderTrash: "[Gmail]/Trash",
		Exclude: []string{"[Gmail]/All Mail"}, AllFolder: "[Gmail]/All Mail", UnplacedHome: "Archive",
		WithoutID: "skip", FolderNames: map[string]string{"[Gmail]/Sent Mail": "Sent", "[Gmail]/Trash": "Trash"},
		Mode: Plan, Interval: "5m", Breaker: 25, DataDir: "/data",
	}
}

func TestConfigChecks(t *testing.T) {
	if err := base().check(); err != nil {
		t.Fatalf("a good config refused: %v", err)
	}
	bad := map[string]func(c *Config){
		"one of user and user_file":  func(c *Config) { c.Provider.User = "x@example.org" },
		"one of user and user_file:": func(c *Config) { c.Home.User = "" },
		"stop or skip":               func(c *Config) { c.WithoutID = "maybe" },
		"both named":                 func(c *Config) { c.FolderNames["[Gmail]/Drafts"] = "Sent" },
		"the name of unplaced_home":  func(c *Config) { c.FolderNames["[Gmail]/Drafts"] = "Archive" },
		"plain folder names":         func(c *Config) { c.FolderNames["x"] = "y/" },
	}
	for want, spoil := range bad {
		c := base()
		spoil(c)
		err := c.check()
		if err == nil || !strings.Contains(err.Error(), strings.TrimSuffix(want, ":")) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

func TestFolderNames(t *testing.T) {
	c := base()
	if got := c.homeName("[Gmail]/Sent Mail"); got != "Sent" {
		t.Errorf("homeName: %q", got)
	}
	if got := c.homeName("INBOX"); got != "INBOX" {
		t.Errorf("homeName unmapped: %q", got)
	}
	if got := c.providerName("Sent"); got != "[Gmail]/Sent Mail" {
		t.Errorf("providerName: %q", got)
	}
	if err := c.checkNames([]string{"INBOX", "[Gmail]/Sent Mail", "[Gmail]/Trash", "work"}); err != nil {
		t.Errorf("checkNames refused: %v", err)
	}
	// a label named "Sent" at the provider would share the home folder of [Gmail]/Sent Mail
	if err := c.checkNames([]string{"INBOX", "[Gmail]/Sent Mail", "Sent"}); err == nil {
		t.Error("checkNames: a clash not refused")
	}
}

func TestExcludedExactly(t *testing.T) {
	c := base()
	c.Exclude = []string{"[Gmail]/All Mail", "[Gmail]/Important", "Labels/*"}
	for f, want := range map[string]bool{"[Gmail]/All Mail": true, "[Gmail]/Important": true, "G/All Mail": true, "Labels/x": true, "INBOX": false, "[Gmail]/Sent Mail": false} {
		if got := c.excluded(f); got != want {
			t.Errorf("excluded(%q) = %v", f, got)
		}
	}
}

// The example configs load: they can't drift from what Load accepts.
func TestExamplesLoad(t *testing.T) {
	for _, f := range []string{"../../mailsync.example.json", "../../mailsync.gmail.example.json"} {
		if _, err := Load(f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}
