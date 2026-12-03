package evidence

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Files can't be given an old change time, so these tests move the cutoff instead: a cutoff
// an hour ahead makes everything just created count as old.
var (
	allOld = func() time.Time { return time.Now().Add(time.Hour) }
	allNew = func() time.Time { return time.Now().Add(-time.Hour) }
	bg     = context.Background()
)

func mk(t *testing.T, root, rel string, size int) string {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, size)
	rand.Read(b)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func root(t *testing.T) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestOldFolderIsComplete(t *testing.T) {
	r := root(t)
	mk(t, r, "a/b/c.bin", 50_000)
	res := Scan(bg, r, allOld())
	if !res.Complete || res.Recent || res.Err != nil {
		t.Fatalf("%+v", res)
	}
	if res.Size < 50_000 {
		t.Errorf("size = %d", res.Size)
	}
	if time.Since(res.Newest) > time.Minute {
		t.Errorf("newest = %v", res.Newest)
	}
}

func TestRecentFolder(t *testing.T) {
	r := root(t)
	mk(t, r, "a/b.txt", 10)
	res := Scan(bg, r, allNew())
	if !res.Recent || res.Complete {
		t.Fatalf("%+v", res)
	}
}

func TestDeepWriteMakesTheFolderRecent(t *testing.T) {
	r := root(t)
	mk(t, r, "old1.txt", 10)
	deep := mk(t, r, "a/b/c/d/e/deep.txt", 10)
	cutoff := time.Now().Add(time.Hour)
	future := cutoff.Add(time.Hour)
	if err := os.Chtimes(deep, future, future); err != nil {
		t.Fatal(err)
	}
	res := Scan(bg, r, cutoff)
	if !res.Recent {
		t.Fatalf("a write 5 levels down wasn't seen: %+v", res)
	}
}

func TestFolderAtimeDoesNotCount(t *testing.T) {
	r := root(t)
	sub := filepath.Join(r, "sub")
	mk(t, r, "sub/f.txt", 10)
	cutoff := time.Now().Add(time.Hour)
	future := cutoff.Add(time.Hour)
	// Only the folder's access time is ahead of the cutoff; scanning bumps it in real life.
	if err := os.Chtimes(sub, future, time.Now()); err != nil {
		t.Fatal(err)
	}
	if res := Scan(bg, r, cutoff); !res.Complete {
		t.Fatalf("a folder's access time counted as use: %+v", res)
	}
}

func TestFileAccessTimeDoesNotCount(t *testing.T) {
	r := root(t)
	f := mk(t, r, "f.txt", 10)
	cutoff := time.Now().Add(time.Hour)
	// Only the access time is ahead of the cutoff: something read the file.
	if err := os.Chtimes(f, cutoff.Add(time.Hour), time.Now()); err != nil {
		t.Fatal(err)
	}
	if res := Scan(bg, r, cutoff); !res.Complete {
		t.Fatalf("a read counted as use: %+v", res)
	}
}

func TestLinksAreNotFollowed(t *testing.T) {
	r, other := root(t), root(t)
	f := mk(t, other, "new.txt", 10)
	cutoff := time.Now().Add(time.Hour)
	future := cutoff.Add(time.Hour)
	if err := os.Chtimes(f, future, future); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(r, "link")); err != nil {
		t.Fatal(err)
	}
	if res := Scan(bg, r, cutoff); !res.Complete {
		t.Fatalf("followed a link: %+v", res)
	}
}

func TestHardLinksCountOnce(t *testing.T) {
	r := root(t)
	f := mk(t, r, "a.bin", 200_000)
	one := Scan(bg, r, allOld()).Size
	if err := os.Link(f, filepath.Join(r, "b.bin")); err != nil {
		t.Fatal(err)
	}
	two := Scan(bg, r, allOld()).Size
	if two >= one+200_000 {
		t.Errorf("hard link counted twice: %d then %d", one, two)
	}
}

func TestReadOnlyFolderIsReported(t *testing.T) {
	r := root(t)
	mk(t, r, "mod/pkg/f.go", 10)
	ro := filepath.Join(r, "mod/pkg")
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(ro, 0o755) })
	res := Scan(bg, r, allOld())
	if res.ReadOnly != ro || res.Complete {
		t.Fatalf("%+v", res)
	}
}

func TestUnreadableFolderIsAnError(t *testing.T) {
	r := root(t)
	mk(t, r, "locked/f.txt", 10)
	locked := filepath.Join(r, "locked")
	if err := os.Chmod(locked, 0o300); err != nil { // writable, but can't be listed
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	res := Scan(bg, r, allOld())
	if res.Err == nil || res.Complete {
		t.Fatalf("%+v", res)
	}
}

func TestCancelledScanIsNotComplete(t *testing.T) {
	r := root(t)
	for i := 0; i < 600; i++ {
		mk(t, r, fmt.Sprintf("f%d", i), 1)
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	res := Scan(ctx, r, allOld())
	if !errors.Is(res.Err, ErrTimeout) || res.Complete {
		t.Fatalf("%+v", res)
	}
}

func TestMissingFolderIsAnError(t *testing.T) {
	if res := Scan(bg, filepath.Join(root(t), "nope"), allOld()); res.Err == nil {
		t.Fatalf("%+v", res)
	}
}

func TestLockedFileIsReported(t *testing.T) {
	r := root(t)
	f := mk(t, r, "a/locked.txt", 10)
	if err := syscall.Chflags(f, 0x2); err != nil {
		t.Skipf("can't set flags here: %v", err)
	}
	t.Cleanup(func() { syscall.Chflags(f, 0) })
	res := Scan(bg, r, allOld())
	if res.Complete || !strings.Contains(res.Locked, "locked") {
		t.Fatalf("%+v", res)
	}
}
