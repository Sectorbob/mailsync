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
	Addr string `json:"addr"` // host:port
	// TLS: implicit TLS (port 993), checked against the system's CAs, for a server on the
	// internet (Gmail). Without it, plain IMAP: for a server inside the Pi only.
	TLS          bool   `json:"tls,omitempty"`
	User         string `json:"user,omitempty"`      // login; or:
	UserFile     string `json:"user_file,omitempty"` // a file holding the login (first line), to keep it out of a repo
	PasswordFile string `json:"password_file"`       // a file holding the password (first line)
	// RequestsPerMinute, optional, paces every command to at most this many a minute, under the
	// server's own limit (Stalwart: 2,000; past it, it refuses and drops the connection)
	RequestsPerMinute int `json:"requests_per_minute,omitempty"`
}

// Config is mailsync's configuration file (JSON).
type Config struct {
	// Name, optional: which mailsync this is, in its alerts' titles ("mailsync (gmail) failing"),
	// for when more than one runs (one per provider account).
	Name          string   `json:"name,omitempty"`
	Provider      Server   `json:"provider"`       // e.g. Proton Mail Bridge
	Home          Server   `json:"home"`           // e.g. Stalwart
	IDHeader      string   `json:"id_header"`      // the provider's message ID header: X-Pm-Internal-Id
	HomePrefix    string   `json:"home_prefix"`    // the provider's tree at home, e.g. "Proton/"
	HomeTrash     string   `json:"home_trash"`     // the home server's trash folder, e.g. "Deleted Items"
	ProviderTrash string   `json:"provider_trash"` // e.g. "Trash"
	Exclude       []string `json:"exclude"`        // provider folders not synced: exact names, or path.Match patterns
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
	// WithoutID: what a provider message without the ID header does. "stop" (the default): the
	// pass stops, nothing done (Proton: every message has one, so its lack means Bridge is
	// broken, and taking those messages for deleted would be wrong). "skip": it's left alone at
	// the provider, not copied, counted (Gmail: Message-ID is usual, not certain).
	WithoutID string `json:"without_id,omitempty"`
	// FolderNames, optional, renames provider folders at home (under HomePrefix): provider name
	// -> home name, e.g. "[Gmail]/Sent Mail" -> "Sent". Folders not named keep their name.
	FolderNames map[string]string `json:"folder_names,omitempty"`
	Mode        Mode              `json:"mode"`     // plan, pull or full
	Interval    string            `json:"interval"` // between passes (run), e.g. "5m"
	Breaker     int               `json:"breaker"`  // most provider changes in one pass without approval
	DataDir     string            `json:"data_dir"` // state, journal, approval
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
		"provider.addr": c.Provider.Addr, "provider.password_file": c.Provider.PasswordFile,
		"home.addr": c.Home.Addr, "home.password_file": c.Home.PasswordFile,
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
	for _, s := range []struct {
		name string
		srv  Server
	}{{"provider", c.Provider}, {"home", c.Home}} {
		if (s.srv.User == "") == (s.srv.UserFile == "") {
			return fmt.Errorf("config: %s: one of user and user_file", s.name)
		}
	}
	switch c.WithoutID {
	case "", "stop", "skip":
	default:
		return fmt.Errorf("config: without_id %q: stop or skip", c.WithoutID)
	}
	homeNames := map[string]string{} // home name -> the provider folder it's for
	for p, h := range c.FolderNames {
		if p == "" || h == "" || strings.HasPrefix(h, "/") || strings.HasSuffix(h, "/") {
			return fmt.Errorf("config: folder_names %q -> %q: plain folder names", p, h)
		}
		if other, dup := homeNames[h]; dup {
			return fmt.Errorf("config: folder_names: %q and %q both named %q", other, p, h)
		}
		homeNames[h] = p
	}
	if p, ok := homeNames[c.UnplacedHome]; ok && c.UnplacedHome != "" {
		return fmt.Errorf("config: folder_names: %q named %q, the name of unplaced_home", p, c.UnplacedHome)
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

// excluded: a folder named exactly as an entry, or matching it as a pattern. Exactly first:
// Gmail's "[Gmail]/All Mail" as a pattern means one of G, m, a, i, l, then "/All Mail".
func (c *Config) excluded(folder string) bool {
	for _, p := range c.Exclude {
		if p == folder {
			return true
		}
		if ok, _ := path.Match(p, folder); ok {
			return true
		}
	}
	return false
}

// homeName is a provider folder's name at home, under HomePrefix (FolderNames, else its own).
func (c *Config) homeName(provider string) string {
	if h, ok := c.FolderNames[provider]; ok {
		return h
	}
	return provider
}

// providerName is the provider folder a home folder (under HomePrefix, prefix removed) is for.
func (c *Config) providerName(home string) string {
	for p, h := range c.FolderNames {
		if h == home {
			return p
		}
	}
	return home
}

// checkNames refuses, given the provider's synced folders, a home name that two would
// share: one renamed to the name another has (FolderNames "[Gmail]/Sent Mail" -> "Sent", and a
// label "Sent" too).
func (c *Config) checkNames(provider []string) error {
	for _, f := range provider {
		if _, renamed := c.FolderNames[f]; renamed {
			continue
		}
		if p := c.providerName(f); p != f {
			return fmt.Errorf("provider: has a folder %q, the name folder_names gives %q: rename it there or choose another", f, p)
		}
	}
	return nil
}

// login is a server's login: user, or user_file's first line.
func (s Server) login() (string, error) {
	if s.User != "" {
		return s.User, nil
	}
	return password(s.UserFile)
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

// Secret reads a password-like file's first line (for the view, which shares the format).
func Secret(file string) (string, error) { return password(file) }
