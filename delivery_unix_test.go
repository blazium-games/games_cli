//go:build !windows

package main

import (
	"os"
	"testing"
)

func protectFixture(t *testing.T, path string) {
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
}
