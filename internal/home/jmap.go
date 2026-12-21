package home

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// A minimal JMAP client (RFC 8620, 8621): the few calls the view makes, to Stalwart.
type client struct {
	base, user, pw string // base: e.g. http://tailscale:8080; the session's own URLs aren't used
	account        string
	maxGet, maxSet int
	maxCalls       int
	hc             *http.Client
}

const (
	capCore = "urn:ietf:params:jmap:core"
	capMail = "urn:ietf:params:jmap:mail"
)

func dial(base, user, pw string) (*client, error) {
	c := &client{base: strings.TrimSuffix(base, "/"), user: user, pw: pw, hc: &http.Client{Timeout: time.Minute}}
	var s struct {
		Capabilities    map[string]json.RawMessage `json:"capabilities"`
		PrimaryAccounts map[string]string          `json:"primaryAccounts"`
	}
	if err := c.http(http.MethodGet, "/jmap/session", nil, &s); err != nil {
		return nil, fmt.Errorf("jmap session: %w", err)
	}
	if c.account = s.PrimaryAccounts[capMail]; c.account == "" {
		return nil, fmt.Errorf("jmap session: no mail account")
	}
	var core struct {
		MaxObjectsInGet   int `json:"maxObjectsInGet"`
		MaxObjectsInSet   int `json:"maxObjectsInSet"`
		MaxCallsInRequest int `json:"maxCallsInRequest"`
	}
	_ = json.Unmarshal(s.Capabilities[capCore], &core)
	c.maxGet, c.maxSet, c.maxCalls = max(core.MaxObjectsInGet, 1), max(core.MaxObjectsInSet, 1), max(core.MaxCallsInRequest, 1)
	c.maxGet, c.maxSet = min(c.maxGet, 500), min(c.maxSet, 500)
	return c, nil
}

func (c *client) http(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.user, c.pw)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s %s", path, resp.Status, strings.TrimSpace(string(b[:min(len(b), 300)])))
	}
	return json.Unmarshal(b, out)
}

// call is one method call; its result is decoded into Out.
type call struct {
	Method string
	Args   map[string]any
	Out    any
}

// do sends calls, as many to a request as the server allows, and decodes each result.
func (c *client) do(calls ...call) error {
	for len(calls) > 0 {
		n := min(len(calls), c.maxCalls)
		batch := calls[:n]
		calls = calls[n:]
		mc := make([][]any, n)
		for i, k := range batch {
			k.Args["accountId"] = c.account
			mc[i] = []any{k.Method, k.Args, fmt.Sprint(i)}
		}
		var r struct {
			MethodResponses [][]json.RawMessage `json:"methodResponses"`
		}
		if err := c.http(http.MethodPost, "/jmap/", map[string]any{"using": []string{capCore, capMail}, "methodCalls": mc}, &r); err != nil {
			return err
		}
		if len(r.MethodResponses) != n {
			return fmt.Errorf("jmap: %d answers to %d calls", len(r.MethodResponses), n)
		}
		for i, mr := range r.MethodResponses {
			var name string
			if len(mr) != 3 || json.Unmarshal(mr[0], &name) != nil {
				return fmt.Errorf("jmap: a malformed answer to %s", batch[i].Method)
			}
			if name == "error" {
				return fmt.Errorf("jmap: %s: %s", batch[i].Method, mr[1])
			}
			if batch[i].Out != nil {
				if err := json.Unmarshal(mr[1], batch[i].Out); err != nil {
					return fmt.Errorf("jmap: %s: %w", batch[i].Method, err)
				}
			}
		}
	}
	return nil
}

// mailboxes: every mailbox's full path (IMAP style: "Proton/INBOX"; the inbox is "INBOX") by id.
func (c *client) mailboxes() (map[string]string, error) {
	var r struct {
		List []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			ParentID string `json:"parentId"`
			Role     string `json:"role"`
		} `json:"list"`
	}
	if err := c.do(call{"Mailbox/get", map[string]any{"ids": nil, "properties": []string{"name", "parentId", "role"}}, &r}); err != nil {
		return nil, err
	}
	type mb struct{ name, parent string }
	byID := map[string]mb{}
	for _, m := range r.List {
		name := m.Name
		if m.Role == "inbox" && m.ParentID == "" {
			name = "INBOX"
		}
		byID[m.ID] = mb{name, m.ParentID}
	}
	paths := map[string]string{}
	for id := range byID {
		p, cur := "", id
		for depth := 0; cur != "" && depth < 64; depth++ {
			m, ok := byID[cur]
			if !ok {
				break
			}
			if p == "" {
				p = m.name
			} else {
				p = m.name + "/" + p
			}
			cur = m.parent
		}
		paths[id] = p
	}
	return paths, nil
}

func (c *client) createMailbox(name string) (string, error) {
	var r struct {
		Created    map[string]struct{ ID string } `json:"created"`
		NotCreated map[string]json.RawMessage     `json:"notCreated"`
	}
	if err := c.do(call{"Mailbox/set", map[string]any{"create": map[string]any{"v": map[string]any{"name": name, "parentId": nil}}}, &r}); err != nil {
		return "", err
	}
	if m, ok := r.Created["v"]; ok && m.ID != "" {
		return m.ID, nil
	}
	return "", fmt.Errorf("jmap: creating %q refused: %s", name, r.NotCreated["v"])
}

