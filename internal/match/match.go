// Package match finds the folders a rule's glob matches.
//
// It walks the disk itself rather than using a glob library's walker, which follow links and
// ignore read errors. Here: links are never followed, ** never crosses onto another volume,
// only folders match, and a match is never searched inside for more matches.
package match

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/bmatcuk/doublestar/v4"
)

// Tombstone starts the name a removal gives a folder before deleting it. A glob never matches
// one: what a removal cut short leaves is for you to delete, not for a rule.
const Tombstone = ".prune-removing-"

// Result is what a glob matched, and the folders that couldn't be read on the way.
type Result struct {
	Matches    []string
	Unreadable []string
}

// Expand returns the folders that pattern (absolute, already expanded) matches. A skip glob
// ending in /** leaves out everything below the folders it matches, so ** doesn't walk them.
func Expand(pattern string, skip []string) Result {
	var res Result
	segs := strings.Split(strings.TrimPrefix(filepath.Clean(pattern), "/"), "/")
	w := walker{res: &res, matched: map[string]bool{}, prune: pruning(skip)}
	w.walk("/", segs, -1)

	sort.Strings(res.Matches)
	// A match inside another match is not an item of its own.
	var out []string
	for _, m := range res.Matches {
		if len(out) > 0 && strings.HasPrefix(m, out[len(out)-1]+"/") {
			continue
		}
		out = append(out, m)
	}
	res.Matches = out
	return res
}

type walker struct {
	res     *Result
	matched map[string]bool
	prune   []string
}

func pruning(skip []string) []string {
	var out []string
	for _, s := range skip {
		if strings.HasSuffix(s, "/**") {
			out = append(out, s)
		}
	}
	return out
}

func (w *walker) walk(dir string, segs []string, dev int64) {
	if len(segs) == 0 {
		if !w.matched[dir] {
			w.matched[dir] = true
			w.res.Matches = append(w.res.Matches, dir)
		}
		return
	}
	seg, rest := segs[0], segs[1:]

	if seg == "**" {
		subs := w.subdirs(dir, dev)
		w.walk(dir, rest, dev) // ** matches zero folders
		for _, sub := range subs {
			if w.matched[sub.path] || Skipped(sub.path, w.prune) {
				continue
			}
			w.walk(sub.path, segs, sub.dev)
		}
		return
	}

	if !strings.ContainsAny(seg, `*?[{\`) {
		next := filepath.Join(dir, seg)
		fi, err := os.Lstat(next)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				w.res.Unreadable = append(w.res.Unreadable, next)
			}
			return
		}
		if fi.IsDir() { // Lstat: a link is never a dir here
			w.walk(next, rest, devOf(fi))
		}
		return
	}

	for _, sub := range w.subdirs(dir, -1) {
		if ok, _ := doublestar.Match(seg, filepath.Base(sub.path)); ok {
			w.walk(sub.path, rest, sub.dev)
		}
	}
}

type subdir struct {
	path string
	dev  int64
}

// subdirs lists the real folders in dir, skipping links, tombstones, and (when dev >= 0)
// folders on another volume.
func (w *walker) subdirs(dir string, dev int64) []subdir {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			w.res.Unreadable = append(w.res.Unreadable, dir)
		}
		return nil
	}
	var out []subdir
	for _, e := range entries {
		if !e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
			continue
		}
		if strings.HasPrefix(e.Name(), Tombstone) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() {
			continue
		}
		d := devOf(fi)
		if dev >= 0 && d != dev {
			continue
		}
		out = append(out, subdir{p, d})
	}
	return out
}

func devOf(fi fs.FileInfo) int64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int64(st.Dev)
	}
	return 0
}

// Skipped reports whether a skip glob leaves path out: a glob without "/" is matched against
// the folder's name, one with "/" against its full path.
func Skipped(path string, skip []string) bool {
	for _, s := range skip {
		target := filepath.Base(path)
		if strings.Contains(s, "/") {
			target = path
		}
		if ok, _ := doublestar.Match(s, target); ok {
			return true
		}
	}
	return false
}
