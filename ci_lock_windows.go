package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

func ciLock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		return nil, fmt.Errorf("cannot lock the runner. Check for another watcher for this game: %w", err)
	}
	return func() { f.Close() }, nil
}
