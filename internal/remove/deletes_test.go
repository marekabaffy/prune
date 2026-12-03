package remove

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Folders are deleted in exactly one place, removeTree, after its checks. Anyone reading prune
// for what it can delete needs to read only that function; this test keeps it that way.
func TestOnlyRemoveTreeDeletes(t *testing.T) {
	deleting := regexp.MustCompile(`\b(RemoveAll|Remove|Unlink|Unlinkat|Rmdir|Truncate)\(`)
	allowed := map[string]string{
		"internal/remove/tree.go":   "above.RemoveAll(tomb)",
		"internal/remove/remove.go": "os.Remove(output.Name())", // the temporary file for a command's output
	}
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") && path != root {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, line := range strings.Split(string(src), "\n") {
			if !deleting.MatchString(line) || strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			if want, ok := allowed[rel]; ok && strings.Contains(line, want) {
				continue
			}
			t.Errorf("%s deletes outside removeTree: %s", rel, strings.TrimSpace(line))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
