//go:build unix

package main

import "golang.org/x/sys/unix"

// freeDiskBytes is the space a non-root user can still write to on the volume holding dir.
func freeDiskBytes(dir string) (int64, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), true
}
