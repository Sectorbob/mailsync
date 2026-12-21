package home

import (
	"os"
	"path/filepath"
	"testing"
)

// The example config loads, with its scripts (paths relative to the config's folder).
func TestExampleLoads(t *testing.T) {
	c, err := Load("../../mailsync.home.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if c.View == nil || c.View.Folder != "All Inboxes" || len(c.Filters) != 2 || c.Filters[1].script == nil {
		t.Fatalf("%+v", c)
	}
}

func TestConfigRefuses(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "bad.sieve"), []byte(`fileinto "x";`), 0o600)
	os.WriteFile(filepath.Join(dir, "ok.sieve"), []byte(`keep;`), 0o600)
	base := `"jmap": "http://x", "user": "u", "password_file": "p", "data_dir": "d"`
	for name, body := range map[string]string{
		"bad script":  `"filters": [{"folder": "INBOX", "script": "bad.sieve"}]`,
		"no script":   `"filters": [{"folder": "INBOX", "script": "none.sieve"}]`,
		"root no /":   `"filters": [{"folder": "P/INBOX", "script": "ok.sieve", "root": "P"}]`,
		"twice":       `"filters": [{"folder": "INBOX", "script": "ok.sieve"}, {"folder": "INBOX", "script": "ok.sieve"}]`,
		"view INBOX":  `"view": {"folder": "Inbox", "sources": [{"folder": "INBOX"}]}`,
		"view nested": `"view": {"folder": "A/B", "sources": [{"folder": "INBOX"}]}`,
		"nothing":     `"interval": "1m"`,
		"unknown key": `"filter": []`,
	} {
		f := filepath.Join(dir, "c.json")
		os.WriteFile(f, []byte("{"+base+", "+body+"}"), 0o600)
		if _, err := Load(f); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}
