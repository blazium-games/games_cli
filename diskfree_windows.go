//go:build windows

package main

import "golang.org/x/sys/windows"

// freeDiskBytes is the space the caller can still write to on the volume holding dir.
func freeDiskBytes(dir string) (int64, bool) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var avail, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &total, &free); err != nil {
		return 0, false
	}
	return int64(avail), true
}
