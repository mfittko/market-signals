package db

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// LockStack takes an exclusive flock on <resolved path>.lock, the symlink-resolved database path plus .lock, so one
// stack runs per database file, and writes the holder's pid, addr and start time into it. The OS drops the lock when
// the process ends, also when it is killed. A second holder gets an error that names the first. release closes the
// file and with it the lock; the caller must keep release and call it at shutdown, because a dropped release lets the
// GC close the file and free the lock.
func LockStack(path, addr string) (release func(), err error) {
	// SQLite opens a symlinked database through its target, so the lock sits next to the resolved file. Only a
	// path that does not exist yet locks in place: a dangling symlink would move the lock once SQLite creates the
	// target, and any other resolve error would hide where the database lives.
	lockPath, resolveErr := filepath.EvalSymlinks(path)
	if resolveErr != nil {
		if _, lstatErr := os.Lstat(path); !errors.Is(resolveErr, fs.ErrNotExist) || !errors.Is(lstatErr, fs.ErrNotExist) {
			return nil, fmt.Errorf("stack lock: resolve database path %s: %w", path, resolveErr)
		}
		lockPath = path
	}
	// O_NOFOLLOW: a symlinked lock file would let Truncate empty its target.
	f, err := os.OpenFile(lockPath+".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		defer f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("stack lock %s.lock: %w", lockPath, err)
		}
		holder, _ := io.ReadAll(f)
		note := strings.TrimSpace(string(holder))
		if note == "" {
			note = "holder note not yet written"
		}
		return nil, fmt.Errorf("database %s is held by another stack: %s", path, note)
	}
	note := fmt.Sprintf("pid %d, address %s, started %s\n", os.Getpid(), addr, time.Now().UTC().Format(time.RFC3339))
	if err := f.Truncate(0); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.WriteAt([]byte(note), 0); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
