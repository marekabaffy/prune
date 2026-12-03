# Security

prune deletes folders, so a bug that makes it remove something no rule asked for is a security
bug, whether or not anyone is attacking.

## What to report privately

- prune removing, or being made to remove, anything outside the folders a rule matched: through
  a link, a renamed or swapped folder, a mount point, or a path the [safety rules](README.md#safety)
  say can't be matched.
- A config that passes `prune check` and then does something other than what it says.
- A way for another user on the Mac to make your prune delete or run something.

Report these through **Security → Report a vulnerability** on the GitHub repository, which opens
a private advisory. Say which version or commit, the config, and the steps. Expect a first
answer within a week.

## What isn't a vulnerability

- A rule in your own config removing what it matches, or a command rule running the command you
  gave it. prune does what the file says.
- A file written between prune's last check and the removal being lost. The README's safety
  section says where that line is.

Open an ordinary issue for those, and for anything else.

## Supported versions

Fixes go into `main`; there are no release branches.
