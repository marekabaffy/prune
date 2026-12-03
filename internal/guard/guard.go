// Package guard knows which folders prune must never remove, whatever a rule says.
//
// Two kinds: folders that can't be an item themselves or sit inside one (your home folder,
// ~/Library, Documents...), and folders nothing inside of may be touched (system folders,
// iCloud Drive, CloudStorage, prune's own files, and the config's protect list). Comparisons ignore case, as APFS does by
// default.
package guard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/bmatcuk/doublestar/v4"
)

// Guard checks patterns and items against the folders prune never removes.
type Guard struct {
	exact   []string // never an item, never inside an item
	subtree []string // nothing at or below them, including the config's protect list

	lstat func(string) (id, error)
	once  sync.Once
	ids   *identities
}

// id is what makes a folder itself, whatever name reaches it: macOS has firmlinks
// (/Users is also /System/Volumes/Data/Users) and case-insensitive names.
type id struct {
	dev int64
	ino uint64
}

type identities struct {
	exact, subtree map[id]string
	above          map[id]string // folders that contain a guarded folder, and which one
}

func lstatID(path string) (id, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return id{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return id{}, errors.New("no file identity")
	}
	return id{int64(st.Dev), uint64(st.Ino)}, nil
}

// load reads the identity of every guarded folder once. A guarded folder that doesn't exist
// has no identity to compare; the text checks still cover its name.
func (g *Guard) load() *identities {
	g.once.Do(func() {
		ids := &identities{exact: map[id]string{}, subtree: map[id]string{}, above: map[id]string{}}
		add := func(m map[id]string, roots []string) {
			for _, root := range roots {
				rootID, err := g.lstat(root)
				if err != nil {
					continue
				}
				m[rootID] = root
				for dir := filepath.Dir(root); ; dir = filepath.Dir(dir) {
					if dirID, err := g.lstat(dir); err == nil {
						if _, seen := ids.above[dirID]; !seen {
							ids.above[dirID] = root
						}
					}
					if dir == "/" || dir == "." {
						break
					}
				}
			}
		}
		add(ids.exact, g.exact)
		add(ids.subtree, g.subtree)
		g.ids = ids
	})
	return g.ids
}

// New builds the guard for this home folder and the config's protect list.
func New(home string, protect []string) *Guard {
	g := &Guard{lstat: lstatID}
	g.exact = []string{"/", "/Applications", "/Library", "/Users", "/Volumes", "/opt", "/private", "/tmp", "/var", "/private/tmp", "/private/var"}
	for _, rel := range []string{
		"", "Library", "Library/Caches", "Library/Application Support", "Library/Containers",
		"Library/Group Containers", "Library/Developer", "Library/Preferences", "Documents",
		"Desktop", "Downloads", "Pictures", "Movies", "Music", ".config", ".local", ".local/share",
		".cache",
	} {
		g.exact = append(g.exact, filepath.Join(home, rel))
	}
	g.subtree = []string{"/System", "/bin", "/sbin", "/usr", "/etc", "/private/etc"}
	for _, rel := range []string{
		"Library/Mobile Documents", "Library/CloudStorage", ".ssh", ".gnupg",
		"Library/Application Support/prune", "Library/Logs/prune", "Library/Keychains",
	} {
		g.subtree = append(g.subtree, filepath.Join(home, rel))
	}
	g.subtree = append(g.subtree, protect...)
	return g
}

// CheckPattern refuses a rule glob that could match a folder prune never removes, or that
// would walk all of one with **. It returns nil when the pattern is acceptable.
func (g *Guard) CheckPattern(pattern string) error {
	lp := strings.ToLower(pattern)
	for _, p := range append(append([]string{}, g.exact...), g.subtree...) {
		if ok, _ := doublestar.Match(lp, strings.ToLower(p)); ok {
			return fmt.Errorf("could match %s, which prune never removes", p)
		}
	}
	prefix := LiteralPrefix(pattern)
	if strings.Contains(pattern, "**") {
		for _, p := range g.exact {
			if same(prefix, p) {
				return fmt.Errorf("puts ** right under %s, which would walk all of it; start from a folder inside", p)
			}
		}
	}
	for _, root := range g.subtree {
		if same(prefix, root) || inside(prefix, root) {
			return fmt.Errorf("is inside %s, which prune never touches", root)
		}
	}
	return nil
}

// Refuse says why an item must be kept whatever its age, or "" when nothing forbids it.
func (g *Guard) Refuse(path string) string {
	for _, p := range g.exact {
		if same(path, p) {
			return "prune never removes " + p
		}
		if inside(p, path) {
			return "contains " + p + ", which prune never removes"
		}
	}
	for _, root := range g.subtree {
		if same(path, root) {
			return "prune never touches " + root
		}
		if inside(path, root) {
			return "inside " + root + ", which prune never touches"
		}
		if inside(root, path) {
			return "contains " + root + ", which prune never touches"
		}
	}
	return g.refuseByIdentity(path)
}

// refuseByIdentity repeats the checks on the folders themselves, so another name for a guarded
// folder doesn't get past them. If a folder can't be checked, the item is refused.
func (g *Guard) refuseByIdentity(path string) string {
	self, err := g.lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "" // gone already; the scan reports it
	}
	if err != nil {
		return "can't check it: " + err.Error()
	}
	ids := g.load()
	if root, ok := ids.exact[self]; ok {
		return "prune never removes " + root
	}
	if root, ok := ids.subtree[self]; ok {
		return "prune never touches " + root
	}
	if root, ok := ids.above[self]; ok {
		return "contains " + root + ", which prune never removes"
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		d, err := g.lstat(dir)
		if err != nil {
			return "can't check it: " + err.Error()
		}
		if root, ok := ids.subtree[d]; ok {
			return "inside " + root + ", which prune never touches"
		}
		if dir == "/" || dir == "." {
			return ""
		}
	}
}

// LiteralPrefix is the part of a glob before its first segment with a wildcard.
func LiteralPrefix(pattern string) string {
	segs := strings.Split(pattern, "/")
	for i, s := range segs {
		if strings.ContainsAny(s, `*?[{\`) {
			if i <= 1 {
				return "/"
			}
			return strings.Join(segs[:i], "/")
		}
	}
	return pattern
}

func same(a, b string) bool { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }

// inside reports whether path is strictly below dir.
func inside(path, dir string) bool {
	path, dir = strings.ToLower(filepath.Clean(path)), strings.ToLower(filepath.Clean(dir))
	if dir == "/" {
		return path != "/"
	}
	return strings.HasPrefix(path, dir+"/")
}
