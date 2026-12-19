//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// openNoSymlink opens the regular file at name for reading. A reparse point
// (symlink or junction) at name, or at any directory between the starting
// directory and name, is refused rather than followed. A name inside the
// working directory starts there, since the developer chose it; any other name
// is checked from its volume root. Each directory on the way is held open
// without FILE_SHARE_DELETE until the file is open, so none of them can be
// renamed or replaced by a link in between. Read and upload from the returned
// handle instead of opening name again.
func openNoSymlink(name string) (*os.File, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return nil, err
	}
	start := filepath.VolumeName(abs) + `\`
	rel := strings.TrimPrefix(abs, start)
	if wd, err := os.Getwd(); err == nil {
		if r, err := filepath.Rel(wd, abs); err == nil && filepath.IsLocal(r) {
			start, rel = wd, r
		}
	}
	parts := strings.FieldsFunc(rel, func(r rune) bool { return r == '\\' || r == '/' })
	if len(parts) == 0 {
		return nil, errNotRegular(name)
	}
	var held []syscall.Handle
	defer func() {
		for _, h := range held {
			syscall.CloseHandle(h)
		}
	}()
	cur := start
	for _, p := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, p)
		h, info, err := openNoReparse(cur, syscall.FILE_FLAG_BACKUP_SEMANTICS)
		if err != nil {
			if err == errReparse {
				return nil, errSymlinkComponent(name, cur)
			}
			return nil, &os.PathError{Op: "open", Path: name, Err: err}
		}
		held = append(held, h)
		if info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return nil, &os.PathError{Op: "open", Path: name, Err: syscall.ENOTDIR}
		}
	}
	h, info, err := openNoReparse(filepath.Join(cur, parts[len(parts)-1]), 0)
	if err != nil {
		if err == errReparse {
			return nil, errSymlinkComponent(name, name)
		}
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
		syscall.CloseHandle(h)
		return nil, errNotRegular(name)
	}
	if ft, err := syscall.GetFileType(h); err != nil || ft != syscall.FILE_TYPE_DISK {
		syscall.CloseHandle(h)
		return nil, errNotRegular(name)
	}
	return os.NewFile(uintptr(h), name), nil
}

var errReparse = errors.New("reparse point")

// openNoReparse opens p itself, not what a reparse point there names, and
// refuses it if it is one.
func openNoReparse(p string, flags uint32) (syscall.Handle, *syscall.ByHandleFileInformation, error) {
	ptr, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return 0, nil, err
	}
	h, err := syscall.CreateFile(ptr, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING,
		syscall.FILE_FLAG_OPEN_REPARSE_POINT|flags, 0)
	if err != nil {
		return 0, nil, err
	}
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		syscall.CloseHandle(h)
		return 0, nil, err
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		syscall.CloseHandle(h)
		return 0, nil, errReparse
	}
	return h, &info, nil
}
