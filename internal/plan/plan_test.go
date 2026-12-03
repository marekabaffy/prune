package plan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marekabaffy/prune/internal/config"
)

// Everything created by these tests is seconds old, so "old" is simulated by planning from a
// moment in the future: with now = real time + 30 days, a 7-day rule sees fresh files as old.
const month = 30 * 24 * time.Hour

type fixture struct {
	home string
	now  time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{home: home, now: time.Now().Add(month)}
}

func (f *fixture) file(t *testing.T, rel string, size int) string {
	t.Helper()
	p := filepath.Join(f.home, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// touchRecent makes a file look changed one day before the simulated now.
func (f *fixture) touchRecent(t *testing.T, path string) {
	t.Helper()
	recent := f.now.Add(-24 * time.Hour)
	if err := os.Chtimes(path, recent, recent); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) build(t *testing.T, conf string, mod ...func(*Options)) *Plan {
	t.Helper()
	cfg, err := config.Parse([]byte(conf), "t.toml", config.Env{Home: f.home, TempDir: filepath.Join(f.home, "tmp")})
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Now:      f.now,
		Home:     f.home,
		Procs:    func() ([]string, error) { return []string{"/usr/bin/login", "/bin/zsh -l"}, nil },
		LookPath: func(s string) (string, error) { return "/usr/bin/" + s, nil },
	}
	for _, m := range mod {
		m(&opts)
	}
	return Build(context.Background(), cfg, opts)
}

func byName(p *Plan) map[string]Item {
	out := map[string]Item{}
	for _, it := range p.Items {
		key := it.Rule
		if it.Path != "" {
			key = filepath.Base(it.Path)
		}
		out[key] = it
	}
	return out
}

func TestVerdicts(t *testing.T) {
	f := newFixture(t)
	f.file(t, "dd/old-project/Build/a.o", 4096)
	f.touchRecent(t, f.file(t, "dd/used-project/Logs/deep/log", 10))
	f.file(t, "dd/Shared.noindex/x", 10)
	f.file(t, "emu/pixel.avd/disk", 4096)

	items := byName(f.build(t, `
[derived-data]
path = "~/dd/*"
skip = ["*.noindex"]
trim = "7d"

[emulators]
path = "~/emu/*.avd"
ask  = "7d"
cost = "apps and data"
`))
	if got := items["old-project"]; got.Verdict != Trim || got.Size == 0 || got.Newest.IsZero() {
		t.Errorf("old-project: %+v", got)
	}
	if got := items["used-project"]; got.Verdict != Keep || !strings.Contains(got.Reason, "changed within 7d") {
		t.Errorf("used-project: %+v", got)
	}
	if _, listed := items["Shared.noindex"]; listed {
		t.Error("a skipped folder was listed")
	}
	if got := items["pixel.avd"]; got.Verdict != Ask || got.Cost != "apps and data" {
		t.Errorf("pixel.avd: %+v", got)
	}
}

func TestUnlessRunningKeepsEverythingAndMatchesCommandLines(t *testing.T) {
	f := newFixture(t)
	f.file(t, "gradle/proj/x", 10)
	daemon := "/opt/homebrew/bin/java --add-opens=x org.gradle.launcher.daemon.bootstrap.GradleDaemon 9.8.2"
	p := f.build(t, `
[g]
path = "~/gradle/*"
trim = "7d"
unless_running = ["GradleDaemon"]

[prune]
run  = ["tool", "prune"]
trim = true
unless_running = ["GradleDaemon"]
`, func(o *Options) { o.Procs = func() ([]string, error) { return []string{daemon}, nil } })
	for _, it := range p.Items {
		if it.Verdict != Keep || it.Reason != "GradleDaemon is running" {
			t.Errorf("%+v", it)
		}
	}
}

func TestCantListProcessesKeeps(t *testing.T) {
	f := newFixture(t)
	f.file(t, "g/proj/x", 10)
	p := f.build(t, `
[g]
path = "~/g/*"
trim = "7d"
unless_running = ["x"]
`, func(o *Options) { o.Procs = func() ([]string, error) { return nil, errors.New("no ps") } })
	if it := p.Items[0]; it.Verdict != Keep || !strings.Contains(it.Reason, "can't tell what's running") {
		t.Errorf("%+v", it)
	}
}

func TestKeepNewest(t *testing.T) {
	f := newFixture(t)
	base := f.now.Add(-20 * 24 * time.Hour)
	// Folder and file timestamps are all "now" (real time) except modification; simulate
	// ranking with file modification times beyond the real present.
	for i, name := range []string{"a", "b", "c", "d"} {
		path := f.file(t, "ds/"+name+"/sym", 10)
		when := base.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	items := byName(f.build(t, `
[ds]
path = "~/ds/*"
trim = "7d"
keep = 2
`))
	if items["d"].Verdict != Keep || items["c"].Verdict != Keep || !strings.Contains(items["d"].Reason, "2 newest") {
		t.Errorf("newest not kept: %+v", items)
	}
	if items["a"].Verdict != Trim || items["b"].Verdict != Trim {
		t.Errorf("older not trimmed: %+v", items)
	}
}

func TestRecentCountsTowardKeep(t *testing.T) {
	f := newFixture(t)
	f.file(t, "ds/old/sym", 10)
	f.touchRecent(t, f.file(t, "ds/fresh/sym", 10))
	items := byName(f.build(t, `
[ds]
path = "~/ds/*"
trim = "7d"
keep = 1
`))
	if items["old"].Verdict != Trim {
		t.Errorf("the recent one should use up keep = 1: %+v", items["old"])
	}
}

func TestMinSize(t *testing.T) {
	f := newFixture(t)
	f.file(t, "c/big/data", 3_000_000)
	f.file(t, "c/small/data", 10)
	items := byName(f.build(t, `
[c]
path     = "~/c/*"
ask      = "7d"
min_size = "1MB"
`))
	if items["big"].Verdict != Ask {
		t.Errorf("big: %+v", items["big"])
	}
	if items["small"].Verdict != Keep || items["small"].Reason != "smaller than min_size" {
		t.Errorf("small: %+v", items["small"])
	}
}

func TestProtectContainment(t *testing.T) {
	f := newFixture(t)
	f.file(t, "avd/base.avd/disk", 10)
	f.file(t, "avd/other.avd/disk", 10)
	f.file(t, "projects/app/keep-me/f", 10)
	items := byName(f.build(t, `
protect = ["~/avd/base.avd", "~/projects/app/keep-me"]

[avds]
path = "~/avd/*.avd"
trim = "7d"

[projects]
path = "~/projects/*"
trim = "7d"
`))
	if got := items["base.avd"]; got.Verdict != Keep || !strings.Contains(got.Reason, "never touches") {
		t.Errorf("base.avd: %+v", got)
	}
	if got := items["other.avd"]; got.Verdict != Trim {
		t.Errorf("other.avd: %+v", got)
	}
	if got := items["app"]; got.Verdict != Keep || !strings.Contains(got.Reason, "never touches") {
		t.Errorf("a folder containing a protected one: %+v", got)
	}
}

func TestReadOnlyInsideKeeps(t *testing.T) {
	f := newFixture(t)
	f.file(t, "mod/pkg@v1/a.go", 10)
	ro := filepath.Join(f.home, "mod/pkg@v1")
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ro, 0o755) })
	p := f.build(t, `
[mod]
path = "~/mod"
trim = "7d"
`)
	if it := p.Items[0]; it.Verdict != Keep || !strings.Contains(it.Reason, "read-only") {
		t.Errorf("%+v", it)
	}
}

