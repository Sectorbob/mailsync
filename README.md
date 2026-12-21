# mailsync

Keeps a provider's mailbox and its copy on your own mail server in step, **both ways**, by the
provider's own message IDs. Made for [Proton Mail Bridge](https://github.com/ProtonMail/proton-bridge)
on one side and [Stalwart](https://stalw.art) (storing mail PGP-encrypted at rest) on the other;
any IMAP provider works (Gmail: see "Other providers").

Why not mbsync: when your server stores mail encrypted, any tool that syncs by *copying* (mbsync,
offlineimap) uploads the **encrypted** copy back to the provider when you move a message at home.
mailsync never uploads. A move at home becomes a real move at the provider (IMAP MOVE), so the
provider keeps its readable original.

## The rules

A message is identified by the provider's ID (Proton: the `X-Pm-Internal-Id` header Bridge adds;
the home copy keeps its headers readable), wherever it is. Each pass compares both sides with what
they last agreed on (the state):

| What changed | What mailsync does |
|---|---|
| New at the provider | Copies it home (the only thing ever fetched in full) |
| Moved at the provider | Moves the home copy, server-side (it stays as stored) |
| Moved at home | Moves it at the provider (**full** mode) |
| Moved on both sides | The provider wins |
| Deleted at home (e.g. moved to the home trash) | Moves it to the provider's **Trash**, never further. While it's there, it isn't copied home again |
| Deleted for good at the provider | Moves the home copy to the home trash |
| Read / starred / answered, on either side | Same flag on the other; both changed: the provider wins |
| Only at home (no provider ID) | Nothing: never uploaded |
| In two provider folders, or moved at home into a folder the provider lacks | Not changed at the provider; logged |
| At the provider but in no synced folder (Proton: snoozed, scheduled, no location; seen in `all_folder`, "All Mail") | **Unplaced:** never taken for deleted; `plan` lists them (date, sender, subject, views). With `unplaced_home`, one never seen before is copied home into that folder, one way: nothing about it is ever changed at the provider, and at home it's yours to move or delete. If it gets a real folder at the provider, the home copy follows it there. Moved at home into another synced folder (in **full** mode): given that folder at the provider (`place-provider`: a copy from all-mail into it, which Bridge applies as the folder), journaled, under the breaker; `undo` can't take it back (the provider can't make it unplaced again) and says so |

## Safety

- **Modes:** `plan` writes nothing anywhere and prints what it would do; `pull` writes only at
  home (the provider is read-only; home changes wait); `full` also writes at the provider.
- **Breaker:** a pass that would make more than `breaker` changes at the provider makes none,
  says so (ntfy), and waits for `mailsync approve N`.
- **Sanity check:** if the provider shows less than half the messages known, the pass stops
  before doing anything (a half-synced Bridge, the wrong account).
- **Journal:** every change at the provider is appended to `journal.jsonl`;
  `mailsync undo -since 2h` reverses them (`-dry` to see what it would do).
- **Never deletes at the provider:** the worst it does there is move a message to Trash.
- **Encrypted or nothing** (`require_encrypted`): each copy made at home is checked to be stored
  encrypted (Content-Type `multipart/encrypted`). Stalwart stores plain text when an account's key
  can't be used, saying so only in its log; mailsync then deletes that copy (the original is
  still at the provider), stops, and says so (ntfy).
- **Alerts** (ntfy, optional: `"ntfy"` in the config): a tripped breaker, a stop (the sanity
  check, an unencrypted copy), and three failed passes in a row (a server down, a login refused).
  The same alert isn't repeated for 6 hours while its cause lasts. After any alert, the next
  clean pass says "working again". `mailsync notify-test` checks the topic. Posts honour
  `HTTPS_PROXY`.
- State is written atomically; a failed action leaves that message's state as it was, so the
  next pass tries again.
- **Oldest first:** copies are made in order of arrival at the provider, so a first copy of a
  mailbox is stored at home in date order (and stops, if interrupted, at a date, not at random).
- **Pacing** (`requests_per_minute`, per server, optional): every IMAP command is spaced out to
  stay under the server's own limit. Stalwart refuses an account's requests past 2,000 a minute
  (`[LIMIT]`) and then drops the connection; a copy takes about three requests at home. A
  refusal or a lost connection stops the pass at once, keeping what it did: the next pass
  carries on.
- **Logs that outlive the container:** `run` and `once` also write their log to
  `<data_dir>/mailsync.log` (moved to `mailsync.log.1` past 5 MB) and a crash's report to
  `<data_dir>/crash.log`, so a container recreated (a release rolled back) doesn't take them
  with it. A pass with 500 copies home or more (a first pass) logs its progress every 500:
  `progress: copy-home 1500 of 30432 (4%), up to 2009-03-14` (the arrival date reached).

