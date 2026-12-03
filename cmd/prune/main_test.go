package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/marekabaffy/prune/internal/config"
	"github.com/marekabaffy/prune/internal/picker"
	"github.com/marekabaffy/prune/internal/plan"
	"github.com/marekabaffy/prune/internal/remove"
	"github.com/marekabaffy/prune/internal/runlog"
)

func setup(t *testing.T, conf string) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	path := filepath.Join(home, "prune.toml")
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExitCodes(t *testing.T) {
	good := setup(t, "[d]\npath = \"~/x/*\"\ntrim = \"7d\"\n")
	cases := []struct {
		args []string
		want int
	}{
		{[]string{"-n", "--config", good, "--json"}, 0},
		{[]string{"plan", "--config", good}, 2},
		{[]string{"check", "--config", good}, 0},
		{[]string{"version"}, 0},
		{[]string{"help"}, 0},
		{[]string{"nonsense"}, 2},
		{[]string{"-n", "--bogus"}, 2},
		{[]string{"-n", "--config", filepath.Join(filepath.Dir(good), "missing.toml")}, 2},
	}
	for _, c := range cases {
		var out, errb bytes.Buffer
		if got := run(c.args, &out, &errb); got != c.want {
			t.Errorf("%v exit = %d, want %d (stderr %q)", c.args, got, c.want, errb.String())
		}
	}
}

