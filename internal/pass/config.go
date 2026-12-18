// Package pass runs mailsync's passes: scan both sides, decide, check, apply, record.
package pass

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"time"
)

// Mode says what a pass may write.
type Mode string

const (
	Plan Mode = "plan" // writes nothing anywhere: prints what it would do
	Pull Mode = "pull" // writes at home only: the provider is read-only
	Full Mode = "full" // both sides, provider changes through the breaker and the journal
)

// Server is one IMAP account.
type Server struct {
	Addr         string `json:"addr"`          // host:port, plain IMAP (inside the Pi)
	User         string `json:"user"`          // login
	PasswordFile string `json:"password_file"` // a file holding the password (first line)
	// RequestsPerMinute, optional, paces every command to at most this many a minute, under the
	// server's own limit (Stalwart: 2,000; past it, it refuses and drops the connection)
	RequestsPerMinute int `json:"requests_per_minute,omitempty"`
}

// Config is mailsync's configuration file (JSON).
type Config struct {
	Provider      Server   `json:"provider"`       // e.g. Proton Mail Bridge
	Home          Server   `json:"home"`           // e.g. Stalwart
	IDHeader      string   `json:"id_header"`      // the provider's message ID header: X-Pm-Internal-Id
	HomePrefix    string   `json:"home_prefix"`    // the provider's tree at home, e.g. "Proton/"
	HomeTrash     string   `json:"home_trash"`     // the home server's trash folder, e.g. "Deleted Items"
	ProviderTrash string   `json:"provider_trash"` // e.g. "Trash"
	Exclude       []string `json:"exclude"`        // provider folders not synced (path.Match patterns)
	// AllFolder, optional, is the provider's view holding every message (Proton: "All Mail").
	// It's scanned, never synced: a message in it but in no synced folder is "unplaced", still at
	// the provider somewhere mailsync can't see (snoozed, scheduled, ...): left alone, never taken
	// for deleted, listed by plan. It must be excluded too.
	AllFolder string `json:"all_folder,omitempty"`
	// UnplacedHome, optional (needs AllFolder), is a home folder, under HomePrefix, that unplaced
	// messages are copied into, one way: never changed at the provider; once copied, left alone
	// at home (moved, flagged, deleted there as you like) for as long as they stay unplaced. If one
	// gets a real folder at the provider, the home copy follows it there.
	UnplacedHome string `json:"unplaced_home,omitempty"`
	Mode         Mode   `json:"mode"`     // plan, pull or full
	Interval     string `json:"interval"` // between passes (run), e.g. "5m"
	Breaker      int    `json:"breaker"`  // most provider changes in one pass without approval
	DataDir      string `json:"data_dir"` // state, journal, approval
	// RequireEncrypted: every copy made at home must come back stored encrypted (Stalwart's PGP
	// at rest: Content-Type multipart/encrypted). If one doesn't (an expired or missing key makes
	// Stalwart store plain text, saying so only in its log), that copy is deleted, the pass stops
	// and ntfy says so. The original is still at the provider.
	RequireEncrypted bool  `json:"require_encrypted"`
	Ntfy             *Ntfy `json:"ntfy,omitempty"` // where to say the breaker tripped (optional)
}

// Ntfy is an ntfy topic to notify.
type Ntfy struct {
	URL       string `json:"url"`                  // the topic's URL
	TokenFile string `json:"token_file,omitempty"` // access token, if the topic needs one
}

// Load reads and checks a configuration file.
func Load(file string) (*Config, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return c, c.check()
}

func (c *Config) check() error {
	var missing []string
	for name, v := range map[string]string{
		"provider.addr": c.Provider.Addr, "provider.user": c.Provider.User, "provider.password_file": c.Provider.PasswordFile,
		"home.addr": c.Home.Addr, "home.user": c.Home.User, "home.password_file": c.Home.PasswordFile,
		"id_header": c.IDHeader, "home_prefix": c.HomePrefix, "home_trash": c.HomeTrash,
		"provider_trash": c.ProviderTrash, "data_dir": c.DataDir,
	} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("config: missing %s", strings.Join(missing, ", "))
	}
	if !strings.HasSuffix(c.HomePrefix, "/") {
		return fmt.Errorf("config: home_prefix %q must end in /", c.HomePrefix)
	}
	if strings.HasPrefix(c.HomeTrash, c.HomePrefix) {
		return fmt.Errorf("config: home_trash %q must be outside home_prefix", c.HomeTrash)
	}
	if c.Provider.RequestsPerMinute < 0 || c.Home.RequestsPerMinute < 0 {
		return fmt.Errorf("config: requests_per_minute can't be negative")
	}
	switch c.Mode {
	case Plan, Pull, Full:
	default:
		return fmt.Errorf("config: mode %q: plan, pull or full", c.Mode)
	}
	if c.Breaker < 1 {
		return fmt.Errorf("config: breaker must be at least 1")
	}
	if _, err := time.ParseDuration(c.Interval); err != nil {
		return fmt.Errorf("config: interval: %w", err)
	}
	for _, p := range c.Exclude {
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("config: exclude %q: %w", p, err)
		}
	}
	if c.UnplacedHome != "" && (c.AllFolder == "" || strings.HasPrefix(c.UnplacedHome, "/") || strings.HasSuffix(c.UnplacedHome, "/")) {
		return fmt.Errorf("config: unplaced_home %q needs all_folder, and a plain folder name", c.UnplacedHome)
	}
	if c.AllFolder != "" && !c.excluded(c.AllFolder) {
		return fmt.Errorf("config: all_folder %q must be excluded too (it's never synced)", c.AllFolder)
	}
	return nil
}

func (c *Config) excluded(folder string) bool {
	for _, p := range c.Exclude {
		if ok, _ := path.Match(p, folder); ok {
			return true
		}
	}
	return false
}

func password(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	pw, _, _ := strings.Cut(string(b), "\n")
	pw = strings.TrimSpace(pw)
	if pw == "" {
		return "", fmt.Errorf("%s: empty", file)
	}
	return pw, nil
}
