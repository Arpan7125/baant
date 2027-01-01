//go:build !windows

package peer

import (
	"io/fs"
	"os"
	"syscall"
)

func isHidden(fs.FileInfo) bool { return false } // names with a dot are handled everywhere

func sparse(*os.File) {} // files are sparse already

// lockFile fails while another program holds the lock. The system releases it even after a crash.
func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
