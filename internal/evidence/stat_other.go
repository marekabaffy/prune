//go:build !darwin

package evidence

import "io/fs"

// prune runs on macOS; elsewhere only the modification time is known, enough to build and
// vet the code.
func stat(fi fs.FileInfo, isDir bool) statInfo {
	return statInfo{newest: fi.ModTime(), blocks: (fi.Size() + 511) / 512}
}

// Blocked is only known on macOS.
func Blocked(fs.FileInfo) string { return "" }
