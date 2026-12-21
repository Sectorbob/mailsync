package home

import (
	"strings"
	"testing"

	"github.com/foxcpp/go-sieve"
)

func script(t *testing.T, src string) *sieve.Script {
	t.Helper()
	s, err := sieve.Load(strings.NewReader(src), sieve.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const rules = `require ["fileinto", "imap4flags", "copy"];
if header :contains "list-id" "rust-lang" { fileinto "Folders/rust"; stop; }
if address :domain :is "from" "github.com" { addflag "\\Seen"; fileinto :copy "Labels/github"; }
if header :contains "subject" "invoice" { addflag "\\Flagged"; }
if header :contains "subject" "café" { fileinto "/Archive"; }
if header :contains "subject" "bounce" { redirect "x@example.org"; }
if header :contains "subject" "here" { fileinto "INBOX"; }
`

func TestFilter(t *testing.T) {
	f := &Filter{Folder: "Proton/INBOX", Root: "Proton/", script: script(t, rules)}
	for _, c := range []struct {
		fields [][2]string
		want   string
		keep   bool
	}{
		{[][2]string{{"List-Id", " Rust <rust.rust-lang.org>"}, {"Subject", "invoice"}}, "move to Proton/Folders/rust", false}, // stop: no flag
		{[][2]string{{"From", ` "Git Hub" <noreply@github.com>`}, {"Subject", "Your invoice"}}, "also in Proton/Labels/github; flag $flagged $seen", true},
		{[][2]string{{"From", "a@example.org"}, {"Subject", " =?UTF-8?Q?caf=C3=A9_menu?="}}, "move to Archive", false}, // RFC 2047 decoded
		{[][2]string{{"From", "a@example.org"}, {"Subject", "a\r\n bounce"}}, "ignored: redirect x@example.org", true}, // unfolded; not done
		{[][2]string{{"From", "a@example.org"}, {"Subject", "here"}}, "no change", true},                               // into its own folder
		{[][2]string{{"From", "a@example.org"}, {"Subject", "nothing"}}, "no change", true},
	} {
		o, err := f.run(newMsg(c.fields, 100))
		if err != nil {
			t.Fatal(err)
		}
		if o.String() != c.want || o.Keep != c.keep {
			t.Errorf("%v: got %q keep %v, want %q keep %v", c.fields, o, o.Keep, c.want, c.keep)
		}
	}
}
