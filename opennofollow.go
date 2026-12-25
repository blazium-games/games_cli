//go:build unix || windows

package main

import "fmt"

func errSymlinkComponent(path, name string) error {
	if name == path {
		return fmt.Errorf("refusing symlink %s", path)
	}
	return fmt.Errorf("refusing %s: %s is a symlink", path, name)
}

func errNotRegular(path string) error {
	return fmt.Errorf("%s is not a regular file", path)
}
