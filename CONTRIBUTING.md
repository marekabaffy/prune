# Contributing

The [README](README.md) is the spec: it says what prune does, and the code follows it. A change
in behaviour changes the README in the same pull request.

## Build and test

prune builds and runs on macOS only. The Go version is in [`mise.toml`](mise.toml).

```sh
go build -o prune ./cmd/prune
gofmt -l .                    # prints nothing when the code is formatted
go vet ./...
go test -race ./...
```

CI runs these on every pull request, with staticcheck and govulncheck; the
[workflow](.github/workflows/ci.yml) has the exact commands.

Tests create and delete real folders, under the test's own temporary folder. A test for a
removal runs the real removal child. Keep it that way: a fake file system would hide the races
the removal code exists to survive.

## What fits

- **Recipes.** A rule for a tool `recipes/` doesn't cover yet, or a better age for one it does.
  Say in a comment why the verdict and the age are what they are, and what writes to the folder
  (see [what a folder's age means](README.md#what-a-folders-age-means)). Rule names are unique
  across all recipe files, and every file must load; `go test ./internal/config` checks both.
- **Bug fixes**, with a test that fails without the fix.
- **Safety.** Anything that makes prune keep a folder it couldn't judge or couldn't fully remove.
  Report a way to make it remove the wrong thing [privately](SECURITY.md).

## What doesn't

- **Built-in rules or defaults.** prune removes only what the user's file says. Rules ship as
  recipes to copy, never as behaviour.
- **A richer rule language.** A rule is a glob or a command, and trim or ask. For what that can't
  express, a command rule runs the tool that can.
- **Anything in the README's [Not in scope](README.md#not-in-scope).**

Open an issue before a large change, so the design is agreed before the code is written.
