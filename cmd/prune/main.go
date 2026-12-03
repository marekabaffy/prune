// prune is a disk cleaner for macOS that does only what its config says. See the README.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/marekabaffy/prune/internal/config"
	"github.com/marekabaffy/prune/internal/guard"
	"github.com/marekabaffy/prune/internal/output"
	"github.com/marekabaffy/prune/internal/picker"
	"github.com/marekabaffy/prune/internal/plan"
	"github.com/marekabaffy/prune/internal/procs"
	"github.com/marekabaffy/prune/internal/remove"
	"github.com/marekabaffy/prune/internal/runlog"
)

// version is set at build time for releases.
var version = "dev"

// buildVersion is the release's version, or the one Go recorded for a build from source
// (go install's tag, or the commit a local build was made from).
func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return version
}

const usage = `prune removes the folders your config says nothing has changed lately.

Usage:
  prune [flags]                 choose what to clean (in a terminal)
  prune -n                      list every item and its verdict; changes nothing
  prune trim [-n]               run the Trim commands and remove the Trim folders
  prune apply [-n] <rule> [<path>]
                                act on one Ask item, if a fresh scan still lists it
  prune check                   validate the config

Every removal and command is logged to ~/Library/Logs/prune/, one JSON object per line.

Flags:
      --config FILE   config file (default ~/.config/prune/prune.toml)
  -n, --dry-run       list what would be acted on and why, and change nothing
      --json          print JSON Lines (the default through a pipe)
  -h, --help          show this help
      --version       show the version
`

// Replaceable in tests.
var (
	timeNow = time.Now
	geteuid = os.Geteuid
	stdin   = any(os.Stdin)
	pickRun = picker.Run
)

func main() {
	if runtime.GOOS != "darwin" {
		// What counts as a change, and which folders are never removed, are macOS's.
		fmt.Fprintln(os.Stderr, "prune: only runs on macOS")
		os.Exit(2)
	}
	if len(os.Args) > 1 && os.Args[1] == "__remove" {
		os.Exit(remove.Child(os.Args[2:]))
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are reported below, once
	fs.Usage = func() {}
	configPath := fs.String("config", "", "config file")
	asJSON := fs.Bool("json", false, "print JSON Lines")
	dryRun := fs.Bool("dry-run", false, "say what would be removed")
	fs.BoolVar(dryRun, "n", false, "say what would be removed")
	showVersion := fs.Bool("version", false, "show the version")
	var positional []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Fprint(stdout, usage)
				return 0
			}
			fmt.Fprintf(stderr, "prune: %v\nRun 'prune --help' for usage.\n", err)
			return 2
		}
		rest = fs.Args()
		if len(rest) == 0 {
			break
		}
		positional = append(positional, rest[0])
		rest = rest[1:]
	}
	// The command is the first word that isn't a flag, so flags may come before or after it.
	command, bare := "", true
	if len(positional) > 0 {
		command, bare, positional = positional[0], false, positional[1:]
	}

	if *showVersion {
		command = "version"
	}
	switch command {
	case "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "version":
		fmt.Fprintln(stdout, "prune", buildVersion())
		return 0
	case "", "check", "trim", "apply":
	default:
		fmt.Fprintf(stderr, "prune: unknown command %q\nRun 'prune --help' for usage.\n", command)
		return 2
	}

	env, err := environment()
	if err != nil {
		fmt.Fprintln(stderr, "prune:", err)
		return 2
	}
	if want := map[string][2]int{"apply": {1, 2}}[command]; len(positional) < want[0] || len(positional) > want[1] {
		fmt.Fprintf(stderr, "prune: wrong arguments for %s\nRun 'prune --help' for usage.\n", command)
		return 2
	}
	jsonOut := *asJSON || !isTerminal(stdout)

	path := *configPath
	if path == "" {
		path = filepath.Join(env.Home, ".config", "prune", "prune.toml")
	}
	cfg, err := config.Load(path, env)
	if err != nil {
		fmt.Fprintln(stderr, "prune:", err)
		return 2
	}

	switch command {
	case "check":
		fmt.Fprintf(stdout, "%s: %s, no errors\n", cfg.File, output.Plural(len(cfg.Rules), "rule"))
		return 0
	case "trim", "apply":
		if !*dryRun {
			return act(command, positional, cfg, env, jsonOut, stdout, stderr)
		}
	}

	// The list removes what you confirm, so a dry run gets the plan instead.
	if bare && !*asJSON && !*dryRun && isTerminal(stdout) && isTerminal(stdin) {
		return pick(cfg, env, stdout, stderr)
	}

	// The preview: prune -n, and trim or apply with -n. The verdicts say what trim would do.
	now := timeNow()
	p := plan.Build(context.Background(), cfg, plan.Options{Now: now, Home: env.Home})
	if command == "apply" {
		items, err := chooseAsk(p.Items, positional)
		if err != nil {
			fmt.Fprintln(stderr, "prune:", err)
			return 1
		}
		p.Items = items
	}
	if jsonOut {
		if err := output.JSON(stdout, p); err != nil {
			fmt.Fprintln(stderr, "prune:", err)
			return 1
		}
		return 0
	}
	if err := output.Table(stdout, p, now); err != nil {
		fmt.Fprintln(stderr, "prune:", err)
		return 1
	}
	return 0
}

