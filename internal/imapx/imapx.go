// Package imapx is the little IMAP mailsync needs, on go-imap v2: list folders, scan every
// message's ID header and flags, fetch, append, move, copy, set flags, create folders. Every
// operation selects its folder first; nothing relies on UIDs staying valid between passes.
package imapx

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// Conn is one logged-in IMAP connection.
type Conn struct {
	c        *imapclient.Client
	name     string // for messages: "provider" or "home"
	selected string
	readOnly bool
	gap      time.Duration // at least this long between two commands (0: no pacing)
	next     time.Time     // the earliest the next command may go
}

// Dial connects and logs in: with TLS (implicit, as on port 993; the system's CAs) when
// useTLS, for a server on the internet (Gmail), else without (a server inside the Pi: Bridge on
// loopback, Stalwart on the stack's network). perMinute > 0 paces every command to at most that
// many a minute, evenly spaced: under a server's own limit (Stalwart refuses an account's
// requests past 2,000 in its window, then drops the connection).
func Dial(name, addr, user, password string, perMinute int, useTLS bool) (*Conn, error) {
	dial := imapclient.DialInsecure
	if useTLS {
		dial = imapclient.DialTLS
	}
	c, err := dial(addr, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: connect %s: %w", name, addr, err)
	}
	x := &Conn{c: c, name: name}
	if perMinute > 0 {
		x.gap = time.Minute / time.Duration(perMinute)
	}
	if err := x.cmd().Login(user, password).Wait(); err != nil {
		c.Close()
		return nil, fmt.Errorf("%s: login as %s: %w", name, user, err)
	}
	return x, nil
}

// cmd waits for the command's turn, if paced, and returns the client to send it with.
func (x *Conn) cmd() *imapclient.Client {
	if x.gap > 0 {
		now := time.Now()
		if wait := x.next.Sub(now); wait > 0 {
			time.Sleep(wait)
			now = x.next
		}
		x.next = now.Add(x.gap)
	}
	return x.c
}

// ConnLost says whether err ends the connection's use: the server refused for its rate limit
// ([LIMIT]), said goodbye (BYE), or the connection is gone. Everything after it would fail too.
func ConnLost(err error) bool {
	if ie := (*imap.Error)(nil); errors.As(err, &ie) {
		return ie.Code == imap.ResponseCodeLimit || ie.Type == imap.StatusResponseTypeBye
	}
	var ne net.Error
	return errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &ne)
}

// Close logs out.
func (x *Conn) Close() {
	x.c.Logout().Wait()
	x.c.Close()
}

// Folders lists the selectable folders matching pattern (e.g. "*", or "Proton/*").
func (x *Conn) Folders(pattern string) ([]string, error) {
	list, err := x.cmd().List("", pattern, nil).Collect()
	if err != nil {
		return nil, fmt.Errorf("%s: list: %w", x.name, err)
	}
	var out []string
	for _, m := range list {
		skip := false
		for _, a := range m.Attrs {
			if a == imap.MailboxAttrNoSelect || a == imap.MailboxAttrNonExistent {
				skip = true
			}
		}
		if !skip {
			out = append(out, m.Mailbox)
		}
	}
	return out, nil
}

// Create makes a folder and its parents, if missing.
func (x *Conn) Create(folder string) error {
	have, err := x.Folders("*")
	if err != nil {
		return err
	}
	parts := strings.Split(folder, "/")
	for i := range parts {
		f := strings.Join(parts[:i+1], "/")
		if contains(have, f) {
			continue
		}
		if err := x.cmd().Create(f, nil).Wait(); err != nil {
			return fmt.Errorf("%s: create %q: %w", x.name, f, err)
		}
	}
	return nil
}

func (x *Conn) sel(folder string, readOnly bool) error {
	if x.selected == folder && (x.readOnly == readOnly || !x.readOnly) {
		return nil
	}
	if _, err := x.cmd().Select(folder, &imap.SelectOptions{ReadOnly: readOnly}).Wait(); err != nil {
		x.selected = ""
		return fmt.Errorf("%s: select %q: %w", x.name, folder, err)
	}
	x.selected, x.readOnly = folder, readOnly
	return nil
}