func TestScanTimeoutKeeps(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 600; i++ {
		f.file(t, "big/one/f"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+"-"+time.Duration(i).String(), 1)
	}
	p := f.build(t, `
[big]
path = "~/big/*"
trim = "7d"
`, func(o *Options) { o.ScanBudget = time.Nanosecond })
	if it := p.Items[0]; it.Verdict != Keep || !strings.Contains(it.Reason, "ran out of time") {
		t.Errorf("%+v", it)
	}
}

func TestCommandRules(t *testing.T) {
	f := newFixture(t)
	missing := func(o *Options) {
		o.LookPath = func(s string) (string, error) {
			if s == "absent" {
				return "", errors.New("not found")
			}
			return "/bin/" + s, nil
		}
	}
	p := f.build(t, `
[here]
run  = ["present", "prune"]
trim = true

[gone]
run = ["absent", "prune"]
ask = true
cost = "c"
`, missing)
	if p.Items[0].Rule != "here" || p.Items[0].Verdict != Trim || len(p.Items[0].Run) != 2 {
		t.Errorf("%+v", p.Items[0])
	}
	if p.Items[1].Verdict != Keep || p.Items[1].Reason != "absent isn't installed" {
		t.Errorf("%+v", p.Items[1])
	}
}

func TestRulesAreInFileOrder(t *testing.T) {
	f := newFixture(t)
	p := f.build(t, `
[z]
run = ["a"]
trim = true
[a]
run = ["b"]
trim = true
[m]
run = ["c"]
trim = true
`)
	var got []string
	for _, it := range p.Items {
		got = append(got, it.Rule)
	}
	if strings.Join(got, "") != "zam" {
		t.Errorf("order = %v", got)
	}
}

