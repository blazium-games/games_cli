//go:build unix

package main

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// openNoSymlink opens the regular file at name for reading. A symlink at name,
// or at any directory between the starting directory and name, is refused
// rather than followed, so a link committed into a project cannot pick a file
// outside it. A relative name, or an absolute one inside the working
// directory, starts at the working directory, which the developer chose; any
// other absolute name is checked from the root. Each step is opened from the
// handle of the one before it, so the returned file is the one that was
// checked: read and upload from it instead of opening name again.
func openNoSymlink(name string) (*os.File, error) {
	start, rel := ".", name
	if filepath.IsAbs(name) {
		start = "/"
		if wd, err := os.Getwd(); err == nil {
			if r, err := filepath.Rel(wd, name); err == nil && filepath.IsLocal(r) {
				start, rel = ".", r
			}
		}
	}
	var parts []string
	for _, p := range strings.Split(filepath.ToSlash(rel), "/") {
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return nil, errNotRegular(name)
	}
	if start == "/" && len(parts) > 1 {
		// A link directly under / belongs to the system, such as /tmp and /var on macOS.
		if top, err := filepath.EvalSymlinks("/" + parts[0]); err == nil {
			parts = append(strings.Split(strings.Trim(top, "/"), "/"), parts[1:]...)
		}
	}
	dirfd, err := unix.Open(start, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: start, Err: err}
	}
	defer func() { unix.Close(dirfd) }()
	for i, p := range parts[:len(parts)-1] {
		fd, err := unix.Openat(dirfd, p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			shown := path.Join(parts[:i+1]...)
			if start == "/" {
				shown = "/" + shown
			}
			return nil, explainNoFollow(dirfd, p, name, filepath.FromSlash(shown), err)
		}
		unix.Close(dirfd)
		dirfd = fd
	}
	base := parts[len(parts)-1]
	fd, err := unix.Openat(dirfd, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, explainNoFollow(dirfd, base, name, name, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "fstat", Path: name, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, errNotRegular(name)
	}
	return os.NewFile(uintptr(fd), name), nil
}

// explainNoFollow turns a failed no-follow open of p in dirfd into an error
// that says when a symlink was refused.
func explainNoFollow(dirfd int, p, name, shown string, err error) error {
	var st unix.Stat_t
	if unix.Fstatat(dirfd, p, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return errSymlinkComponent(name, shown)
	}
	return &os.PathError{Op: "open", Path: name, Err: err}
}