## Other providers (Gmail)

One mailsync per provider account, each with its own config, `data_dir` and `home_prefix`, and
a `"name"` (e.g. `"gmail"`), which its alerts' titles carry: "mailsync (gmail) failing".
For a provider on the internet, and one whose messages carry no ID of the provider's own:

- **`"tls": true`**: implicit TLS (port 993), checked against the system's CAs.
- **`"user_file"`** instead of `"user"`: the login comes from a file, like the password, so the
  address stays out of the config's repo.
- **`"id_header": "Message-ID"`**: the standard header, which nearly every message has.
  **`"without_id": "skip"`** leaves one without it alone (counted), instead of stopping the
  pass, which stays the default: for Proton a missing ID means Bridge is broken. Two different
  messages sharing a Message-ID are never merged: left alone on both sides, listed by `plan`.
- **`"folder_names"`**: provider folders renamed at home, e.g. `"[Gmail]/Sent Mail": "Sent"`.
  A home name two synced folders would share is refused.
- **Exclude entries** match a folder's exact name first, then as a pattern: `"[Gmail]/All Mail"`
  works (as a pattern, `[Gmail]` means one of G, m, a, i, l).

Gmail's labels are IMAP folders: a message with two labels is in two folders, at home too.
"Archived" mail has no label left: it's only in `[Gmail]/All Mail`, so with `all_folder` and
`unplaced_home` it's copied into that folder at home. `mailsync.gmail.example.json` is a start.
Gmail needs an app password (Google account, 2-Step Verification on). Run Gmail in `pull`
mode: `full` mode's rules haven't been worked out for labels yet (a message in two folders
isn't moved at the provider; a home move into the archive folder isn't an archive at Gmail).

## A unified inbox (`mailsync view`)

One folder at home holding every inbox: `INBOX`, `Proton/INBOX`, `Gmail/INBOX` in **All
Inboxes**. The same message, in two folders (Stalwart keeps one copy): read, starred and
answered are the same in both. What you do to a message in the view is done in its own folder,
so the syncs carry it on to the provider:

| In the view (your mail app) | What `mailsync view` does |
|---|---|
| New mail in a source | Adds it to the view |
| Archived (moved into `archive`) | Moves it into its source's own archive (`Proton/Archive`), if the source names one |
| Deleted (moved to the trash), or moved elsewhere | Takes it out of its source: it's only where you put it |
| Removed from the view only (expunged there) | Keeps it out of the view; it stays in its source |
| Gone from its source (moved there, or by a sync) | Takes it out of the view |
| Put into the view by hand | Nothing |

It needs a server where one message can be in several folders, and JMAP (RFC 8621), which
names a message the same wherever it is: Stalwart. Its own config (`mailsync.view.example.json`)
and data folder, its own container: `mailsync -config view.json view run` (a pass every
`interval`, default 1m; `view plan` shows the next pass, `view once` makes one). It changes
only home folders, through the app password the syncs use. **Breaker:** more than `breaker`
(default 200) messages taken out of their sources in one pass: none are, and an alert says so.
It remembers the view folder's id: a view folder recreated starts over, rather than taking
every message for removed from it.

## Using it

```
mailsync [-config FILE] plan                    what a pass would do; writes nothing
mailsync [-config FILE] once [-mode M]          one pass
mailsync [-config FILE] run                     a pass every interval (the container's default)
mailsync [-config FILE] approve N               let the next pass make up to N provider changes
mailsync [-config FILE] undo -since D [-dry]    reverse provider changes made in the last D
mailsync [-config FILE] journal [-since D]      list provider changes made
mailsync [-config FILE] notify-test             send a test alert to the ntfy topic
mailsync version
```

The config is JSON (`mailsync.example.json`; default path `/config/mailsync.json`). Passwords
are read from files. Both servers are reached with plain IMAP: mailsync is meant to run next to
them (Bridge on loopback, the home server on a private network).

Image: `ghcr.io/sectorbob/mailsync:<version>` (`version.env`), arm64 and amd64, built by GitHub
Actions (`.github/workflows/build.yml`), running as uid 8145 with `/data` for its state.

## Tests

`go test ./...` covers the rules (`internal/engine`). The whole program was tested against a
Stalwart server with a second account standing in for Bridge: copy home, encrypted check
(and its failure), moves both ways, flags, home delete to provider Trash, breaker, approve,
journal, undo.

## License

MIT (`LICENSE`).
