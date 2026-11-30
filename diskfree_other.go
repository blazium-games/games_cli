//go:build !unix && !windows

package main

// freeDiskBytes is unknown on this platform, so the free-space check is skipped.
func freeDiskBytes(dir string) (int64, bool) { return 0, false }
