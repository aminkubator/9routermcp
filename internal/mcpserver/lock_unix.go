//go:build unix

package mcpserver

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// lockState takes the combos.json lock shared by maintain-combos (another
// process) and the web UI. wait=false fails with ErrBusy instead of blocking.
func lockState(dir string, wait bool) (unlock func(), err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "combos.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() { f.Close() }, nil // closing releases the flock
}
