//go:build darwin || linux

// Package lock provides the per-device mutual exclusion shared by every
// local Vilox process. It is a verbatim port of the locking half of the
// legacy engine occupy package so old and new binaries exclude each other.
package lock

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// ErrBusy reports that another local process holds the device lock.
var ErrBusy = errors.New("DEVICE_BUSY")

// Lease is a held device lock. Close is idempotent; a process exit releases
// the flock anyway because the kernel closes the descriptor.
type Lease struct {
	file     *os.File
	once     sync.Once
	closeErr error
}

// Acquire takes the non-blocking flock for deviceID and returns its lease.
// All Vilox processes for this OS user share the same physical executors,
// including processes started with a private state directory or a different
// TMPDIR, so the lock lives in /tmp keyed by uid. The descriptor is held for
// the lease's lifetime and the inode is left in place so concurrent openers
// always lock the same file.
func Acquire(deviceID string) (*Lease, error) {
	if deviceID == "" {
		return nil, errors.New("DEVICE_ID_EMPTY")
	}
	dir := filepath.Join("/tmp", fmt.Sprintf("dev.vilox.devices-%d", os.Getuid()))
	if err := secureDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, fmt.Sprintf("%x.lock", sha256.Sum256([]byte(deviceID))))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return &Lease{file: file}, nil
}

// Close releases the lock and closes the descriptor. Repeated calls return
// the first close's result.
func (l *Lease) Close() error {
	l.once.Do(func() {
		l.closeErr = l.file.Close()
	})
	return l.closeErr
}

// secureDir is localipc.SecureDir ported verbatim: the directory must be a
// real directory owned by this uid with mode 0700. Vilox creates it, but on
// /tmp another user could have planted a symlink or a looser directory first.
func secureDir(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != uint32(os.Getuid()) || info.Mode().Perm() != 0700 {
		return fmt.Errorf("RUNTIME_DIRECTORY_UNSAFE: %s must be a real directory owned by uid %d with mode 0700", path, os.Getuid())
	}
	return nil
}