func TestBadConfigStopsBeforeTheDisk(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/*\"\ntrim = \"7d\"\n")
	var out, errb bytes.Buffer
	if got := run([]string{"-n", "--config", path}, &out, &errb); got != 2 {
		t.Fatalf("exit = %d", got)
	}
	if out.Len() != 0 || !strings.Contains(errb.String(), "never removes") {
		t.Errorf("out %q err %q", out.String(), errb.String())
	}
}

func TestPlanThroughAPipeIsJSONLines(t *testing.T) {
	path := setup(t, "[tool]\nrun = [\"sh\", \"-c\", \"true\"]\ntrim = true\n")
	var out, errb bytes.Buffer
	if got := run([]string{"-n", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit = %d, %s", got, errb.String())
	}
	line := strings.TrimSpace(out.String())
	var rec map[string]any
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	if rec["v"] != float64(1) || rec["rule"] != "tool" || rec["verdict"] != "trim" {
		t.Errorf("%v", rec)
	}
}

func TestCheckValidates(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/x/*\"\ntrim = \"7d\"\nkeep = 2\ncost = \"c\"\n")
	var out, errb bytes.Buffer
	if got := run([]string{"check", "--config", path}, &out, &errb); got != 0 {
		t.Fatal(errb.String())
	}
	if !strings.Contains(out.String(), "1 rule, no errors") {
		t.Errorf("%s", out.String())
	}
}

// The test binary doubles as prune for the removal child.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__remove" {
		os.Exit(remove.Child(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// future makes everything created by a test count as old, since change times can't be set.
func future(t *testing.T) {
	t.Helper()
	timeNow = func() time.Time { return time.Now().Add(30 * 24 * time.Hour) }
	t.Cleanup(func() { timeNow = time.Now })
}

func mkfile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTrimRemovesAndLogs(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n\n[e]\npath = \"~/emu/*\"\nask = \"7d\"\n")
	home := filepath.Dir(path)
	mkfile(t, filepath.Join(home, "dd/old/x"))
	mkfile(t, filepath.Join(home, "emu/pixel/disk"))
	future(t)

	var out, errb bytes.Buffer
	if got := run([]string{"trim", "--dry-run", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("dry run exit %d: %s", got, errb.String())
	}
	if !strings.Contains(out.String(), `"verdict":"trim"`) {
		t.Errorf("dry run output: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "dd/old")); err != nil {
		t.Fatal("a dry run removed something")
	}

	out.Reset()
	if got := run([]string{"trim", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s %s", got, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), `"result":"removed"`) {
		t.Errorf("output: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "dd/old")); !os.IsNotExist(err) {
		t.Errorf("not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "emu/pixel")); err != nil {
		t.Errorf("trim touched an Ask item: %v", err)
	}

	recs, err := runlog.Read(filepath.Join(home, "Library/Logs/prune"))
	if err != nil || len(recs) != 2 || recs[0].Event != "start" || recs[1].Event != "removed" {
		t.Errorf("log: %+v %v", recs, err)
	}
}

func TestApplyRemovesOneAskItem(t *testing.T) {
	path := setup(t, "[e]\npath = \"~/emu/*\"\nask = \"7d\"\n")
	home := filepath.Dir(path)
	one, two := filepath.Join(home, "emu/one"), filepath.Join(home, "emu/two")
	mkfile(t, filepath.Join(one, "disk"))
	mkfile(t, filepath.Join(two, "disk"))
	future(t)

	var out, errb bytes.Buffer
	if got := run([]string{"apply", "e", "--config", path}, &out, &errb); got != 1 {
		t.Fatalf("two matches should need a path: exit %d", got)
	}
	if !strings.Contains(errb.String(), "name one") {
		t.Errorf("stderr: %s", errb.String())
	}
	out.Reset()
	if got := run([]string{"apply", "-n", "e", one, "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("preview exit %d: %s", got, errb.String())
	}
	if !strings.Contains(out.String(), one) || strings.Contains(out.String(), two) {
		t.Errorf("the preview should list just the chosen item: %s", out.String())
	}
	if _, err := os.Stat(one); err != nil {
		t.Fatal("the preview removed it")
	}
	if got := run([]string{"apply", "e", one, "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if _, err := os.Stat(one); !os.IsNotExist(err) {
		t.Error("the chosen item wasn't removed")
	}
	if _, err := os.Stat(two); err != nil {
		t.Error("removed the wrong item")
	}
	errb.Reset()
	if got := run([]string{"apply", "e", one, "--config", path}, &out, &errb); got != 1 {
		t.Fatalf("an item already gone should refuse: exit %d", got)
	}
	if got := run([]string{"apply", "nope", "--config", path}, &out, &errb); got != 1 {
		t.Fatalf("unknown rule: exit %d", got)
	}
}

func TestApplyDoesNotTouchTrimItems(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	target := filepath.Join(filepath.Dir(path), "dd/one")
	mkfile(t, filepath.Join(target, "x"))
	future(t)
	var out, errb bytes.Buffer
	if got := run([]string{"apply", "d", "--config", path}, &out, &errb); got != 1 {
		t.Fatalf("exit %d", got)
	}
	if _, err := os.Stat(target); err != nil {
		t.Error("apply removed a Trim item")
	}
}

func TestRefusesRoot(t *testing.T) {
	path := setup(t, "")
	geteuid = func() int { return 0 }
	t.Cleanup(func() { geteuid = os.Geteuid })
	var out, errb bytes.Buffer
	if got := run([]string{"trim", "--config", path}, &out, &errb); got != 2 || !strings.Contains(errb.String(), "root") {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
}

func TestSecondRunStops(t *testing.T) {
	path := setup(t, "")
	home := filepath.Dir(path)
	lock, err := remove.Lock(filepath.Join(home, "Library/Application Support/prune"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	var out, errb bytes.Buffer
	if got := run([]string{"trim", "--config", path}, &out, &errb); got != 1 || !strings.Contains(errb.String(), "another prune run") {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
}

func TestNoLogMeansNoRemoval(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	home := filepath.Dir(path)
	mkfile(t, filepath.Join(home, "dd/one/x"))
	// A file where the log folder should go.
	if err := os.MkdirAll(filepath.Join(home, "Library/Logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Library/Logs/prune"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	future(t)
	var out, errb bytes.Buffer
	if got := run([]string{"trim", "--config", path}, &out, &errb); got != 1 || !strings.Contains(errb.String(), "removing nothing") {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "dd/one")); err != nil {
		t.Error("removed something without a log")
	}
}

func TestTrimRunsCommandsAndDryRunDoesNot(t *testing.T) {
	path := setup(t, "")
	home := filepath.Dir(path)
	marker := filepath.Join(home, "ran")
	conf := "[c]\nrun = [\"touch\", \"" + marker + "\"]\ntrim = true\n"
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if got := run([]string{"trim", "--dry-run", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if !strings.Contains(out.String(), `"verdict":"trim"`) {
		t.Errorf("%s", out.String())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a dry run ran the command")
	}
	out.Reset()
	if got := run([]string{"-n", "--json", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the preview ran the command")
	}
	out.Reset()
	if got := run([]string{"trim", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s %s", got, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), `"result":"ran"`) {
		t.Errorf("%s", out.String())
	}
	if _, err := os.Stat(marker); err != nil {
		t.Error("the command didn't run")
	}
}

func TestApplyRunsAnAskCommandAndTrimDoesNot(t *testing.T) {
	path := setup(t, "")
	home := filepath.Dir(path)
	marker := filepath.Join(home, "ran")
	conf := "[c]\nrun = [\"touch\", \"" + marker + "\"]\nask = true\n"
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if got := run([]string{"trim", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("trim ran an Ask command")
	}
	if got := run([]string{"apply", "c", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if _, err := os.Stat(marker); err != nil {
		t.Error("apply didn't run the command")
	}
}

func TestFailedCommandFailsTheRun(t *testing.T) {
	path := setup(t, "[c]\nrun = [\"sh\", \"-c\", \"echo nope; exit 3\"]\ntrim = true\n")
	var out, errb bytes.Buffer
	if got := run([]string{"trim", "--config", path}, &out, &errb); got != 1 {
		t.Fatalf("exit %d", got)
	}
	if !strings.Contains(out.String(), "status 3: nope") {
		t.Errorf("%s", out.String())
	}
}

func TestMissingToolIsKeptNotFailed(t *testing.T) {
	path := setup(t, "[c]\nrun = [\"prune-no-such-tool\"]\ntrim = true\n")
	var out, errb bytes.Buffer
	if got := run([]string{"trim", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if strings.Contains(out.String(), "prune-no-such-tool") {
		t.Errorf("a tool that isn't installed shouldn't be attempted: %s", out.String())
	}
}

func TestBarePruneThroughAPipeIsThePlan(t *testing.T) {
	path := setup(t, "[tool]\nrun = [\"sh\", \"-c\", \"true\"]\ntrim = true\n")
	pickRun = func(picker.Config) (picker.Result, error) {
		t.Fatal("opened the list without a terminal")
		return picker.Result{}, nil
	}
	t.Cleanup(func() { pickRun = picker.Run })
	var out, errb bytes.Buffer
	if got := run([]string{"--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if !strings.Contains(out.String(), `"verdict":"trim"`) {
		t.Errorf("%s", out.String())
	}
}

func cfgFor(t *testing.T, path string, home string) *config.Config {
	t.Helper()
	cfg, err := config.Load(path, config.Env{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// fakeSession stands in for the terminal: it scans and chooses with choose.
func fakeSession(t *testing.T, choose func([]plan.Item) []plan.Item) {
	t.Helper()
	pickRun = func(c picker.Config) (picker.Result, error) {
		p := c.Scan(context.Background(), func(string, int, int) {})
		var listed []plan.Item
		for _, it := range p.Items {
			if it.Verdict != plan.Keep {
				listed = append(listed, it)
			}
		}
		return picker.Result{Plan: p, Chosen: choose(listed)}, nil
	}
	t.Cleanup(func() { pickRun = picker.Run })
}

func TestPickRemovesWhatWasChosenAndNoLockWhileChoosing(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n\n[e]\npath = \"~/emu/*\"\nask = \"7d\"\n")
	home := filepath.Dir(path)
	mkfile(t, filepath.Join(home, "dd/old/x"))
	mkfile(t, filepath.Join(home, "emu/pixel/disk"))
	future(t)
	cfg := cfgFor(t, path, home)
	env := config.Env{Home: home}
	listed := 0
	fakeSession(t, func(items []plan.Item) []plan.Item {
		listed = len(items)
		l, err := remove.Lock(stateDir(env)) // a list left open must not hold the run lock
		if err != nil {
			t.Fatalf("the list holds the lock: %v", err)
		}
		l.Close()
		var chosen []plan.Item
		for _, it := range items {
			if it.Rule == "e" {
				chosen = append(chosen, it)
			}
		}
		return chosen
	})
	var out, errb bytes.Buffer
	if got := pick(cfg, env, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s %s", got, out.String(), errb.String())
	}
	if listed != 2 {
		t.Errorf("listed %d", listed)
	}
	if _, err := os.Stat(filepath.Join(home, "emu/pixel")); !os.IsNotExist(err) {
		t.Errorf("the chosen item is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "dd/old")); err != nil {
		t.Error("removed something that wasn't chosen")
	}
	if !strings.Contains(out.String(), "Removed 1 folder") {
		t.Errorf("%s", out.String())
	}
}

func TestPickQuitChangesNothing(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	home := filepath.Dir(path)
	target := filepath.Join(home, "dd/old")
	mkfile(t, filepath.Join(target, "x"))
	future(t)
	fakeSession(t, func([]plan.Item) []plan.Item { return nil })
	var out, errb bytes.Buffer
	if got := pick(cfgFor(t, path, home), config.Env{Home: home}, &out, &errb); got != 0 {
		t.Fatalf("exit %d", got)
	}
	if _, err := os.Stat(target); err != nil {
		t.Error("removed something after quitting")
	}
	if !strings.Contains(out.String(), "Nothing changed") {
		t.Errorf("%s", out.String())
	}
}

func TestPickWithNothingToClean(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	home := filepath.Dir(path)
	mkfile(t, filepath.Join(home, "dd/new/x")) // not old: real time here
	fakeSession(t, func([]plan.Item) []plan.Item { return nil })
	var out, errb bytes.Buffer
	if got := pick(cfgFor(t, path, home), config.Env{Home: home}, &out, &errb); got != 0 {
		t.Fatalf("exit %d", got)
	}
	if !strings.Contains(out.String(), "Nothing to clean") {
		t.Errorf("%s", out.String())
	}
}

func TestPickRefusesRoot(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	home := filepath.Dir(path)
	geteuid = func() int { return 0 }
	t.Cleanup(func() { geteuid = os.Geteuid })
	pickRun = func(picker.Config) (picker.Result, error) {
		t.Fatal("started as root")
		return picker.Result{}, nil
	}
	t.Cleanup(func() { pickRun = picker.Run })
	var out, errb bytes.Buffer
	if got := pick(cfgFor(t, path, home), config.Env{Home: home}, &out, &errb); got != 2 || !strings.Contains(errb.String(), "root") {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
}

func TestPickReportsALockHeldElsewhere(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	home := filepath.Dir(path)
	mkfile(t, filepath.Join(home, "dd/old/x"))
	future(t)
	held, err := remove.Lock(filepath.Join(home, "Library/Application Support/prune"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	fakeSession(t, func(items []plan.Item) []plan.Item { return items })
	var out, errb bytes.Buffer
	if got := pick(cfgFor(t, path, home), config.Env{Home: home}, &out, &errb); got != 1 || !strings.Contains(errb.String(), "another prune run") {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "dd/old")); err != nil {
		t.Error("removed something without the lock")
	}
}

func TestFlagsMayComeBeforeTheCommand(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	mkfile(t, filepath.Join(filepath.Dir(path), "dd/old/x"))
	future(t)
	for _, args := range [][]string{
		{"--json", "--config", path, "trim", "-n"},
		{"--config", path, "-n", "trim", "--json"},
		{"-n", "--config", path, "trim"},
	} {
		var out, errb bytes.Buffer
		if got := run(args, &out, &errb); got != 0 || !strings.Contains(out.String(), `"rule":"d"`) {
			t.Errorf("%v: exit %d out %q err %q", args, got, out.String(), errb.String())
		}
	}
	var out, errb bytes.Buffer
	if got := run([]string{"--config", path, "apply", "a", "b", "extra"}, &out, &errb); got != 2 {
		t.Errorf("an extra word: exit %d", got)
	}
}

func TestStandardFlags(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}} {
		var out, errb bytes.Buffer
		if got := run(args, &out, &errb); got != 0 || !strings.Contains(out.String(), "Usage:") || errb.Len() != 0 {
			t.Errorf("%v: exit %d out %q err %q", args, got, out.String(), errb.String())
		}
	}
	for _, args := range [][]string{{"--version"}, {"version"}} {
		var out, errb bytes.Buffer
		if got := run(args, &out, &errb); got != 0 || !strings.HasPrefix(out.String(), "prune ") {
			t.Errorf("%v: exit %d out %q", args, got, out.String())
		}
	}
}

func TestUnknownFlagIsOneLineAndAPointer(t *testing.T) {
	var out, errb bytes.Buffer
	if got := run([]string{"--bogus"}, &out, &errb); got != 2 {
		t.Fatalf("exit %d", got)
	}
	if out.Len() != 0 || strings.Contains(errb.String(), "Usage:") || !strings.Contains(errb.String(), "prune --help") {
		t.Errorf("out %q err %q", out.String(), errb.String())
	}
}

func TestDashNIsDryRun(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	target := filepath.Join(filepath.Dir(path), "dd/old")
	mkfile(t, filepath.Join(target, "x"))
	future(t)
	var out, errb bytes.Buffer
	if got := run([]string{"trim", "-n", "--config", path}, &out, &errb); got != 0 {
		t.Fatalf("exit %d: %s", got, errb.String())
	}
	if _, err := os.Stat(target); err != nil {
		t.Error("-n removed something")
	}
}

// A real SIGTERM, as launchd sends: the command is stopped, the result is printed and logged,
// and the run fails. The signal goes out only once the command has started, which is after
// prune began listening for it.
func TestSigtermStopsTheCommandAndReportsIt(t *testing.T) {
	path := setup(t, "")
	home := filepath.Dir(path)
	marker := filepath.Join(home, "started")
	conf := "[c]\nrun = [\"sh\", \"-c\", \"touch " + marker + "; sleep 60\"]\ntrim = true\n\n[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n"
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	mkfile(t, filepath.Join(home, "dd/old/x"))
	future(t)
	// The test listens too, so the signal can't end the test run however the timing falls.
	own := make(chan os.Signal, 1)
	signal.Notify(own, syscall.SIGTERM)
	t.Cleanup(func() { signal.Stop(own) })
	returned := make(chan struct{})
	go func() {
		for {
			select {
			case <-returned:
				return
			case <-time.After(10 * time.Millisecond):
			}
			if _, err := os.Stat(marker); err == nil {
				syscall.Kill(os.Getpid(), syscall.SIGTERM)
				return
			}
		}
	}()
	var out, errb bytes.Buffer
	start := time.Now()
	got := run([]string{"trim", "--config", path}, &out, &errb)
	close(returned)
	if got != 1 || time.Since(start) > 20*time.Second {
		t.Fatalf("exit %d after %v: %s", got, time.Since(start), errb.String())
	}
	if !strings.Contains(out.String(), "interrupted and stopped") || !strings.Contains(errb.String(), "interrupted") {
		t.Errorf("stdout %q, stderr %q", out.String(), errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "dd/old")); err != nil {
		t.Error("the folder after the interrupted command was removed")
	}
	logged, _ := filepath.Glob(filepath.Join(home, "Library/Logs/prune/*.jsonl"))
	raw, _ := os.ReadFile(logged[0])
	if !strings.Contains(string(raw), `"event":"failed"`) {
		t.Errorf("the log has no result for the command: %s", raw)
	}
}

// asTerminal opens a pseudo-terminal, makes it prune's input, and returns it to use as output.
func asTerminal(t *testing.T) *os.File {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { master.Close() })
	fd := int(master.Fd())
	if err := unix.IoctlSetInt(fd, unix.TIOCPTYGRANT, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetInt(fd, unix.TIOCPTYUNLK, 0); err != nil {
		t.Fatal(err)
	}
	var name [128]byte
	//lint:ignore SA1019 x/sys has no wrapper for the ioctl that names a pseudo-terminal on macOS
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); errno != 0 {
		t.Fatal(errno)
	}
	tty, err := os.OpenFile(unix.ByteSliceToString(name[:]), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tty.Close() })
	go io.Copy(io.Discard, master) // so a write to the terminal never waits for a reader
	stdin = tty
	t.Cleanup(func() { stdin = os.Stdin })
	return tty
}

func TestOnlyARealTerminalCountsAsOne(t *testing.T) {
	if tty := asTerminal(t); !isTerminal(tty) {
		t.Error("a pseudo-terminal should count")
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	file, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for name, w := range map[string]any{"/dev/null": null, "a file": file, "a buffer": &bytes.Buffer{}} {
		if isTerminal(w) {
			t.Errorf("%s counted as a terminal", name)
		}
	}
}

// Output sent to /dev/null isn't a terminal, so plain prune prints the plan as JSON and never
// opens the list.
func TestOutputToDevNullDoesNotOpenTheList(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	opened := 0
	fakeSession(t, func(items []plan.Item) []plan.Item { opened++; return nil })
	asTerminal(t) // input is a terminal; only the output isn't
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	var errb bytes.Buffer
	if got := run([]string{"--config", path}, null, &errb); got != 0 || opened != 0 {
		t.Errorf("exit %d, list opened %d times: %s", got, opened, errb.String())
	}
}

// The list removes what you confirm, so a dry run must never open it.
func TestBareDryRunInATerminalPrintsThePlanNotTheList(t *testing.T) {
	path := setup(t, "[d]\npath = \"~/dd/*\"\ntrim = \"7d\"\n")
	old := filepath.Join(filepath.Dir(path), "dd/old")
	mkfile(t, filepath.Join(old, "x"))
	future(t)
	opened := 0
	fakeSession(t, func(items []plan.Item) []plan.Item { opened++; return items })
	tty := asTerminal(t)
	for _, args := range [][]string{{"-n", "--config", path}, {"--dry-run", "--config", path}} {
		var errb bytes.Buffer
		if got := run(args, tty, &errb); got != 0 || opened != 0 {
			t.Fatalf("%v: exit %d, list opened %d times: %s", args, got, opened, errb.String())
		}
		if _, err := os.Stat(old); err != nil {
			t.Fatalf("%v removed the folder", args)
		}
	}
	// Without the flag the same setup does open the list, so the check above means something.
	var errb bytes.Buffer
	if got := run([]string{"--config", path}, tty, &errb); got != 0 || opened != 1 {
		t.Fatalf("exit %d, list opened %d times: %s", got, opened, errb.String())
	}
}