func TestPlanWritesNothing(t *testing.T) {
	f := newFixture(t)
	path := f.file(t, "dd/p/x", 10)
	before, _ := os.Stat(path)
	f.build(t, `
[d]
path = "~/dd/*"
trim = "7d"
`)
	after, err := os.Stat(path)
	if err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("plan changed the file: %v", err)
	}
}

func TestSameFolderFirstRuleDecides(t *testing.T) {
	f := newFixture(t)
	f.file(t, "c/one/x", 10)
	p := f.build(t, `
[first]
path = "~/c/*"
ask  = "7d"

[second]
path = "~/c/one"
trim = "7d"
`)
	if p.Items[0].Verdict != Ask {
		t.Errorf("first: %+v", p.Items[0])
	}
	if p.Items[1].Verdict != Keep || !strings.Contains(p.Items[1].Reason, "[first]") {
		t.Errorf("second: %+v", p.Items[1])
	}
}

// A rule for emulators and one for the snapshots inside them, with every mix of verdicts. Only a
// Trim parent holding a child it doesn't trim gives way.
func TestNestedRules(t *testing.T) {
	for _, c := range []struct{ parent, child, wantParent, wantChild string }{
		{"trim", "ask", Keep, Ask},
		{"ask", "trim", Ask, Trim},
		{"trim", "trim", Trim, Trim},
		{"ask", "ask", Ask, Ask},
	} {
		f := newFixture(t)
		f.file(t, "emu/a.avd/snapshots/boot/ram", 10)
		items := byName(f.build(t, fmt.Sprintf(`
[emulators]
path = "~/emu/*.avd"
%s = "7d"

[snapshots]
path = "~/emu/*.avd/snapshots/*"
%s = "7d"
`, c.parent, c.child)))
		parent, child := items["a.avd"], items["boot"]
		if parent.Verdict != c.wantParent || child.Verdict != c.wantChild {
			t.Errorf("%s parent, %s child: %+v, %+v", c.parent, c.child, parent, child)
		}
		if c.wantParent == Keep && !strings.Contains(parent.Reason, "[snapshots]") {
			t.Errorf("the reason should name the child's rule: %q", parent.Reason)
		}
	}
}

func TestBelowOffersARuleOnlyWhenSpaceIsShort(t *testing.T) {
	const conf = `
[c]
path  = "~/c/*"
ask   = "7d"
below = "50GB"

[tool]
run   = ["tool", "prune"]
ask   = true
below = "50GB"
`
	f := newFixture(t)
	f.file(t, "c/big/data", 3_000_000)
	freeIs := func(n int64, err error) func(*Options) {
		return func(o *Options) { o.FreeOn = func(string) (int64, error) { return n, err } }
	}

	items := byName(f.build(t, conf, freeIs(200e9, nil)))
	for _, name := range []string{"big", "tool"} {
		if it := items[name]; it.Verdict != Keep || it.Reason != "more than 50 GB free" {
			t.Errorf("plenty free, %s: %+v", name, it)
		}
	}
	items = byName(f.build(t, conf, freeIs(50e9, nil)))
	if it := items["big"]; it.Verdict != Keep {
		t.Errorf("exactly at the line, %+v", it)
	}
	items = byName(f.build(t, conf, freeIs(49e9, nil)))
	for _, name := range []string{"big", "tool"} {
		if it := items[name]; it.Verdict != Ask {
			t.Errorf("short of space, %s: %+v", name, it)
		}
	}
	items = byName(f.build(t, conf, freeIs(0, errors.New("no volume"))))
	if it := items["big"]; it.Verdict != Keep || !strings.Contains(it.Reason, "can't measure free space") {
		t.Errorf("unmeasurable: %+v", it)
	}
}

func TestBelowMeasuresTheVolumeTheFoldersAreOn(t *testing.T) {
	f := newFixture(t)
	f.file(t, "c/big/data", 10)
	var asked string
	f.build(t, "[c]\npath = \"~/c/*\"\nask = \"7d\"\nbelow = \"1GB\"\n", func(o *Options) {
		o.FreeOn = func(p string) (int64, error) { asked = p; return 0, nil }
	})
	if want := filepath.Join(f.home, "c"); asked != want {
		t.Errorf("measured %q, want %q", asked, want)
	}
}
