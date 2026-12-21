# Rules for new mail in Proton/INBOX (mailsync home). Folder names are under Proton/;
# "/Name" is from the top. Headers only: bodies are encrypted on the server.
require ["fileinto", "imap4flags", "copy"];

# A mailing list into its folder (Proton/Folders/rust), and nothing more.
if header :contains "list-id" "rust-lang.org" {
  fileinto "Folders/rust";
  stop;
}

# Read, and labelled at home (a top-level folder: the sync leaves it alone), still in the inbox.
if address :domain :is "from" "github.com" {
  addflag "\\Seen";
  fileinto :copy "/Labels/github";
}

# Important: starred.
if anyof (header :contains "subject" "invoice", address :is "from" "boss@example.org") {
  addflag "\\Flagged";
}
