package match

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// tree makes folders (ending in /) and files under a fresh temp dir, with links resolved so
// the root has none of macOS's /var alias in it.
func tree(t *testing.T, paths ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		full := filepath.Join(root, p)
		if strings.HasSuffix(p, "/") {
			if err := os.MkdirAll(full, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func rel(root string, paths []string) []string {
	out := []string{}
	for _, p := range paths {
		out = append(out, strings.TrimPrefix(p, root+"/"))
	}
	return out
}

func TestExpand(t *testing.T) {
	root := tree(t,
		"code/a/node_modules/x/node_modules/y/",
		"code/b/deep/node_modules/z/",
		"code/c/file.txt",
		"caches/one/", "caches/.hidden/", "caches/plain-file",
		"ds/iOS DeviceSupport/iPhone 18/", "ds/watchOS DeviceSupport/Watch 11/", "ds/tvOS DeviceSupport/TV 1/",
		"brow/chromium-1140/", "brow/ffmpeg/",
	)
	cases := []struct {
		pattern string
		want    []string
	}{
		{"caches/*", []string{"caches/.hidden", "caches/one"}}, // hidden names too; files never
		{"code/**/node_modules", []string{"code/a/node_modules", "code/b/deep/node_modules"}},
		{"ds/{iOS,watchOS} DeviceSupport/*", []string{"ds/iOS DeviceSupport/iPhone 18", "ds/watchOS DeviceSupport/Watch 11"}},
		{"brow/*-[0-9]*", []string{"brow/chromium-1140"}},
		{"code/a", []string{"code/a"}},
		{"code/c/file.txt", []string{}}, // a file is never an item
		{"nothing/*", []string{}},
		{"caches/one/*", []string{}},
	}
	for _, c := range cases {
		t.Run(c.pattern, func(t *testing.T) {
			got := Expand(filepath.Join(root, c.pattern), nil)
			if r := rel(root, got.Matches); !reflect.DeepEqual(r, c.want) {
				t.Errorf("matches = %v, want %v", r, c.want)
			}
		})
	}
}

func TestExpandDoesNotFollowLinks(t *testing.T) {
	root := tree(t, "real/inner/", "other/target/node_modules/")
	if err := os.Symlink(filepath.Join(root, "other/target"), filepath.Join(root, "real/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "other"), filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{"real/**/node_modules", "real/*/node_modules", "linkdir/*"} {
		if got := Expand(filepath.Join(root, pattern), nil); len(got.Matches) != 0 {
			t.Errorf("%s followed a link: %v", pattern, got.Matches)
		}
	}
	got := Expand(filepath.Join(root, "real/*"), nil)
	if r := rel(root, got.Matches); !reflect.DeepEqual(r, []string{"real/inner"}) {
		t.Errorf("a link matched as a folder: %v", r)
	}
}

func TestExpandReportsUnreadable(t *testing.T) {
	root := tree(t, "a/b/", "locked/secret/")
	locked := filepath.Join(root, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	got := Expand(filepath.Join(root, "*/*"), nil)
	if r := rel(root, got.Matches); !reflect.DeepEqual(r, []string{"a/b"}) {
		t.Errorf("matches = %v", r)
	}
	if len(got.Unreadable) != 1 || got.Unreadable[0] != locked {
		t.Errorf("unreadable = %v", got.Unreadable)
	}
}

func TestSkipped(t *testing.T) {
	cases := []struct {
		path string
		skip []string
		want bool
	}{
		{"/a/b/ModuleCache.noindex", []string{"*.noindex"}, true},
		{"/a/b/Weather-abc", []string{"*.noindex"}, false},
		{"/a/b/keep", []string{"/a/b/keep"}, true},
		{"/a/c/keep", []string{"/a/b/*"}, false},
		{"/a/b/keep", nil, false},
	}
	for _, c := range cases {
		if got := Skipped(c.path, c.skip); got != c.want {
			t.Errorf("Skipped(%s, %v) = %v", c.path, c.skip, got)
		}
	}
}

func TestSkipEndingInDoubleStarIsNotWalked(t *testing.T) {
	root := tree(t, "code/app/.turbo/", "code/app/node_modules/pkg/.turbo/", "code/lib/node_modules/.keep/")
	locked := filepath.Join(root, "code/app/node_modules")
	if err := os.Chmod(locked, 0); err != nil { // reading it would be reported as unreadable
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	got := Expand(filepath.Join(root, "code/**/.turbo"), []string{filepath.Join(root, "code/**/node_modules/**")})
	if r := rel(root, got.Matches); !reflect.DeepEqual(r, []string{"code/app/.turbo"}) {
		t.Errorf("matches = %v", r)
	}
	if len(got.Unreadable) != 0 {
		t.Errorf("walked a pruned folder: %v", got.Unreadable)
	}
}

func TestOtherSkipsDontPruneTheWalk(t *testing.T) {
	root := tree(t, "code/a.noindex/.turbo/")
	got := Expand(filepath.Join(root, "code/**/.turbo"), []string{"*.noindex"})
	if r := rel(root, got.Matches); !reflect.DeepEqual(r, []string{"code/a.noindex/.turbo"}) {
		t.Errorf("a skip by name changed which folders are searched: %v", r)
	}
}

func TestTombstonesAreNeverMatched(t *testing.T) {
	root := tree(t, "dd/a/", "dd/.prune-removing-1-2/x", "code/.prune-removing-3-4/node_modules/")
	if got := Expand(filepath.Join(root, "dd/*"), nil).Matches; !reflect.DeepEqual(got, []string{filepath.Join(root, "dd/a")}) {
		t.Errorf("matches = %v", got)
	}
	if got := Expand(filepath.Join(root, "code/**/node_modules"), nil).Matches; len(got) != 0 {
		t.Errorf("** walked into a tombstone: %v", got)
	}
}