// interruptible returns a context that Ctrl-C or SIGTERM (launchd stopping the job) cancels, so
// a run can stop what it's doing and report it. A second signal ends prune at once.
func interruptible() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

func logDir(env config.Env) string { return filepath.Join(env.Home, "Library", "Logs", "prune") }

func stateDir(env config.Env) string {
	return filepath.Join(env.Home, "Library", "Application Support", "prune")
}

// locked runs f holding the run lock and the log, so only one run removes things at a time.
func locked(env config.Env, stderr io.Writer, f func(lock *os.File, log *runlog.Log) int) int {
	if geteuid() == 0 {
		fmt.Fprintln(stderr, "prune: refusing to run as root")
		return 2
	}
	lock, err := remove.Lock(stateDir(env))
	if err != nil {
		fmt.Fprintln(stderr, "prune:", err)
		return 1
	}
	defer lock.Close()
	log, err := runlog.Open(logDir(env), timeNow)
	if err != nil {
		fmt.Fprintln(stderr, "prune: can't write the log, so removing nothing:", err)
		return 1
	}
	defer log.Close()
	return f(lock, log)
}

// pick is plain prune in a terminal: it scans, lets you choose, then cleans what you chose the
// way trim does. The lock is taken only once the list has closed, so a list left open can't
// block a scheduled trim, and each removal re-checks what it's about to delete.
func pick(cfg *config.Config, env config.Env, stdout, stderr io.Writer) int {
	if geteuid() == 0 {
		fmt.Fprintln(stderr, "prune: refusing to run as root")
		return 2
	}
	now := timeNow()
	ctx, stop := interruptible()
	defer stop()
	result, err := pickRun(picker.Config{
		Now:  timeNow,
		Home: env.Home,
		Free: func() int64 { n, _ := plan.FreeSpace(env.Home); return n },
		Scan: func(ctx context.Context, onRule func(string, int, int)) *plan.Plan {
			return plan.Build(ctx, cfg, plan.Options{Now: now, Home: env.Home, OnRule: onRule})
		},
	})
	switch {
	case ctx.Err() != nil:
		fmt.Fprintln(stderr, "prune: interrupted; nothing was removed")
		return 1
	case err != nil:
		fmt.Fprintln(stderr, "prune:", err)
		return 1
	}
	t := output.ThemeFor(stdout)
	if result.Plan != nil {
		for _, n := range result.Plan.Notes {
			fmt.Fprintln(stdout, t.Ask.Render("note: ")+n)
		}
	}
	if len(result.Chosen) == 0 {
		if result.Plan != nil && !hasActionable(result.Plan) {
			fmt.Fprintln(stdout, t.Good.Render("✓")+" Nothing to clean.")
		} else {
			fmt.Fprintln(stdout, t.Dim.Render("Nothing changed."))
		}
		return 0
	}
	return locked(env, stderr, func(lock *os.File, log *runlog.Log) int {
		before, _ := plan.FreeSpace(env.Home)
		outcomes := remove.Run(result.Chosen, remove.Options{
			Ctx: ctx, Home: env.Home, Log: log, Lock: lock, Recheck: recheck(cfg, env),
			// Each result is printed as it ends, over a line saying what's running.
			OnStart: func(it plan.Item) { fmt.Fprint(stdout, t.Dim.Render("… "+it.Rule)) },
			OnDone:  func(o remove.Outcome) { fmt.Fprint(stdout, "\r\033[K"+output.ResultLine(t, o)+"\n") },
		})
		after, _ := plan.FreeSpace(env.Home)
		fmt.Fprintln(stdout)
		output.Summary(stdout, outcomes, before, after)
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "prune: interrupted; the log in ~/Library/Logs/prune says what was done")
			return 1
		}
		for _, o := range outcomes {
			if o.Failure() {
				return 1
			}
		}
		return 0
	})
}