// Msg is one message as scanned: its UID, flags and ID header ("" if it has none).
type Msg struct {
	UID   uint32
	Flags []string
	ID    string
	Date  time.Time // when it arrived (INTERNALDATE)
}

// Scan reads every message's UID, flags and the given ID header in a folder, read-only.
func (x *Conn) Scan(folder, idHeader string) ([]Msg, error) {
	if err := x.sel(folder, true); err != nil {
		return nil, err
	}
	sec := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader, HeaderFields: []string{idHeader}, Peek: true}
	cmd := x.cmd().Fetch(imap.UIDSet{imap.UIDRange{Start: 1, Stop: 0}}, &imap.FetchOptions{UID: true, Flags: true, InternalDate: true, BodySection: []*imap.FetchItemBodySection{sec}})
	bufs, err := cmd.Collect()
	if err != nil {
		return nil, fmt.Errorf("%s: scan %q: %w", x.name, folder, err)
	}
	out := make([]Msg, 0, len(bufs))
	for _, b := range bufs {
		m := Msg{UID: uint32(b.UID), ID: headerValue(b.FindBodySection(sec), idHeader), Date: b.InternalDate}
		for _, f := range b.Flags {
			m.Flags = append(m.Flags, string(f))
		}
		out = append(out, m)
	}
	return out, nil
}

// Headers reads the given header fields of the given messages in a folder, read-only, by UID.
func (x *Conn) Headers(folder string, uids []uint32, fields ...string) (map[uint32]textproto.MIMEHeader, error) {
	out := map[uint32]textproto.MIMEHeader{}
	if len(uids) == 0 {
		return out, nil
	}
	if err := x.sel(folder, true); err != nil {
		return nil, err
	}
	var set imap.UIDSet
	for _, u := range uids {
		set.AddNum(imap.UID(u))
	}
	sec := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader, HeaderFields: fields, Peek: true}
	bufs, err := x.cmd().Fetch(set, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{sec}}).Collect()
	if err != nil {
		return nil, fmt.Errorf("%s: headers in %q: %w", x.name, folder, err)
	}
	for _, b := range bufs {
		block := b.FindBodySection(sec)
		h, _ := textproto.NewReader(bufio.NewReader(bytes.NewReader(append(block, '\r', '\n')))).ReadMIMEHeader()
		out[uint32(b.UID)] = h
	}
	return out, nil
}

// headerValue reads one header's value from a header block.
func headerValue(block []byte, name string) string {
	r := textproto.NewReader(bufio.NewReader(bytes.NewReader(append(block, '\r', '\n'))))
	h, _ := r.ReadMIMEHeader()
	return strings.TrimSpace(h.Get(name))
}

// Fetch returns a message's full text and arrival time.
func (x *Conn) Fetch(folder string, uid uint32) ([]byte, time.Time, error) {
	if err := x.sel(folder, true); err != nil {
		return nil, time.Time{}, err
	}
	sec := &imap.FetchItemBodySection{Peek: true}
	bufs, err := x.cmd().Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{UID: true, InternalDate: true, BodySection: []*imap.FetchItemBodySection{sec}}).Collect()
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s: fetch %q uid %d: %w", x.name, folder, uid, err)
	}
	if len(bufs) != 1 {
		return nil, time.Time{}, fmt.Errorf("%s: fetch %q uid %d: no such message", x.name, folder, uid)
	}
	body := bufs[0].FindBodySection(sec)
	if len(body) == 0 {
		return nil, time.Time{}, fmt.Errorf("%s: fetch %q uid %d: empty message", x.name, folder, uid)
	}
	return body, bufs[0].InternalDate, nil
}

