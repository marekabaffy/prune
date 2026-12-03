package remove

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/marekabaffy/prune/internal/evidence"
	"github.com/marekabaffy/prune/internal/plan"
	"github.com/marekabaffy/prune/internal/runlog"
)

// The test binary doubles as the removal child, so these tests delete through a real child
// process on a real volume.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "__remove" {
		os.Exit(Child(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "__sleep" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type bench struct {
	dir    string
	log    *runlog.Log
	logDir string
}

func newBench(t *testing.T) *bench {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(dir, "_logs")
	l, err := runlog.Open(logDir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return &bench{dir: dir, log: l, logDir: logDir}
}

func (b *bench) file(t *testing.T, rel string) string {
	t.Helper()
	p := filepath.Join(b.dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// item judges a folder exactly as the plan would, with a cutoff an hour ahead so that files
// just created count as old.
func (b *bench) item(t *testing.T, rel string) plan.Item {
	t.Helper()
	path := filepath.Join(b.dir, rel)
	cutoff := time.Now().Add(time.Hour)
	res := evidence.Scan(t.Context(), path, cutoff)
	if !res.Complete {
		t.Fatalf("%s isn't old: %+v", rel, res)
	}
	return plan.Item{Rule: "r", Path: path, Verdict: plan.Trim, Self: res.Self, Parent: res.Parent, Cutoff: cutoff, Newest: res.Newest, Size: res.Size}
}

func (b *bench) run(t *testing.T, items []plan.Item, mod ...func(*Options)) []Outcome {
	t.Helper()
	o := Options{Log: b.log}
	for _, m := range mod {
		m(&o)
	}
	return Run(items, o)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestRemovesAnOldFolder(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/proj/Build/deep/a.o")
	it := b.item(t, "dd/proj")
	out := b.run(t, []plan.Item{it})
	if out[0].Result != Removed {
		t.Fatalf("%+v", out[0])
	}
	if exists(it.Path) {
		t.Error("still there")
	}
	if !exists(filepath.Dir(it.Path)) {
		t.Error("removed the folder above it too")
	}
	recs, err := runlog.Read(b.logDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Event != "start" || recs[1].Event != Removed || recs[1].Path != it.Path {
		t.Errorf("log = %+v", recs)
	}
}

func TestWriteSinceTheScanKeepsIt(t *testing.T) {
	b := newBench(t)
	f := b.file(t, "dd/proj/deep/a.o")
	it := b.item(t, "dd/proj")
	newer := it.Cutoff.Add(time.Hour)
	if err := os.Chtimes(f, newer, newer); err != nil {
		t.Fatal(err)
	}
	out := b.run(t, []plan.Item{it})
	if out[0].Result != Kept || !strings.Contains(out[0].Reason, "changed since the scan") {
		t.Fatalf("%+v", out[0])
	}
	if !exists(f) {
		t.Error("removed a folder written to since the scan")
	}
}

func TestReplacedFolderIsKept(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/proj/a.o")
	it := b.item(t, "dd/proj")
	if err := os.Rename(it.Path, it.Path+"-moved"); err != nil {
		t.Fatal(err)
	}
	f := b.file(t, "dd/proj/new.o")
	out := b.run(t, []plan.Item{it})
	if out[0].Result != Kept || !strings.Contains(out[0].Reason, "no longer the folder") {
		t.Fatalf("%+v", out[0])
	}
	if !exists(f) {
		t.Error("removed a different folder with the same name")
	}
}

func TestFolderSwappedForALinkIsNotFollowed(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/proj/a.o")
	precious := b.file(t, "precious/keep.txt")
	it := b.item(t, "dd/proj")
	if err := os.RemoveAll(it.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(precious), it.Path); err != nil {
		t.Fatal(err)
	}
	out := b.run(t, []plan.Item{it})
	if out[0].Result != Kept {
		t.Fatalf("%+v", out[0])
	}
	if !exists(precious) {
		t.Fatal("followed a link and deleted what it pointed at")
	}
}

func TestParentSwappedForALinkIsRefused(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/proj/a.o")
	precious := b.file(t, "elsewhere/proj/keep.txt")
	it := b.item(t, "dd/proj")
	dd := filepath.Dir(it.Path)
	if err := os.Rename(dd, dd+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(b.dir, "elsewhere"), dd); err != nil {
		t.Fatal(err)
	}
	out := b.run(t, []plan.Item{it})
	if out[0].Result != Kept || !strings.Contains(out[0].Reason, "folder above") {
		t.Fatalf("%+v", out[0])
	}
	if !exists(precious) {
		t.Fatal("deleted through a swapped parent")
	}
}

func TestLinkInsideIsRemovedNotFollowed(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/proj/a.o")
	precious := b.file(t, "precious/keep.txt")
	link := filepath.Join(b.dir, "dd/proj/link-to-precious")
	if err := os.Symlink(filepath.Dir(precious), link); err != nil {
		t.Fatal(err)
	}
	it := b.item(t, "dd/proj")
	out := b.run(t, []plan.Item{it})
	if out[0].Result != Removed {
		t.Fatalf("%+v", out[0])
	}
	if !exists(precious) {
		t.Fatal("followed a link inside the folder")
	}
}

func TestReadOnlyFolderSinceTheScanIsKept(t *testing.T) {
	b := newBench(t)
	f := b.file(t, "dd/proj/sub/a.o")
	it := b.item(t, "dd/proj")
	sub := filepath.Dir(f)
	if err := os.Chmod(sub, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sub, 0o755) })
	out := b.run(t, []plan.Item{it})
	if out[0].Result != Kept || !strings.Contains(out[0].Reason, "read-only") {
		t.Fatalf("%+v", out[0])
	}
	if !exists(f) {
		t.Error("partly removed")
	}
}

func TestRecheckRefusalStartsNoChild(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/proj/a.o")
	it := b.item(t, "dd/proj")
	started := false
	out := b.run(t, []plan.Item{it}, func(o *Options) {
		o.Recheck = func(plan.Item) string { return "xcodebuild is running" }
		o.Command = func([]string) *exec.Cmd { started = true; return exec.Command("/usr/bin/true") }
	})
	if out[0].Result != Kept || out[0].Reason != "xcodebuild is running" || started || !exists(it.Path) {
		t.Fatalf("%+v started=%v", out[0], started)
	}
	if recs, _ := runlog.Read(b.logDir); len(recs) != 0 {
		t.Errorf("logged a removal that never started: %+v", recs)
	}
}

func sleeper(t *testing.T) func([]string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return func([]string) *exec.Cmd { return exec.Command(exe, "__sleep") }
}

func TestChildThatWontDieIsLeftBehindAndKeepsTheLock(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	b.file(t, "dd/b/x")
	first, second := b.item(t, "dd/a"), b.item(t, "dd/b")
	lockDir := filepath.Join(b.dir, "_lock")
	lock, err := Lock(lockDir)
	if err != nil {
		t.Fatal(err)
	}
	var stuck *os.Process
	calls := 0
	realCmd := sleeper(t)
	out := b.run(t, []plan.Item{first, second}, func(o *Options) {
		o.Lock = lock
		o.Limit = 1500 * time.Millisecond
		o.KillGrace = 100 * time.Millisecond
		o.Kill = func(p *os.Process) error { stuck = p; return nil } // a kill that doesn't land
		o.Command = func(a []string) *exec.Cmd { calls++; return realCmd(a) }
	})
	t.Cleanup(func() {
		if stuck != nil {
			stuck.Kill()
		}
	})
	if out[0].Result != Stuck || !strings.Contains(out[0].Reason, "restart") {
		t.Fatalf("%+v", out[0])
	}
	if !out[0].Failure() {
		t.Error("a stuck removal must fail the command")
	}
	if out[1].Result != Skipped {
		t.Errorf("the run should stop after a stuck removal: %+v", out[1])
	}
	lock.Close() // the run ends; the child still holds the lock
	if again, err := Lock(lockDir); !errors.Is(err, ErrHeld) {
		if again != nil {
			again.Close()
		}
		t.Fatalf("the next run should see the stuck child: %v", err)
	}
	stuck.Kill()
	stuck.Wait()
	stuck = nil
	again, err := Lock(lockDir)
	if err != nil {
		t.Fatalf("lock should free once the child is gone: %v", err)
	}
	again.Close()
}

func TestKilledChildFails(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	it := b.item(t, "dd/a")
	out := b.run(t, []plan.Item{it}, func(o *Options) {
		o.Limit = 200 * time.Millisecond
		o.Command = sleeper(t)
	})
	if out[0].Result != Failed || !out[0].Failure() {
		t.Fatalf("%+v", out[0])
	}
}

func TestLockIsExclusive(t *testing.T) {
	dir := t.TempDir()
	a, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := Lock(dir); !errors.Is(err, ErrHeld) {
		t.Fatalf("second lock: %v", err)
	}
}

// captureStdout runs f with os.Stdout going to a file, and returns what it printed.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	tmp, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = tmp
	f()
	os.Stdout = saved
	tmp.Close()
	b, err := os.ReadFile(tmp.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestChildRefusesBadArguments(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "bad arguments"},
		{[]string{"/tmp", "x"}, "bad arguments"},
		{[]string{"/tmp", "x", "not", "a", "number", "4", "5", "6"}, "bad arguments"},
		{[]string{"/tmp", "..", "1", "2", "3", "4", "5", "6"}, "bad folder name"},
		{[]string{"/tmp", ".", "1", "2", "3", "4", "5", "6"}, "bad folder name"},
		{[]string{"/tmp", "a/b", "1", "2", "3", "4", "5", "6"}, "bad folder name"},
		{[]string{"/tmp", "", "1", "2", "3", "4", "5", "6"}, "bad folder name"},
	} {
		var code int
		out := captureStdout(t, func() { code = Child(c.args) })
		if code != exitUnchanged || !strings.Contains(out, c.want) {
			t.Errorf("Child(%v) = %d, %q; want %q", c.args, code, out, c.want)
		}
	}
}

// remove runs the child's logic in this process, so the hooks can act at exact moments.
func remove(t *testing.T, it plan.Item) (int, string) {
	t.Helper()
	return removeTree(t.Context(), filepath.Dir(it.Path), filepath.Base(it.Path), it.Self, it.Parent, it.Cutoff)
}

func hook(t *testing.T, target *func(), f func()) {
	t.Helper()
	*target = f
	t.Cleanup(func() { *target = nil })
}

func TestFolderSwappedAfterTheScanSurvives(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/proj/a.o")
	it := b.item(t, "dd/proj")
	var precious string
	hook(t, &testAfterScan, func() {
		if err := os.Rename(it.Path, it.Path+"-moved"); err != nil {
			t.Fatal(err)
		}
		precious = b.file(t, "dd/proj/precious.txt")
	})
	code, msg := remove(t, it)
	if code != exitUnchanged || !strings.Contains(msg, "no longer the folder") {
		t.Fatalf("%d %q", code, msg)
	}
	if !exists(precious) {
		t.Fatal("deleted a folder swapped in after the scan")
	}
	if !exists(it.Path + "-moved/a.o") {
		t.Error("touched the folder that was moved away")
	}
}

func TestDecoySwappedDuringTheScanIsNotWhatGetsJudged(t *testing.T) {
	b := newBench(t)
	recent := b.file(t, "dd/proj/deep/recent.txt")
	it := b.item(t, "dd/proj")
	newer := it.Cutoff.Add(time.Hour)
	if err := os.Chtimes(recent, newer, newer); err != nil {
		t.Fatal(err)
	}
	hook(t, &testAfterOpen, func() {
		// Move the real folder's parent away and put an old-looking decoy at the path.
		dd := filepath.Dir(it.Path)
		if err := os.Rename(dd, dd+"-real"); err != nil {
			t.Fatal(err)
		}
		b.file(t, "dd/proj/decoy.txt")
	})
	code, msg := remove(t, it)
	if code != exitUnchanged || !strings.Contains(msg, "no longer the folder") {
		t.Fatalf("%d %q", code, msg)
	}
	if !exists(filepath.Join(b.dir, "dd-real/proj/deep/recent.txt")) {
		t.Fatal("deleted a folder with recent contents after judging a decoy")
	}
}

type failingLog struct {
	calls, failFrom int
}

func (l *failingLog) Write(runlog.Record) error {
	l.calls++
	if l.calls >= l.failFrom {
		return errors.New("disk full")
	}
	return nil
}

func TestCantWriteStartRecordRemovesNothing(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	b.file(t, "dd/b/x")
	a, c := b.item(t, "dd/a"), b.item(t, "dd/b")
	out := Run([]plan.Item{a, c}, Options{Log: &failingLog{failFrom: 1}})
	for _, o := range out {
		if o.Result != Failed || !o.Failure() || !exists(o.Item.Path) {
			t.Errorf("%+v", o)
		}
	}
}

func TestCantWriteResultStopsTheRun(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	b.file(t, "dd/b/x")
	a, c := b.item(t, "dd/a"), b.item(t, "dd/b")
	out := Run([]plan.Item{a, c}, Options{Log: &failingLog{failFrom: 2}})
	if out[0].Result != Removed || !out[0].LogFailed || !out[0].Failure() {
		t.Errorf("first: %+v", out[0])
	}
	if out[1].Result != Failed || !exists(out[1].Item.Path) {
		t.Errorf("second: %+v", out[1])
	}
}

type flakyLog struct{ calls, failOn int }

func (l *flakyLog) Write(runlog.Record) error {
	l.calls++
	if l.calls == l.failOn {
		return errors.New("disk briefly full")
	}
	return nil
}

func TestOneFailedLogWriteStopsTheRunEvenIfTheLogRecovers(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	b.file(t, "dd/b/x")
	a, c := b.item(t, "dd/a"), b.item(t, "dd/b")
	out := Run([]plan.Item{a, c}, Options{Log: &flakyLog{failOn: 2}})
	if out[0].Result != Removed || !out[0].LogFailed {
		t.Errorf("first: %+v", out[0])
	}
	if out[1].Result != Failed || !strings.Contains(out[1].Reason, "removing nothing more") || !exists(out[1].Item.Path) {
		t.Errorf("second: %+v", out[1])
	}
}

func TestFreeProbeThatHangsDoesNotHangTheRun(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	it := b.item(t, "dd/a")
	saved := freeProbeLimit
	freeProbeLimit = 50 * time.Millisecond
	t.Cleanup(func() { freeProbeLimit = saved })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	start := time.Now()
	out := b.run(t, []plan.Item{it}, func(o *Options) {
		o.FreeOn = func(string) (int64, error) { <-release; return 0, nil }
	})
	if out[0].Result != Removed || time.Since(start) > 10*time.Second {
		t.Fatalf("%+v after %v", out[0], time.Since(start))
	}
}

func TestAStoppedRemovalSaysWhereALeftoverWouldBe(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	it := b.item(t, "dd/a")
	out := b.run(t, []plan.Item{it}, func(o *Options) {
		o.Limit = 200 * time.Millisecond
		o.Command = sleeper(t)
	})
	tomb := filepath.Join(filepath.Dir(it.Path), Tombstone(it.Self))
	if out[0].Result != Failed || !strings.Contains(out[0].Reason, tomb) || !exists(it.Path) {
		t.Fatalf("%+v", out[0])
	}
}

func TestRemovalCutShortLeavesATombstoneAndSaysWhere(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/proj/aaa.o")
	stuck := b.file(t, "dd/proj/sub/x.o")
	it := b.item(t, "dd/proj")
	tomb := filepath.Join(filepath.Dir(it.Path), Tombstone(it.Self))
	hook(t, &testAfterScan, func() {
		// Made read-only after the check, so the deletion fails partway.
		if err := os.Chmod(filepath.Dir(stuck), 0o555); err != nil {
			t.Fatal(err)
		}
	})
	t.Cleanup(func() { os.Chmod(filepath.Join(tomb, "sub"), 0o755) })
	code, msg := remove(t, it)
	if code != exitLeftover || !strings.Contains(msg, tomb) || !strings.Contains(msg, "by hand") {
		t.Fatalf("%d %q", code, msg)
	}
	if exists(it.Path) || !exists(tomb) {
		t.Fatal("the folder should be out of the way under its tombstone name")
	}
}

func TestUnwritableParentRemovesNothing(t *testing.T) {
	b := newBench(t)
	f := b.file(t, "dd/proj/a.o")
	it := b.item(t, "dd/proj")
	dd := filepath.Dir(it.Path)
	if err := os.Chmod(dd, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dd, 0o755) })
	code, msg := remove(t, it)
	if code != exitUnchanged || !strings.Contains(msg, "folder above") || !exists(f) {
		t.Fatalf("%d %q", code, msg)
	}
}

func TestLockedFileRemovesNothing(t *testing.T) {
	b := newBench(t)
	sibling := b.file(t, "dd/proj/aaa.o")
	locked := b.file(t, "dd/proj/zzz-locked.o")
	it := b.item(t, "dd/proj")
	const uchg = 0x2
	if err := syscall.Chflags(locked, uchg); err != nil {
		t.Skipf("can't set flags here: %v", err)
	}
	t.Cleanup(func() { syscall.Chflags(locked, 0) })
	code, msg := remove(t, it)
	if code != exitUnchanged || !strings.Contains(msg, "locked") {
		t.Fatalf("%d %q", code, msg)
	}
	if !exists(sibling) || !exists(locked) {
		t.Fatal("removed part of a folder it could have known it couldn't finish")
	}
}

func TestVeryDeepTree(t *testing.T) {
	b := newBench(t)
	rel := "dd/proj"
	for i := 0; i < 150; i++ {
		rel += "/d"
	}
	b.file(t, rel+"/leaf")
	it := b.item(t, "dd/proj")
	if code, msg := remove(t, it); code != exitRemoved {
		t.Fatalf("%d %q", code, msg)
	}
	if exists(it.Path) {
		t.Error("still there")
	}
}

func BenchmarkRemoveTree(b *testing.B) {
	dir, err := filepath.EvalSymlinks(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		b.StopTimer()
		target := filepath.Join(dir, "t")
		for i := 0; i < 200; i++ {
			sub := filepath.Join(target, "d"+strconv.Itoa(i))
			if err := os.MkdirAll(sub, 0o755); err != nil {
				b.Fatal(err)
			}
			for j := 0; j < 100; j++ {
				if err := os.WriteFile(filepath.Join(sub, strconv.Itoa(j)), nil, 0o644); err != nil {
					b.Fatal(err)
				}
			}
		}
		cutoff := time.Now().Add(time.Hour)
		res := evidence.Scan(context.Background(), target, cutoff)
		b.StartTimer()
		if code, msg := removeTree(context.Background(), dir, "t", res.Self, res.Parent, cutoff); code != exitRemoved {
			b.Fatal(code, msg)
		}
	}
}

func command(name string, verdict string, argv ...string) plan.Item {
	return plan.Item{Rule: name, Run: argv, Verdict: verdict}
}

func TestCommandRuns(t *testing.T) {
	b := newBench(t)
	marker := filepath.Join(b.dir, "ran")
	out := b.run(t, []plan.Item{command("c", plan.Trim, "touch", marker)})
	if out[0].Result != Ran || out[0].Failure() || !exists(marker) {
		t.Fatalf("%+v", out[0])
	}
	recs, err := runlog.Read(b.logDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Event != "start" || recs[1].Event != Ran || len(recs[1].Run) != 2 {
		t.Errorf("log = %+v", recs)
	}
}

func TestFailedCommandReportsItsLastLine(t *testing.T) {
	b := newBench(t)
	out := b.run(t, []plan.Item{command("c", plan.Trim, "sh", "-c", "echo first; echo the reason; exit 4")})
	if out[0].Result != Failed || !out[0].Failure() || !strings.Contains(out[0].Reason, "status 4: the reason") {
		t.Fatalf("%+v", out[0])
	}
}

func TestCommandEndedByASignalSaysSo(t *testing.T) {
	b := newBench(t)
	out := b.run(t, []plan.Item{command("c", plan.Trim, "sh", "-c", "kill -9 $$")})
	if out[0].Result != Failed || out[0].Reason != "ended by signal: killed" {
		t.Fatalf("%+v", out[0])
	}
}

func TestCommandRunsFromHomeWithTheEnvironment(t *testing.T) {
	b := newBench(t)
	where := filepath.Join(b.dir, "where")
	t.Setenv("PRUNE_TEST_VALUE", "kept")
	out := b.run(t, []plan.Item{command("c", plan.Trim, "sh", "-c", `echo "$PWD $PRUNE_TEST_VALUE" > `+where)},
		func(o *Options) { o.Home = b.dir })
	if out[0].Result != Ran {
		t.Fatalf("%+v", out[0])
	}
	got, err := os.ReadFile(where)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != b.dir+" kept" {
		t.Errorf("%q", got)
	}
}

func TestCommandDoesNotGetTheLock(t *testing.T) {
	b := newBench(t)
	lock, err := Lock(filepath.Join(b.dir, "_lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	// Exits 7 if file descriptor 3 (where a child would inherit the lock) is open.
	out := b.run(t, []plan.Item{command("c", plan.Trim, "sh", "-c", "if : 2>/dev/null <&3; then exit 7; fi")},
		func(o *Options) { o.Lock = lock })
	if out[0].Result != Ran {
		t.Fatalf("%+v", out[0])
	}
}

func TestCommandThatRunsTooLongIsStoppedWithItsChildren(t *testing.T) {
	b := newBench(t)
	pidFile := filepath.Join(b.dir, "pid")
	out := b.run(t, []plan.Item{command("c", plan.Trim, "sh", "-c", "sleep 60 & echo $! > "+pidFile+"; wait")},
		func(o *Options) { o.Limit = 500 * time.Millisecond })
	if out[0].Result != Failed || !strings.Contains(out[0].Reason, "ran out of time") {
		t.Fatalf("%+v", out[0])
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	t.Error("the command's child outlived it")
}

func TestCommandThatWontDieIsReportedStuck(t *testing.T) {
	b := newBench(t)
	var left *os.Process
	out := b.run(t, []plan.Item{command("c", plan.Trim, "sleep", "60")}, func(o *Options) {
		o.Limit = 200 * time.Millisecond
		o.KillGrace = 100 * time.Millisecond
		o.Kill = func(p *os.Process) error { left = p; return nil }
	})
	t.Cleanup(func() { left.Kill() })
	if out[0].Result != Stuck || !out[0].Failure() {
		t.Fatalf("%+v", out[0])
	}
}

// A stuck command says nothing about the disk, so the folders after it are still removed.
func TestStuckCommandDoesNotSkipTheFolders(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	it := b.item(t, "dd/a")
	var left *os.Process
	out := b.run(t, []plan.Item{command("c", plan.Trim, "sleep", "60"), it}, func(o *Options) {
		o.Limit = 3 * time.Second
		o.KillGrace = 100 * time.Millisecond
		o.Kill = func(p *os.Process) error {
			if left == nil {
				left = p
				return nil // the command's kill doesn't land
			}
			return syscall.Kill(-p.Pid, syscall.SIGKILL)
		}
	})
	t.Cleanup(func() { left.Kill() })
	if out[0].Result != Stuck || out[1].Result != Removed || exists(it.Path) {
		t.Fatalf("%+v\n%+v", out[0], out[1])
	}
}

func TestCommandsRunFirstInFileOrder(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	folder := b.item(t, "dd/a")
	folder.Newest = time.Now().Add(-100 * 24 * time.Hour) // older than anything
	out := b.run(t, []plan.Item{
		folder,
		command("second", plan.Trim, "true"),
		command("third", plan.Trim, "true"),
	})
	if out[0].Item.Rule != "second" || out[1].Item.Rule != "third" || out[2].Item.Path != folder.Path {
		t.Fatalf("%+v", out)
	}
}

func TestRecheckStopsACommand(t *testing.T) {
	b := newBench(t)
	marker := filepath.Join(b.dir, "ran")
	out := b.run(t, []plan.Item{command("c", plan.Trim, "touch", marker)}, func(o *Options) {
		o.Recheck = func(plan.Item) string { return "xcodebuild is running" }
	})
	if out[0].Result != Kept || exists(marker) {
		t.Fatalf("%+v", out[0])
	}
}

func TestCommandsAreMeasuredOnTheHomeVolume(t *testing.T) {
	b := newBench(t)
	var seen []string
	b.run(t, []plan.Item{command("c", plan.Trim, "true")}, func(o *Options) {
		o.Home = b.dir
		o.FreeOn = func(dir string) (int64, error) { seen = append(seen, dir); return 10, nil }
	})
	if len(seen) == 0 || seen[0] != b.dir {
		t.Fatalf("measured %v, want %s", seen, b.dir)
	}
}

func TestTailKeepsOnlyTheEnd(t *testing.T) {
	p := filepath.Join(t.TempDir(), "out")
	big := strings.Repeat("noise\n", 10_000) + "the reason\n"
	if err := os.WriteFile(p, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	got := tail(p)
	if len(got) > outputTail || !strings.HasSuffix(got, "the reason\n") {
		t.Fatalf("len %d, ends %q", len(got), got[max(len(got)-20, 0):])
	}
}

func TestChattyFailingCommandStillReportsItsLastLine(t *testing.T) {
	b := newBench(t)
	out := b.run(t, []plan.Item{command("c", plan.Trim, "sh", "-c", "yes noise | head -c 200000; echo; echo the reason; exit 5")})
	if out[0].Result != Failed || !strings.Contains(out[0].Reason, "status 5: the reason") {
		t.Fatalf("%q", out[0].Reason)
	}
}

// interruptAfter cancels the run's context once the command has written a whole line to file.
// The shell creates the file before it writes to it, so existing isn't enough.
func interruptAfter(t *testing.T, file string) func(*Options) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for ctx.Err() == nil {
			if raw, _ := os.ReadFile(file); strings.HasSuffix(string(raw), "\n") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	return func(o *Options) { o.Ctx = ctx }
}

func TestInterruptStopsTheCommandWithItsChildrenAndSkipsTheRest(t *testing.T) {
	b := newBench(t)
	pidFile := filepath.Join(b.dir, "pid")
	b.file(t, "dd/a/x")
	folder := b.item(t, "dd/a")
	start := time.Now()
	out := b.run(t, []plan.Item{command("c", plan.Trim, "sh", "-c", "sleep 60 & echo $! > "+pidFile+"; wait"), folder},
		interruptAfter(t, pidFile))
	if time.Since(start) > 10*time.Second {
		t.Errorf("took %v to stop", time.Since(start))
	}
	if out[0].Result != Failed || !strings.Contains(out[0].Reason, "interrupted") || !out[0].Failure() {
		t.Errorf("%+v", out[0])
	}
	if out[1].Result != Skipped || out[1].Reason != "interrupted" || !exists(folder.Path) {
		t.Errorf("%+v", out[1])
	}
	recs, err := runlog.Read(b.logDir)
	if err != nil || len(recs) != 2 || recs[1].Event != Failed || !strings.Contains(recs[1].Reason, "interrupted") {
		t.Errorf("the log should end with the command's result: %+v, %v", recs, err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	t.Error("the command's child outlived the interrupt")
}

func TestInterruptedRemovalFails(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	it := b.item(t, "dd/a")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	sleep := sleeper(t)
	out := b.run(t, []plan.Item{it}, func(o *Options) {
		o.Ctx = ctx
		o.Command = func(args []string) *exec.Cmd {
			time.AfterFunc(200*time.Millisecond, cancel) // Run starts the child right after this
			return sleep(args)
		}
	})
	if out[0].Result != Failed || !strings.Contains(out[0].Reason, "interrupted") || !out[0].Failure() {
		t.Fatalf("%+v", out[0])
	}
}

// A signal during the last check must not let the removal start after it.
func TestInterruptDuringTheRecheckStartsNothing(t *testing.T) {
	b := newBench(t)
	b.file(t, "dd/a/x")
	b.file(t, "dd/b/x")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	probes := 0
	out := b.run(t, []plan.Item{b.item(t, "dd/a"), b.item(t, "dd/b")}, func(o *Options) {
		o.Ctx = ctx
		o.Recheck = func(plan.Item) string { cancel(); return "" }
		o.FreeOn = func(string) (int64, error) { probes++; return 1, nil }
	})
	for i, o := range out {
		if o.Result != Skipped || o.Reason != "interrupted" || !exists(o.Item.Path) {
			t.Errorf("item %d: %+v", i, o)
		}
	}
	if probes != 1 {
		t.Errorf("free space was read %d times; the item skipped after the interrupt needs no reading", probes)
	}
	if recs, _ := runlog.Read(b.logDir); len(recs) != 0 {
		t.Errorf("nothing started, so nothing belongs in the log: %+v", recs)
	}
}
