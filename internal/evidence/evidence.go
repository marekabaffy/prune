// Package evidence judges how long ago anything inside a folder changed.
//
// A folder's age is the time since the newest timestamp of anything inside it: for files the
// latest of modification, metadata change and creation; for folders the latest of modification
// and creation (removals inside change a folder's metadata time). Access time doesn't count:
// one backup, search index or stray grep resets it, and a 15 GB emulator unused for months
// looked freshly used because something read one small file. The walk stops at the first entry newer than the cutoff, so a
// folder in use is cheap to judge; proving a folder old means reading all of it.
package evidence

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Result is what a scan found. Exactly one of these holds: Err is set, Mount is set, ReadOnly
// is set, Recent is true, or Complete is true. Anything but Complete means keep.
type Result struct {
	Recent   bool      // something inside is newer than the cutoff
	Complete bool      // the whole folder was read and nothing is newer than the cutoff
	Newest   time.Time // newest timestamp seen; exact only when Complete
	Size     int64     // allocated bytes, hard links once; only when Complete
	Mount    string    // a folder inside on another volume
	ReadOnly string    // a folder inside that its owner can't write, so it can't be emptied
	Locked   string    // something inside that can't be deleted, and why
	Err      error     // couldn't read something, or ran out of time

	Self, Parent Identity // what was scanned, so a removal can tell it's the same folder
}

// Identity says which folder something is, whatever name reaches it.
type Identity struct {
	Dev int64
	Ino uint64
}

// ErrTimeout is set when the scan ran out of time before it could prove the folder old.
var ErrTimeout = errors.New("the scan ran out of time")

// Scan judges root against cutoff. ctx bounds how long it may take.
func Scan(ctx context.Context, root string, cutoff time.Time) Result {
	var res Result
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return Result{Err: err}
	}
	if !rootInfo.IsDir() {
		return Result{Err: errors.New("not a folder")}
	}
	rootStat := stat(rootInfo, true)
	rootDev := rootStat.dev
	parent, err := os.Lstat(filepath.Dir(root))
	if err != nil {
		return Result{Err: err}
	}
	parentStat := stat(parent, true)
	if parentStat.dev != rootDev {
		return Result{Mount: root}
	}
	res.Self = Identity{rootStat.dev, rootStat.ino}
	res.Parent = Identity{parentStat.dev, parentStat.ino}
	seen := map[[2]uint64]bool{}
	visited := 0

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		visited++
		if visited%256 == 0 && ctx.Err() != nil {
			return ErrTimeout
		}
		fi := rootInfo
		if path != root {
			info, infoErr := d.Info() // Lstat: links are not followed
			if infoErr != nil {
				return infoErr
			}
			fi = info
		}
		st := stat(fi, d.IsDir())
		if st.newest.After(res.Newest) {
			res.Newest = st.newest
		}
		if st.newest.After(cutoff) {
			res.Recent = true
			return fs.SkipAll
		}
		if why := Blocked(fi); why != "" {
			res.Locked = path + " is " + why
			return fs.SkipAll
		}
		if d.IsDir() {
			if st.dev != rootDev {
				res.Mount = path
				return fs.SkipAll
			}
			if fi.Mode().Perm()&0o200 == 0 {
				res.ReadOnly = path
				return fs.SkipAll
			}
		}
		if st.nlink > 1 && !d.IsDir() {
			key := [2]uint64{uint64(st.dev), st.ino}
			if seen[key] {
				return nil
			}
			seen[key] = true
		}
		res.Size += st.blocks * 512
		return nil
	})

	switch {
	case err != nil:
		return Result{Err: err, Newest: res.Newest}
	case res.Recent:
		return Result{Recent: true, Newest: res.Newest}
	case res.Mount != "":
		return Result{Mount: res.Mount}
	case res.ReadOnly != "":
		return Result{ReadOnly: res.ReadOnly}
	case res.Locked != "":
		return Result{Locked: res.Locked}
	}
	res.Complete = true
	return res
}

// Stamp is what one directory entry says about itself: its newest timestamp and which object
// it is. A removal judges the folder through open handles with this, not by path.
func Stamp(fi fs.FileInfo) (time.Time, Identity) {
	st := stat(fi, fi.IsDir())
	return st.newest, Identity{st.dev, st.ino}
}

type statInfo struct {
	newest time.Time
	dev    int64
	ino    uint64
	nlink  uint64
	blocks int64
}
