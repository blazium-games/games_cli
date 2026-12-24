//go:build unix

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// platformLoginProtector keeps the key as is: on unix it is protected by
// being a 0600 file owned by the user in a 0700 directory.
func platformLoginProtector() loginProtector {
	return loginProtector{
		kind:      "file-permissions",
		protect:   func(plain, _ []byte) ([]byte, error) { return append([]byte(nil), plain...), nil },
		unprotect: func(blob, _ []byte) ([]byte, error) { return append([]byte(nil), blob...), nil },
	}
}

// loginCheckPrivateDir refuses a symlink, a non-directory or a directory owned
// by someone else, and tightens the user's own directory to 0700.
func loginCheckPrivateDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to use %s: it is a symlink", dir)
	}
	if !st.IsDir() {
		return fmt.Errorf("refusing to use %s: it is not a directory", dir)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("refusing to use %s: it is owned by another user", dir)
	}
	if st.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("could not make %s private: %w", dir, err)
		}
	}
	return nil
}

func loginPrivateFile(f *os.File) error {
	return f.Chmod(0o600)
}

// loginReadPrivateFile reads a saved login without following a symlink, and
// only if it is a single-link regular file owned by the user with no group or
// other permissions.
func loginReadPrivateFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if st, lerr := os.Lstat(path); lerr == nil && st.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing to read %s: it is a symlink", path)
		}
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing to read %s: not a regular file", path)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) != os.Geteuid() {
		return nil, fmt.Errorf("refusing to read %s: it is owned by another user", path)
	}
	if uint64(sys.Nlink) != 1 {
		return nil, fmt.Errorf("refusing to read %s: it has more than one link", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("refusing to read %s: other users can access it (mode %04o, needs 0600)", path, st.Mode().Perm())
	}
	if st.Size() > loginMaxFile {
		return nil, fmt.Errorf("refusing to read %s: it is too large", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, loginMaxFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > loginMaxFile {
		return nil, fmt.Errorf("refusing to read %s: it is too large", path)
	}
	return b, nil
}

// openBrowserURL starts the desktop's URL opener with the checked URL as a
// single argument. No shell is involved.
func openBrowserURL(u string) error {
	if err := checkLoginBrowserURL(u); err != nil {
		return err
	}
	prog := "/usr/bin/open"
	if runtime.GOOS != "darwin" {
		p, err := exec.LookPath("xdg-open")
		if err != nil {
			return err
		}
		prog = p
	}
	cmd := exec.Command(prog, u)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