// inMailbox: the ids of every email in a mailbox.
func (c *client) inMailbox(id string) ([]string, error) {
	var all []string
	for {
		var r struct {
			IDs   []string `json:"ids"`
			Total int      `json:"total"`
		}
		if err := c.do(call{"Email/query", map[string]any{"filter": map[string]any{"inMailbox": id}, "position": len(all), "limit": 5000, "calculateTotal": true}, &r}); err != nil {
			return nil, err
		}
		all = append(all, r.IDs...)
		if len(r.IDs) == 0 || len(all) >= r.Total {
			return all, nil
		}
	}
}

// mailboxIDs: each email's mailboxes (emails that no longer exist are left out).
func (c *client) mailboxIDs(ids []string) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	type res struct {
		List []struct {
			ID         string          `json:"id"`
			MailboxIDs map[string]bool `json:"mailboxIds"`
		} `json:"list"`
	}
	var calls []call
	var results []*res
	for i := 0; i < len(ids); i += c.maxGet {
		r := &res{}
		results = append(results, r)
		calls = append(calls, call{"Email/get", map[string]any{"ids": ids[i:min(i+c.maxGet, len(ids))], "properties": []string{"mailboxIds"}}, r})
	}
	if err := c.do(calls...); err != nil {
		return nil, err
	}
	for _, r := range results {
		for _, e := range r.List {
			out[e.ID] = e.MailboxIDs
		}
	}
	return out, nil
}

// describe: each email's date, sender and subject, for the log.
func (c *client) describe(ids []string) (map[string]string, error) {
	out := map[string]string{}
	type res struct {
		List []struct {
			ID         string `json:"id"`
			Subject    string `json:"subject"`
			ReceivedAt string `json:"receivedAt"`
			From       []struct {
				Email string `json:"email"`
			} `json:"from"`
		} `json:"list"`
	}
	var calls []call
	var results []*res
	for i := 0; i < len(ids); i += c.maxGet {
		r := &res{}
		results = append(results, r)
		calls = append(calls, call{"Email/get", map[string]any{"ids": ids[i:min(i+c.maxGet, len(ids))], "properties": []string{"subject", "receivedAt", "from"}}, r})
	}
	if err := c.do(calls...); err != nil {
		return nil, err
	}
	for _, r := range results {
		for _, e := range r.List {
			from := ""
			if len(e.From) > 0 {
				from = e.From[0].Email
			}
			subj := e.Subject
			if len([]rune(subj)) > 60 {
				subj = string([]rune(subj)[:60]) + "…"
			}
			out[e.ID] = fmt.Sprintf("%.10s  %s  %q", e.ReceivedAt, from, subj)
		}
	}
	return out, nil
}

// patch applies JMAP patches (path -> value: "mailboxIds/X": true or nil, "keywords/$seen":
// true), per email. Returns the emails refused, and why.
func (c *client) patch(changes map[string]map[string]any) (map[string]string, error) {
	ids := make([]string, 0, len(changes))
	for id := range changes {
		ids = append(ids, id)
	}
	type res struct {
		NotUpdated map[string]json.RawMessage `json:"notUpdated"`
	}
	var calls []call
	var results []*res
	for i := 0; i < len(ids); i += c.maxSet {
		upd := map[string]any{}
		for _, id := range ids[i:min(i+c.maxSet, len(ids))] {
			upd[id] = changes[id]
		}
		r := &res{}
		results = append(results, r)
		calls = append(calls, call{"Email/set", map[string]any{"update": upd}, r})
	}
	if err := c.do(calls...); err != nil {
		return nil, err
	}
	refused := map[string]string{}
	for _, r := range results {
		for id, why := range r.NotUpdated {
			refused[id] = string(why)
		}
	}
	return refused, nil
}

// header is one email's headers (raw fields), size, and a line naming it for the log.
type header struct {
	fields [][2]string
	size   int
	about  string
}

// headers: the headers of emails, for the filters.
func (c *client) headers(ids []string) (map[string]header, error) {
	out := map[string]header{}
	type res struct {
		List []struct {
			ID      string `json:"id"`
			Size    int    `json:"size"`
			Headers []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"headers"`
			Subject    string `json:"subject"`
			ReceivedAt string `json:"receivedAt"`
			From       []struct {
				Email string `json:"email"`
			} `json:"from"`
		} `json:"list"`
	}
	var calls []call
	var results []*res
	for i := 0; i < len(ids); i += c.maxGet {
		r := &res{}
		results = append(results, r)
		calls = append(calls, call{"Email/get", map[string]any{"ids": ids[i:min(i+c.maxGet, len(ids))],
			"properties": []string{"headers", "size", "subject", "receivedAt", "from"}}, r})
	}
	if err := c.do(calls...); err != nil {
		return nil, err
	}
	for _, r := range results {
		for _, e := range r.List {
			h := header{size: e.Size}
			for _, f := range e.Headers {
				h.fields = append(h.fields, [2]string{f.Name, f.Value})
			}
			from := ""
			if len(e.From) > 0 {
				from = e.From[0].Email
			}
			subj := e.Subject
			if len([]rune(subj)) > 60 {
				subj = string([]rune(subj)[:60]) + "…"
			}
			h.about = fmt.Sprintf("%.10s  %s  %q", e.ReceivedAt, from, subj)
			out[e.ID] = h
		}
	}
	return out, nil
}

// latest: the ids of a mailbox's newest n emails, newest first.
func (c *client) latest(id string, n int) ([]string, error) {
	var r struct {
		IDs []string `json:"ids"`
	}
	err := c.do(call{"Email/query", map[string]any{"filter": map[string]any{"inMailbox": id},
		"sort": []map[string]any{{"property": "receivedAt", "isAscending": false}}, "limit": n}, &r})
	return r.IDs, err
}
