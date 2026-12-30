//go:build !windows

package main

func readStoreFile(path string) ([]byte, error) {
	return loginReadPrivateFile(path)
}
