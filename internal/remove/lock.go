package remove

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ErrHeld means another prune run holds the lock, or a removal from an earlier run is stuck.
var ErrHeld = errors.New("another prune run is still going, or a removal from an earlier one is stuck")

// Lock takes the run lock in dir. The caller keeps the file open for the whole run; removal
// children inherit it, so a child that outlives the run still holds the lock.
func Lock(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "run.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrHeld
		}
		return nil, err
	}
	return f, nil
}
