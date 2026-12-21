package home

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/textproto"
	"os"
	"slices"
	"strings"

	"github.com/foxcpp/go-sieve"
	"github.com/foxcpp/go-sieve/interp"
)

// Filter is one folder's rules: a Sieve script (RFC 5228, with fileinto, imap4flags, copy,
// variables, relational) run on each message new in Folder. Folder names in the script are
// under Root ("Proton/": fileinto "Folders/news" is Proton/Folders/news), so a move stays in
// its account's tree, where that account's sync can carry it to the provider; a name starting
// with "/" is from the top ("/Archive").
type Filter struct {
	Folder string `json:"folder"`
	Script string `json:"script"`
	Root   string `json:"root,omitempty"`
	script *sieve.Script
}

// loadScript reads and checks a Sieve script ("-": standard input).
func loadScript(file string) (*sieve.Script, error) {
	var r io.Reader = os.Stdin
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	s, err := sieve.Load(r, sieve.DefaultOptions())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return s, nil
}

// Msg is what a script sees of a message: its headers (the bodies are encrypted here) and size.
type Msg struct {
	Header textproto.MIMEHeader
	Size   int
}

// addressHeaders keep their raw value: the address tests parse them (and decode names) themselves.
var addressHeaders = map[string]bool{"From": true, "To": true, "Cc": true, "Bcc": true, "Sender": true,
	"Reply-To": true, "Resent-From": true, "Resent-To": true, "Resent-Cc": true, "Delivered-To": true}

var words = mime.WordDecoder{}

// newMsg builds a Msg from raw header fields (JMAP's "headers": name, raw value), unfolded, and
// for text headers RFC 2047-decoded, as Sieve compares them.
func newMsg(fields [][2]string, size int) Msg {
	h := textproto.MIMEHeader{}
	for _, f := range fields {
		name := textproto.CanonicalMIMEHeaderKey(f[0])
		v := strings.Join(strings.Fields(strings.ReplaceAll(f[1], "\r\n", " ")), " ")
		if !addressHeaders[name] {
			if d, err := words.DecodeHeader(v); err == nil {
				v = d
			}
		}
		h.Add(name, v)
	}
	return Msg{Header: h, Size: size}
}

// Outcome is what a script decided for one message.
type Outcome struct {
	Keep    bool     // stays in its folder
	Into    []string // folders it's filed into (full names, Root applied)
	Flags   []string // keywords to add, JMAP style ($seen, $flagged, ...)
	Ignored []string // actions not done here (redirect, reject, discard)
}

// Changes reports whether the outcome changes anything.
func (o Outcome) Changes() bool { return !o.Keep || len(o.Into) > 0 || len(o.Flags) > 0 }

func (o Outcome) String() string {
	var p []string
	if len(o.Into) > 0 {
		verb := "move to"
		if o.Keep {
			verb = "also in"
		}
		p = append(p, verb+" "+strings.Join(o.Into, ", "))
	}
	if len(o.Flags) > 0 {
		p = append(p, "flag "+strings.Join(o.Flags, " "))
	}
	if len(o.Ignored) > 0 {
		p = append(p, "ignored: "+strings.Join(o.Ignored, ", "))
	}
	if len(p) == 0 {
		return "no change"
	}
	return strings.Join(p, "; ")
}

// keyword maps an IMAP flag to its JMAP keyword.
func keyword(flag string) string {
	switch strings.ToLower(flag) {
	case `\seen`:
		return "$seen"
	case `\flagged`:
		return "$flagged"
	case `\answered`:
		return "$answered"
	case `\draft`:
		return "$draft"
	case `\deleted`:
		return "" // not a JMAP keyword; deleting isn't a filter's to do
	}
	return strings.ToLower(flag)
}

// name applies a filter's Root to a script's folder name.
func (f *Filter) name(mb string) string {
	if strings.HasPrefix(mb, "/") {
		return strings.TrimPrefix(mb, "/")
	}
	return f.Root + mb
}

// run runs the filter's script on one message.
func (f *Filter) run(m Msg) (Outcome, error) {
	return runScript(f.script, f, m)
}

func runScript(s *sieve.Script, f *Filter, m Msg) (Outcome, error) {
	d := sieve.NewRuntimeData(s, interp.DummyPolicy{}, interp.EnvelopeStatic{}, interp.MessageStatic{Size: m.Size, Header: m.Header})
	if err := s.Execute(context.Background(), d); err != nil {
		return Outcome{Keep: true}, err
	}
	var o Outcome
	flags := map[string]bool{}
	addFlags := func(fl interp.Flags) {
		for _, x := range fl {
			if k := keyword(x); k != "" {
				flags[k] = true
			}
		}
	}
	keep := true // implicit keep, unless an action cancels it
	for _, a := range d.AppliedActions {
		switch a := a.(type) {
		case interp.ActionKeep:
			addFlags(a.Flags)
		case interp.ActionFileInto:
			if !a.Copy {
				keep = false
			}
			to := f.name(a.Mailbox)
			if to == f.Folder {
				keep = true // filed into its own folder: stays
			} else if !slices.Contains(o.Into, to) {
				o.Into = append(o.Into, to)
			}
			addFlags(a.Flags)
		case interp.ActionRedirect:
			o.Ignored = append(o.Ignored, "redirect "+a.Address)
		case interp.ActionReject:
			o.Ignored = append(o.Ignored, "reject")
		case interp.ActionEReject:
			o.Ignored = append(o.Ignored, "ereject")
		case interp.ActionDiscard:
			o.Ignored = append(o.Ignored, "discard")
		}
	}
	if len(o.Into) == 0 {
		keep = true // nothing filed: never lost (discard, reject aren't done here)
	}
	o.Keep = keep
	addFlags(d.Flags) // the flags variable at the end applies to the message as stored
	o.Flags = slices.Sorted(func(yield func(string) bool) {
		for k := range flags {
			if !yield(k) {
				return
			}
		}
	})
	return o, nil
}
