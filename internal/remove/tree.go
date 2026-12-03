package remove

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/marekabaffy/prune/internal/evidence"
	"github.com/marekabaffy/prune/internal/match"
)

// Test hooks: run at the moments a swap would do the most harm.
var (
	testAfterOpen func()
	testAfterScan func()
)

// statID says which object an entry is.
var statID = func(fi os.FileInfo) evidence.Identity {
	_, id := evidence.Stamp(fi)
	return id
}

// Tombstone is the name a folder is renamed to before its contents are deleted. It stays in
// the same folder, so the rename can't cross volumes, and it names the folder by its identity,
// so the parent can tell whether a removal it stopped got as far as the rename.
func Tombstone(self evidence.Identity) string {
	return match.Tombstone + strconv.FormatInt(self.Dev, 10) + "-" + strconv.FormatUint(self.Ino, 10)
}

// removeTree deletes parent/name if it's still the folder that was scanned and still old.
//
// It scans the folder once more, then renames it aside and deletes the renamed folder. The
// rename takes it out of every tool's way at once, so nothing sees it half deleted, and it
// doesn't follow links. The rename and the deletion go through a handle to the folder above,
// so a parent swapped for a link can't redirect them.
func removeTree(ctx context.Context, parent, name string, self, want evidence.Identity, cutoff time.Time) (int, string) {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return exitUnchanged, "bad folder name"
	}
	above, err := os.OpenRoot(parent)
	if err != nil {
		return exitUnchanged, "can't open the folder above it: " + err.Error()
	}
	defer above.Close()
	aboveInfo, err := above.Stat(".")
	if err != nil {
		return exitUnchanged, "can't check the folder above it: " + err.Error()
	}
	if statID(aboveInfo) != want {
		return exitUnchanged, "the folder above it changed since the scan"
	}
	if aboveInfo.Mode().Perm()&0o200 == 0 || evidence.Blocked(aboveInfo) != "" {
		return exitUnchanged, "the folder above it can't be changed, so it couldn't be removed"
	}
	if fi, err := above.Lstat(name); err != nil || !fi.IsDir() || statID(fi) != self {
		return exitUnchanged, "it's no longer the folder that was scanned"
	}
	if testAfterOpen != nil {
		testAfterOpen()
	}

	const changed = "changed since the scan: "
	res := evidence.Scan(ctx, filepath.Join(parent, name), cutoff)
	switch {
	case res.Err != nil:
		return exitUnchanged, "can't check it: " + res.Err.Error()
	case res.Recent:
		return exitUnchanged, changed + "written to recently"
	case res.Mount != "":
		return exitUnchanged, changed + "a mount point inside: " + res.Mount
	case res.ReadOnly != "":
		return exitUnchanged, changed + "a read-only folder inside: " + res.ReadOnly
	case res.Locked != "":
		return exitUnchanged, changed + res.Locked
	case res.Self != self || res.Parent != want:
		return exitUnchanged, "it's no longer the folder that was scanned"
	}
	if testAfterScan != nil {
		testAfterScan()
	}

	tomb := Tombstone(self)
	if err := above.Rename(name, tomb); err != nil {
		return exitUnchanged, "can't rename it aside: " + err.Error()
	}
	if fi, err := above.Lstat(tomb); err != nil || statID(fi) != self {
		// Something took its place between the check and the rename: put it back. Nothing
		// deletes a tombstone, so a failed put-back loses nothing, but it needs a hand.
		if err := above.Rename(tomb, name); err != nil {
			return exitLeftover, fmt.Sprintf("a folder that took its place was renamed to %s by mistake and couldn't be renamed back (%v); rename it back to %s by hand", filepath.Join(parent, tomb), err, name)
		}
		return exitUnchanged, "it's no longer the folder that was scanned"
	}

	if err := above.RemoveAll(tomb); err != nil {
		return exitLeftover, fmt.Sprintf("renamed to %s and partly deleted (%v); delete it by hand", filepath.Join(parent, tomb), err)
	}
	return exitRemoved, ""
}