// Append stores a message in a folder with flags and an arrival time, and returns its UID there.
func (x *Conn) Append(folder string, body []byte, flags []string, when time.Time) (uint32, error) {
	var fl []imap.Flag
	for _, f := range flags {
		fl = append(fl, imap.Flag(f))
	}
	cmd := x.cmd().Append(folder, int64(len(body)), &imap.AppendOptions{Flags: fl, Time: when})
	if _, err := cmd.Write(body); err != nil {
		cmd.Close()
		return 0, fmt.Errorf("%s: append to %q: %w", x.name, folder, err)
	}
	if err := cmd.Close(); err != nil {
		return 0, fmt.Errorf("%s: append to %q: %w", x.name, folder, err)
	}
	data, err := cmd.Wait()
	if err != nil {
		return 0, fmt.Errorf("%s: append to %q: %w", x.name, folder, err)
	}
	if data == nil || data.UID == 0 {
		return 0, fmt.Errorf("%s: append to %q: the server didn't say the new UID (UIDPLUS)", x.name, folder)
	}
	return uint32(data.UID), nil
}

// ContentType returns a message's top-level Content-Type header ("" if none).
func (x *Conn) ContentType(folder string, uid uint32) (string, error) {
	if err := x.sel(folder, true); err != nil {
		return "", err
	}
	sec := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"Content-Type"}, Peek: true}
	bufs, err := x.cmd().Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{sec}}).Collect()
	if err != nil {
		return "", fmt.Errorf("%s: fetch %q uid %d: %w", x.name, folder, uid, err)
	}
	if len(bufs) != 1 {
		return "", fmt.Errorf("%s: fetch %q uid %d: no such message", x.name, folder, uid)
	}
	return headerValue(bufs[0].FindBodySection(sec), "Content-Type"), nil
}

// Destroy deletes a message for good (\Deleted, then UID EXPUNGE of that message only).
func (x *Conn) Destroy(folder string, uid uint32) error {
	if err := x.sel(folder, false); err != nil {
		return err
	}
	set := imap.UIDSetNum(imap.UID(uid))
	if err := x.cmd().Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
		return fmt.Errorf("%s: delete %q uid %d: %w", x.name, folder, uid, err)
	}
	if err := x.cmd().UIDExpunge(set).Close(); err != nil {
		return fmt.Errorf("%s: expunge %q uid %d: %w", x.name, folder, uid, err)
	}
	return nil
}

// Move moves a message to another folder on the server (IMAP MOVE).
func (x *Conn) Move(folder string, uid uint32, to string) error {
	if err := x.sel(folder, false); err != nil {
		return err
	}
	if _, err := x.cmd().Move(imap.UIDSetNum(imap.UID(uid)), to).Wait(); err != nil {
		return fmt.Errorf("%s: move %q uid %d to %q: %w", x.name, folder, uid, to, err)
	}
	return nil
}

// Copy copies a message to another folder on the server.
func (x *Conn) Copy(folder string, uid uint32, to string) error {
	if err := x.sel(folder, true); err != nil {
		return err
	}
	if _, err := x.cmd().Copy(imap.UIDSetNum(imap.UID(uid)), to).Wait(); err != nil {
		return fmt.Errorf("%s: copy %q uid %d to %q: %w", x.name, folder, uid, to, err)
	}
	return nil
}

// SetFlags adds and removes flags on a message.
func (x *Conn) SetFlags(folder string, uid uint32, add, del []string) error {
	if err := x.sel(folder, false); err != nil {
		return err
	}
	for _, op := range []struct {
		op    imap.StoreFlagsOp
		flags []string
	}{{imap.StoreFlagsAdd, add}, {imap.StoreFlagsDel, del}} {
		if len(op.flags) == 0 {
			continue
		}
		var fl []imap.Flag
		for _, f := range op.flags {
			fl = append(fl, imap.Flag(f))
		}
		if err := x.cmd().Store(imap.UIDSetNum(imap.UID(uid)), &imap.StoreFlags{Op: op.op, Silent: true, Flags: fl}, nil).Close(); err != nil {
			return fmt.Errorf("%s: flags on %q uid %d: %w", x.name, folder, uid, err)
		}
	}
	return nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
