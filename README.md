# prune

[![CI](https://github.com/marekabaffy/prune/actions/workflows/ci.yml/badge.svg)](https://github.com/marekabaffy/prune/actions/workflows/ci.yml)

A disk cleaner for macOS that does only what your config says. You list folders and cleanup
commands in one TOML file; prune removes the folders nothing has changed for as long as you
said, runs the commands, and asks before anything that costs more than a rebuild.

Most cleaners wipe a cache whole. prune judges each folder by the newest timestamp of anything
inside it, so a project you built yesterday stays warm while last month's goes.

```
$ prune
Select what to clean  (351.0 GB free)

      RULE                WHAT                              SIZE  UNCHANGED
Trim
> [x] docker-build-cache  docker builder prune -f --fil…
  [x] derived-data        2 folders                      8.6 GB
      [x] Weather-ausotwgszaebpiahcwyjgspjxhyb           6.2 GB     9 days
      [x] Kotlin-cmbxdufxdvyzdkegsccryzwkahps            2.4 GB    12 days
  [x] ios-device-support  iPhone17,1 18.4 (22E240)       5.8 GB   112 days

Ask
  [ ] simulator-runtimes  xcrun simctl runtime delete -…
  [ ] emulators           Pixel_9_Pro_2.avd             15.0 GB    61 days

docker builder prune -f --filter until=72h
Costs: a slower next build

↑/↓ move  space select  a all  enter continue  q quit
```

A rule with two or more folders gets a line of its own above them: space there ticks them all,
and `[-]` means only some are ticked.

## Install

prune runs on macOS only and builds with Go 1.26.7 or later:

```sh
go install github.com/marekabaffy/prune/cmd/prune@latest   # into ~/go/bin
```

Or from a clone, `make install` builds it into `~/.local/bin`.

## Getting started

1. Write `~/.config/prune/prune.toml`. Start from the [recipes](recipes): copy the rules for the
   tools you use, and read why each one's verdict and age are what they are.
2. `prune check` validates the file.
3. `prune -n` lists what prune would do, and why it keeps the rest. It changes nothing.
4. `prune` opens the list, where you pick what to clean.

Start with `ask` rules and use the list until you trust them. `prune trim` acts straight away on
every trim rule, so run `prune trim -n` first.

## How it works

Each rule does one of two things:

- **A folder rule** (`path`) matches folders with a glob. Each matching folder is one item,
  judged by the newest timestamp of anything inside it.
- **A command rule** (`run`) runs a tool's own cleanup, for what only the tool can judge:
  `docker builder prune`, `uv cache prune`, `xcrun simctl runtime delete --notUsedSinceDays 30`.

Each rule is **trim** or **ask**:

- **trim**: `prune trim` acts without asking. For what you'd never miss: build output, a
  download cache.
- **ask**: listed, and acted on only when you pick it. For anything holding data or costing a
  long re-download.

Anything else a folder rule matches is **kept**, with the reason: changed too recently, among
the newest `keep`, a listed process is running, more free space than `below`, the scan ran out
of time, protected.

A trim is a policy ("this is disposable after 7 days unchanged"), not proof that nothing has it
open. Keep anything you couldn't recreate on `ask`.

### What a folder's age means

A folder's age is the time since the newest **write** anywhere inside it, at any depth: the
latest modification, metadata change or creation time of any file, and the latest modification
or creation time of any folder.

Reads don't count: macOS barely records them, and a backup or one stray `grep` resets what it
does. So folder rules suit what gets written whenever you use it: build output, DerivedData,
emulator disks, `node_modules`. For a store that's mostly read, such as a package cache, give the
rule to the whole store ("this tool hasn't been used for 30 days") or use the tool's own command.

## Config

One file, `~/.config/prune/prune.toml`. An empty file does nothing: prune has no defaults.

```toml
protect = ["~/.android/avd/agent_android.avd"]

[derived-data]
path           = "~/Library/Developer/Xcode/DerivedData/*"
skip           = ["*.noindex"]
trim           = "7d"
unless_running = ["xcodebuild"]

[device-support]
path = "~/Library/Developer/Xcode/*DeviceSupport/*"
trim = "90d"
keep = 1                                  # the newest one stays, however old

[emulators]
path           = "~/.android/avd/*.avd"
ask            = "30d"
unless_running = ["qemu-system"]
cost           = "apps and data on the emulator"

[docker-build-cache]
run  = ["docker", "--context", "orbstack", "builder", "prune", "-f",
        "--filter", "until=72h", "--reserved-space", "10GB"]
trim = true
```

| Key | Where | Meaning |
|---|---|---|
| `protect` | top | Folders never removed by a folder rule, nor anything inside them or any folder containing them. Optional. |
| `[name]` | rule | The rule's name, shown in the list and the log, used by `prune apply <name>`. Letters, digits, `-` and `_`. |
| `path` or `run` | rule | A glob whose every matching folder is one item, or a command as a list of arguments. |
| `trim` or `ask` | rule | For `path`, the age a folder must reach: `trim = "7d"`, `ask = "30d"`. For `run`, `true`. |
| `keep` | path rule | Always keep this many of the newest matches, whatever their age. |
| `skip` | path rule | Globs for matches to leave out. Without a `/` a glob is matched against the folder's name, with one against its full path. |
| `unless_running` | rule | Keep every item, or don't run the command, while a process whose command line contains one of these words is running. |
| `min_size` | path rule | Leave out smaller folders. |
| `below` | rule | Offer the rule only while free space is under this; above it, everything the rule covers is kept. For what's in constant use and worth clearing only when space is short. |
| `cost` | rule | What acting on it costs you, shown under the list when the item is highlighted. It never changes the verdict. |

Details:

- **Globs**: `*` matches within one folder name (hidden names too), `**` any number of folders,
  `?` one character, `{a,b}` either. A match is never searched inside for more matches. Only
  folders match. `~` and `$TMPDIR` expand; any other `$` is an error.
- **Durations** are `30m`, `12h`, `7d`, `2w` (a day is 24 hours). **Sizes** are `500MB`, `10GB`,
  in decimal units like Finder's.
- **Free space** is what `df` shows for the volume an item is on.
- **Commands** run in file order, before any folders, every time `prune trim` runs (or when you
  pick them), from your home folder with your environment. One that runs too long is stopped,
  along with what it started, though a tool that detaches a background service keeps it running.
  The command is a name on your `PATH` or an absolute path; an argument starting with `~/`
  expands. `protect` doesn't reach inside a command: what it deletes is up to the tool.
- **Overlaps**: when two rules match the same folder, the first one in the file decides. A trim
  folder holding a folder that another rule asks about or keeps is kept, since removing it would
  take that folder too.
- **Strict**: an unknown key, a `path` rule without a duration, a `run` rule with one, an age or
  size too big to count, a glob that could match your home folder, or a rule name that clashes
  with `protect` stops prune with an error before it looks at the disk.

## Commands

| Command | What it does |
|---|---|
| `prune` | Scans, then shows the list with Trim items ticked and Ask items not, and prints each result as it happens. The highlighted row's full path or command and its cost show under the list. |
| `prune -n` | Lists every item, its verdict and why anything is kept, and changes nothing. Through a pipe, plain `prune` does the same. |
| `prune trim [-n]` | Removes the Trim items and runs the Trim commands. With `-n` it prints what `prune -n` prints, and does nothing. |
| `prune apply [-n] <name> [<path>]` | Acts on one Ask item, if a fresh scan still lists it. With `-n` it lists that item and does nothing. |
| `prune check` | Validates the config without looking at the disk. |

Through a pipe, or with `--json`, `prune -n`, `trim` and `apply` print one JSON object per line,
so scripts and agents read the same decisions you see. Exit status is 0 when everything asked
for succeeded, 1 when a removal or command failed, 2 for a config or usage error.

### JSON output

Every line is one object with `"v": 1`, the format's version. Fields that don't apply are left
out.

| Command | One line per | Fields |
|---|---|---|
| `prune -n`, and `trim` or `apply` with `-n` | item | `rule`, `path` or `run`, `verdict` (`trim`, `ask`, `keep`), `reason` (why it's kept), `newest` (the newest write seen inside, RFC 3339), `size` in bytes, `cost` |
| | note | `note`: folders the scan couldn't read while matching |
| `prune trim`, `prune apply` | item | `rule`, `path` or `run`, `result`, `reason`, `size`, `free_before`, `free_after` (bytes free on the item's volume) |
| | run, last | `free_before`, `free_after` |
| the log, `~/Library/Logs/prune/*.jsonl` | removal or command, and one `start` before each | `time`, `event` (`start`, or a result), `rule`, `path` or `run`, `size`, `reason`, `free_before`, `free_after` |

A `result` is one of:

| Result | Meaning |
|---|---|
| `removed`, `ran` | The folder is gone; the command succeeded. |
| `kept` | A last check refused it, such as a write since the scan or a listed process running. Nothing was removed. |
| `skipped` | Not attempted; `reason` says why: an interrupt, or an earlier folder removal that's stuck. |
| `failed` | The command failed, or the removal didn't finish; `reason` says what's left. |
| `stuck` | The removal or command wouldn't stop; it may still finish. |

`failed` and `stuck` make the run exit with status 1.

## Running it daily

On a Mac nobody sits at, a launchd job can run `prune trim` once a day; rules with `below` do
nothing until space gets low. launchd gives jobs a minimal `PATH`, so the
[example plist](examples/com.example.prune.plist) sets one that finds your tools.

## Safety

- **Nothing built in.** prune removes only what a rule in your file matches.
- **Fails closed.** An error reading a folder, a scan that runs out of time, or contents it
  couldn't delete (such as read-only folders) keep the item.
- **Checks again right before removing,** then renames the folder aside within the folder above
  it and deletes the renamed folder. The rename takes it out of every tool's way at once, so
  nothing sees it half deleted, and a folder swapped for a link in between is put back, not
  followed. A file written after that last check can still be lost: that's the policy you set.
- **Whole folders.** It removes a matched folder, never single old files inside one. A removal
  cut short leaves the folder renamed to `.prune-removing-…` beside where it was. No glob matches
  that name, so no rule picks it up on its own (though removing a folder around it takes it too):
  the result and the log give its path, for you to delete.
- **Paths are checked as places, not text.** Links aren't followed; a folder that is or contains
  a mount point is refused; your home folder, `~/Library`, Documents, Desktop, iCloud Drive,
  CloudStorage, system folders and prune's own files can't be matched, by any name.
- **A stuck removal can't hang prune.** Each removal runs in a child process with a time limit;
  one that doesn't finish is reported as stuck (on a Mac that hasn't restarted in months a delete
  can hang in the kernel until a restart), and the rest of the run is skipped. The next run sees
  it still going and stops, so two never overlap.
- **Stops cleanly.** On Ctrl-C while it cleans, or when launchd stops the job, prune stops the
  command or removal that's running, logs it as failed, skips the rest and exits with status 1.
  Quitting the list changes nothing.
- **One run at a time,** and every removal and command is logged to `~/Library/Logs/prune/`.
- **Deleted, not moved to the Trash:** a folder in the Trash still takes the space.
- **Never runs as root.**

## Not in scope

- Scheduling: launchd or cron calls `prune trim`.
- General Mac clutter, app caches and uninstalling: [Mole](https://github.com/tw93/Mole), which
  cleans most developer caches whole.
- Finding project build folders by name: [kondo](https://github.com/tbillington/kondo),
  [npkill](https://github.com/voidcosmos/npkill).
- Sorting and renaming files: [organize](https://github.com/tfeldmann/organize),
  [Hazel](https://www.noodlesoft.com/).

prune borrows its idea of age from
[systemd-tmpfiles](https://www.freedesktop.org/software/systemd/man/latest/tmpfiles.d.html).

## License

[MIT](LICENSE). To contribute, read [CONTRIBUTING.md](CONTRIBUTING.md); to report a way to make
prune remove the wrong thing, [SECURITY.md](SECURITY.md).