func hasActionable(p *plan.Plan) bool {
	for _, it := range p.Items {
		if it.Verdict != plan.Keep {
			return true
		}
	}
	return false
}

// finish prints the outcomes and turns them into an exit status.
func finish(outcomes []remove.Outcome, before, after int64, jsonOut bool, stdout, stderr io.Writer) int {
	if err := output.Results(stdout, outcomes, before, after, jsonOut); err != nil {
		fmt.Fprintln(stderr, "prune:", err)
		return 1
	}
	for _, o := range outcomes {
		if o.Failure() {
			return 1
		}
	}
	return 0
}

// act is trim and apply: one run at a time, a fresh scan, then removals.
func act(command string, positional []string, cfg *config.Config, env config.Env, jsonOut bool, stdout, stderr io.Writer) int {
	return locked(env, stderr, func(lock *os.File, log *runlog.Log) int {
		return actLocked(command, positional, cfg, env, jsonOut, lock, log, stdout, stderr)
	})
}

func actLocked(command string, positional []string, cfg *config.Config, env config.Env, jsonOut bool, lock *os.File, log *runlog.Log, stdout, stderr io.Writer) int {
	var err error
	ctx, stop := interruptible()
	defer stop()
	now := timeNow()
	p := plan.Build(ctx, cfg, plan.Options{Now: now, Home: env.Home})
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "prune: interrupted during the scan; nothing was removed")
		return 1
	}
	var items []plan.Item
	switch command {
	case "trim":
		for _, it := range p.Items {
			if it.Verdict == plan.Trim {
				items = append(items, it)
			}
		}
	case "apply":
		if items, err = chooseAsk(p.Items, positional); err != nil {
			fmt.Fprintln(stderr, "prune:", err)
			return 1
		}
	}

	before, _ := plan.FreeSpace(env.Home)
	outcomes := remove.Run(items, remove.Options{Ctx: ctx, Home: env.Home, Log: log, Lock: lock, Recheck: recheck(cfg, env)})
	after, _ := plan.FreeSpace(env.Home)
	code := finish(outcomes, before, after, jsonOut, stdout, stderr)
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "prune: interrupted")
		return 1
	}
	return code
}

// chooseAsk finds the Ask item that apply was given.
func chooseAsk(items []plan.Item, positional []string) ([]plan.Item, error) {
	rule := positional[0]
	path := ""
	if len(positional) == 2 {
		path = positional[1]
	}
	var found []plan.Item
	for _, it := range items {
		if it.Rule == rule && it.Verdict == plan.Ask && (path == "" || it.Path == path) {
			found = append(found, it)
		}
	}
	switch {
	case len(found) == 0:
		return nil, fmt.Errorf("a fresh scan lists no Ask item for [%s]", rule)
	case len(found) > 1:
		paths := make([]string, len(found))
		for i, it := range found {
			paths[i] = "  " + it.Path
		}
		return nil, fmt.Errorf("[%s] has %d Ask items; name one:\n%s", rule, len(found), strings.Join(paths, "\n"))
	}
	return found, nil
}

// recheck repeats the guard and running-process checks right before a removal.
func recheck(cfg *config.Config, env config.Env) func(plan.Item) string {
	g := guard.New(env.Home, cfg.Protect)
	words := map[string][]string{}
	for _, r := range cfg.Rules {
		words[r.Name] = r.UnlessRunning
	}
	return func(it plan.Item) string {
		if it.Path != "" {
			if reason := g.Refuse(it.Path); reason != "" {
				return reason
			}
		}
		return procs.Hold(words[it.Rule], procs.List)
	}
}

func environment() (config.Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return config.Env{}, err
	}
	tmp := strings.TrimRight(os.Getenv("TMPDIR"), "/")
	if tmp == "" {
		// launchd jobs may have no TMPDIR.
		if out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output(); err == nil {
			tmp = strings.TrimRight(strings.TrimSpace(string(out)), "/")
		}
	}
	return config.Env{Home: home, TempDir: tmp}, nil
}

// isTerminal asks the system, since a character device needn't be a terminal: /dev/null is one.
func isTerminal(w any) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(f.Fd())
}
