//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// platformLoginProtector seals the key with DPAPI for the current Windows user.
// The entropy ties each sealed blob to one --game.
func platformLoginProtector() loginProtector {
	return loginProtector{kind: "dpapi", protect: dpapiProtect, unprotect: dpapiUnprotect}
}

func dpapiBlob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

// dpapiTake copies a DPAPI output buffer, wipes it and frees it.
func dpapiTake(out *windows.DataBlob) []byte {
	if out.Data == nil {
		return nil
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	src := unsafe.Slice(out.Data, out.Size)
	b := make([]byte, len(src))
	copy(b, src)
	clear(src)
	return b
}

func dpapiProtect(plain, entropy []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("nothing to protect")
	}
	var out windows.DataBlob
	if err := windows.CryptProtectData(dpapiBlob(plain), nil, dpapiBlob(entropy), 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("protecting the upload login with Windows DPAPI: %w", err)
	}
	return dpapiTake(&out), nil
}

func dpapiUnprotect(blob, entropy []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errors.New("nothing to unprotect")
	}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(dpapiBlob(blob), nil, dpapiBlob(entropy), 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, fmt.Errorf("opening the upload login with Windows DPAPI: %w", err)
	}
	return dpapiTake(&out), nil
}

// loginCheckPrivateDir refuses a symlink, junction or other reparse point and
// anything that is not a directory. The folder sits in the user's own
// AppData, and the key inside is sealed with DPAPI.
func loginCheckPrivateDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if isReparsePoint(st) {
		return fmt.Errorf("refusing to use %s: it is a symlink or junction", dir)
	}
	if !st.IsDir() {
		return fmt.Errorf("refusing to use %s: it is not a directory", dir)
	}
	return nil
}

func loginPrivateFile(f *os.File) error {
	return nil
}

// loginReadPrivateFile refuses a reparse point or non-regular file, and checks
// that the opened file is the one that was checked.
func loginReadPrivateFile(path string) ([]byte, error) {
	return readLoginFileChecked(path, nil)
}

func readLoginFileChecked(path string, verify func(*os.File) bool) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if isReparsePoint(st) {
		return nil, fmt.Errorf("refusing to read %s: it is a symlink or junction", path)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing to read %s: not a regular file", path)
	}
	if st.Size() > loginMaxFile {
		return nil, fmt.Errorf("refusing to read %s: it is too large", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(st, got) {
		return nil, fmt.Errorf("refusing to read %s: it changed while it was opened", path)
	}
	if verify != nil && !verify(f) {
		return nil, errInvalidDistribution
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

// openBrowserURL hands the checked URL to the shell's URL handler through
// rundll32.exe from the system directory, as one argument, with no command
// interpreter.
func openBrowserURL(u string) error {
	if err := checkLoginBrowserURL(u); err != nil {
		return err
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(sys, "rundll32.exe"), "url.dll,FileProtocolHandler", u)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
