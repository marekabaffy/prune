package guard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const home = "/Users/test"

func TestRefuse(t *testing.T) {
	g := New(home, []string{home + "/.android/avd/base.avd"})
	cases := []struct{ path, want string }{
		{home, "never removes"},
		{"/USERS/TEST", "never removes"}, // case-insensitive
		{home + "/Library", "never removes"},
		{home + "/Library/Mobile Documents", "never touches"},
		{home + "/Library/Mobile Documents/com~apple~CloudDocs/x", "never touches"},
		{home + "/Library/CloudStorage/Dropbox/x", "never touches"},
		{"/System/Library/x", "never touches"},
		{home + "/.ssh/x", "never touches"},
		{home + "/Library/Logs/prune", "never touches"},
		{home + "/.android/avd/base.avd", "never touches"},
		{home + "/.android/avd/base.avd/snapshots", "never touches"},
		{home + "/.android/avd", "contains"},
		{home + "/Library/Application Support", "never removes"},
		{home + "/Library/Caches/pip", ""},
		{home + "/.android/avd/other.avd", ""},
		{home + "/code/x/node_modules", ""},
	}
	for _, c := range cases {
		got := g.Refuse(c.path)
		if c.want == "" && got != "" {
			t.Errorf("%s refused: %s", c.path, got)
		}
		if c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestCheckPattern(t *testing.T) {
	g := New(home, nil)
	bad := []string{"/*", home, home + "/*", home + "/Library/*", home + "/**/x", "/System/**", "/private/*",
		home + "/Library/CloudStorage/*/x", home + "/{Documents,Desktop}", home + "/.ssh/*"}
	for _, p := range bad {
		if g.CheckPattern(p) == nil {
			t.Errorf("%s accepted", p)
		}
	}
	good := []string{home + "/Library/Caches/pip", home + "/Library/Developer/Xcode/DerivedData/*",
		home + "/code/**/node_modules", home + "/.npm/_npx/*", "/private/var/folders/ab/T/Deleting-*"}
	for _, p := range good {
		if err := g.CheckPattern(p); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
}

func TestLiteralPrefix(t *testing.T) {
	for in, want := range map[string]string{
		"/a/b/*":       "/a/b",
		"/a/**/c":      "/a",
		"/a/b":         "/a/b",
		"/*":           "/",
		"/a/{b,c}/d":   "/a",
		"/a/b-[0-9]/d": "/a",
	} {
		if got := LiteralPrefix(in); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}

// /System/Volumes/Data/... is the same folder as the path without that prefix (a firmlink), so
// these names differ as text while being the same place.
func aliased(t *testing.T) (real, alias string) {
	t.Helper()
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias = "/System/Volumes/Data" + real
	if _, err := os.Lstat(alias); err != nil {
		t.Skip("no firmlinked data volume here")
	}
	return real, alias
}

func TestRefuseSeesThroughAliases(t *testing.T) {
	real, alias := aliased(t)
	if err := os.MkdirAll(filepath.Join(real, "a/b"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := New("/Users/nobody", []string{alias + "/a"})
	for path, want := range map[string]string{
		real + "/a":   "never touches",
		real + "/a/b": "never touches",
		real:          "contains",
	} {
		if got := g.Refuse(path); !strings.Contains(got, want) {
			t.Errorf("Refuse(%s) = %q, want %q", path, got, want)
		}
	}
}

func TestRefuseSeesHomeUnderAnotherName(t *testing.T) {
	real, alias := aliased(t)
	if err := os.MkdirAll(filepath.Join(real, "Library/Mobile Documents/x"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := New(alias, nil)
	if got := g.Refuse(real); !strings.Contains(got, "never removes") {
		t.Errorf("home under another name: %q", got)
	}
	if got := g.Refuse(real + "/Library/Mobile Documents/x"); !strings.Contains(got, "never touches") {
		t.Errorf("iCloud under another name: %q", got)
	}
	if got := g.Refuse(real + "/Library/Caches"); got != "" && !strings.Contains(got, "never removes") {
		t.Errorf("%q", got)
	}
}

func TestCantCheckMeansRefused(t *testing.T) {
	g := New(home, nil)
	g.lstat = func(string) (id, error) { return id{}, errors.New("disk trouble") }
	if got := g.Refuse(home + "/code/x"); !strings.Contains(got, "can't check") {
		t.Errorf("%q", got)
	}
}
