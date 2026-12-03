//go:build darwin

package evidence

import (
	"io/fs"
	"os"
	"syscall"
	"time"
)

// The BSD file flags that stop an entry being deleted (sys/stat.h): immutable or append-only,
// as set by the owner (Finder's Locked) or by the system.
const undeletable = 0x2 | 0x4 | 0x20000 | 0x40000

// Blocked says why an entry can't be deleted by its owner-write bits alone, or "".
func Blocked(fi fs.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	if st.Flags&undeletable != 0 {
		return "locked"
	}
	if fi.IsDir() && int(st.Uid) != os.Geteuid() {
		return "owned by another user"
	}
	return ""
}

func stat(fi fs.FileInfo, isDir bool) statInfo {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return statInfo{newest: fi.ModTime()}
	}
	ts := []syscall.Timespec{st.Mtimespec, st.Birthtimespec}
	if !isDir {
		ts = append(ts, st.Ctimespec)
	}
	var newest time.Time
	for _, t := range ts {
		if u := time.Unix(t.Sec, t.Nsec); u.After(newest) {
			newest = u
		}
	}
	return statInfo{newest: newest, dev: int64(st.Dev), ino: st.Ino, nlink: uint64(st.Nlink), blocks: st.Blocks}
}
