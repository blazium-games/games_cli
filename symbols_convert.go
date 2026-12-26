package main

import (
	"archive/zip"
	"bytes"
	"context"
	"debug/elf"
	"debug/macho"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Debug files are converted here, on the developer's computer, with Mozilla's
// dump_syms. Only the finished .sym files are uploaded.

const (
	dumpSymsTimeout  = 30 * time.Minute
	dumpSymsHelp     = "install it with \"cargo install dump_syms\" or from https://github.com/mozilla/dump_syms/releases, then run this again (chauffeur symbols also takes --dump-syms <path>)"
	debugFormatsText = "a .sym file, a .pdb, a .dSYM, an unstripped Linux or Android binary, a .zip of these, or a directory"
)

var (
	errStripped    = errors.New("it has no debug information; was it stripped?")
	debugSuffixRe  = regexp.MustCompile(`(?i)\.(debugsymbols|debug|dbg|sym)$`)
	dumpSymsArches = map[macho.Cpu]string{macho.CpuAmd64: "x86_64", macho.CpuArm64: "arm64", macho.CpuArm: "arm", macho.Cpu386: "x86"}
)

// debugFile is one file for dump_syms. Arch is set for a file with several.
type debugFile struct {
	Path, Arch string
}

// debugFormat tells the format from the first bytes, not from the name: Android
// and macOS debug files have no fixed extension.
func debugFormat(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("Microsoft C/C++ MSF 7.00")):
		return "pdb"
	case bytes.HasPrefix(head, []byte(elf.ELFMAG)):
		return "elf"
	case bytes.HasPrefix(head, []byte{0xcf, 0xfa, 0xed, 0xfe}), bytes.HasPrefix(head, []byte{0xce, 0xfa, 0xed, 0xfe}):
		return "macho"
	case bytes.HasPrefix(head, []byte{0xca, 0xfe, 0xba, 0xbe}):
		return "fat"
	}
	return ""
}

func readHead(r io.Reader) ([]byte, error) {
	head := make([]byte, 32)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return head[:n], nil
}

// debugFilesIn lists what dump_syms has to read in one file. It is empty when
// the file is no debug file, and errStripped when it is one without content.
func debugFilesIn(p string) ([]debugFile, error) {
	in, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	head, err := readHead(in)
	in.Close()
	if err != nil {
		return nil, err
	}
	switch debugFormat(head) {
	case "pdb":
		return []debugFile{{Path: p}}, nil
	case "elf":
		f, err := elf.Open(p)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if f.Type == elf.ET_REL {
			return nil, nil // an object file of the compiler
		}
		for _, name := range []string{".debug_info", ".zdebug_info", ".symtab"} {
			if s := f.Section(name); s != nil && s.Type != elf.SHT_NOBITS {
				return []debugFile{{Path: p}}, nil
			}
		}
		return nil, errStripped
	case "macho":
		f, err := macho.Open(p)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return machoDebugFile(p, f, "")
	case "fat":
		f, err := macho.OpenFat(p)
		if err != nil {
			return nil, nil // a Java class starts with the same bytes
		}
		defer f.Close()
		var out []debugFile
		for _, a := range f.Arches {
			arch := dumpSymsArches[a.Cpu]
			if arch == "" {
				continue
			}
			if one, err := machoDebugFile(p, a.File, arch); err == nil {
				out = append(out, one...)
			}
		}
		if len(out) == 0 {
			return nil, errStripped
		}
		return out, nil
	}
	return nil, nil
}

func machoDebugFile(p string, f *macho.File, arch string) ([]debugFile, error) {
	if f.Type == macho.TypeObj {
		return nil, nil
	}
	if f.Section("__debug_info") == nil && f.Section("__zdebug_info") == nil {
		return nil, errStripped
	}
	return []debugFile{{Path: p, Arch: arch}}, nil
}

// findSymbolFiles walks a directory for .sym files and debug files.
func findSymbolFiles(dir string) (syms []string, debug []debugFile, err error) {
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		isSym := strings.EqualFold(filepath.Ext(p), ".sym")
		if !d.Type().IsRegular() {
			if isSym {
				syms = append(syms, p) // zipping refuses it with a clear message
			}
			return nil
		}
		// A file that cannot be read as a debug file is not one we need.
		found, _ := debugFilesIn(p)
		switch {
		case len(found) > 0:
			debug = append(debug, found...)
		case isSym:
			syms = append(syms, p)
		}
		return nil
	})
	return syms, debug, err
}

// convertDebugFiles runs dump_syms for each file and returns the .sym files in
// a new temporary directory. When strict is false, a file that dump_syms cannot
// read is named and left out, as long as another one worked.
func convertDebugFiles(files []debugFile, strict bool) ([]string, func(), error) {
	bin, err := findDumpSyms()
	if err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "chauffeur-dump-syms-*")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	var syms []string
	var last error
	for i, f := range files {
		logf("Reading debug information of %s...\n", filepath.Base(f.Path))
		// The number keeps files apart that share a name, such as one library
		// for two processors.
		out := filepath.Join(dir, strconv.Itoa(i)+".sym")
		if err := runDumpSyms(bin, f, out); err != nil {
			if strict {
				cleanup()
				return nil, nil, err
			}
			logf("Left out: %v\n", err)
			last = err
			continue
		}
		syms = append(syms, out)
	}
	if len(syms) == 0 {
		cleanup()
		return nil, nil, last
	}
	return syms, cleanup, nil
}

// dumpSymsPath is the --dump-syms flag.
var dumpSymsPath string

func findDumpSyms() (string, error) {
	if dumpSymsPath != "" {
		st, err := os.Stat(dumpSymsPath)
		if err != nil || st.IsDir() {
			return "", usageErrorf("--dump-syms: %s is not a program", dumpSymsPath)
		}
		return filepath.Abs(dumpSymsPath)
	}
	bin, err := exec.LookPath("dump_syms")
	if err != nil {
		return "", usageErrorf("this debug file has to be converted, and dump_syms was not found: %s", dumpSymsHelp)
	}
	return bin, nil
}

func runDumpSyms(bin string, f debugFile, out string) error {
	src, err := filepath.Abs(f.Path) // a relative name may start with a dash
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), dumpSymsTimeout)
	defer cancel()
	args := []string{"--inlines", "-o", out}
	if f.Arch != "" {
		args = append(args, "--arch", f.Arch)
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, append(args, src)...)
	cmd.Stderr = &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return usageErrorf("dump_syms needed more than %d minutes for %s", int(dumpSymsTimeout.Minutes()), f.Path)
	}
	if err != nil {
		return usageErrorf("dump_syms could not read %s: %s", f.Path, lastLine(stderr.String(), err))
	}
	if st, err := os.Stat(out); err != nil || st.Size() == 0 {
		return usageErrorf("dump_syms found no symbols in %s", f.Path)
	}
	return fixModuleName(out)
}

func lastLine(text string, err error) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	line := []rune(strings.TrimSpace(lines[len(lines)-1]))
	switch {
	case len(line) == 0:
		return err.Error()
	case len(line) > 300:
		return string(line[:300]) + "..."
	}
	return string(line)
}

// fixModuleName takes the ending of a separate debug file off the MODULE line.
// A crash names the program that ran, game.x86_64, not game.x86_64.debug.
func fixModuleName(sym string) error {
	h, err := readSymHeader(sym)
	if err != nil {
		return err
	}
	name := debugSuffixRe.ReplaceAllString(h.Module, "")
	if name == h.Module || name == "" {
		return nil
	}
	in, err := os.Open(sym)
	if err != nil {
		return err
	}
	defer in.Close()
	if _, err := in.Seek(int64(h.Length), io.SeekStart); err != nil {
		return err
	}
	tmp := sym + ".tmp"
	w, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "MODULE %s %s %s %s\n", h.OS, h.Arch, h.DebugID, name)
	if err == nil {
		_, err = io.Copy(w, in)
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	in.Close() // Windows cannot replace an open file
	if err != nil {
		return err
	}
	return os.Rename(tmp, sym)
}

// dropDoubles leaves out a converted file when there is a .sym for the same
// module and debug id already.
func dropDoubles(given, converted []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, p := range append(append([]string{}, given...), converted...) {
		h, err := readSymHeader(p)
		if err != nil {
			return nil, err
		}
		key := strings.ToUpper(h.DebugID) + " " + h.Module
		if !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	return out, nil
}

// extractDebugZip unpacks the debug files of a zip that has no Breakpad .sym
// file, such as Android's native-debug-symbols.zip. The directory is empty text
// when there are none.
func extractDebugZip(zipPath string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", usageErrorf("%s is not a readable zip: %v", zipPath, err)
	}
	defer zr.Close()
	var found []*zip.File
	for _, e := range zr.File {
		if !e.Mode().IsRegular() {
			continue
		}
		r, err := e.Open()
		if err != nil {
			return "", usageErrorf("%s in %s cannot be read: %v", e.Name, zipPath, err)
		}
		head, err := readHead(r)
		r.Close()
		if err != nil {
			return "", usageErrorf("%s in %s cannot be read: %v", e.Name, zipPath, err)
		}
		if debugFormat(head) != "" {
			found = append(found, e)
		} else if strings.EqualFold(path.Ext(e.Name), ".sym") {
			return "", nil // ready Breakpad files: the zip is sent as it is
		}
	}
	if len(found) == 0 {
		return "", nil
	}
	if len(found) > maxSymbolsPerUpload {
		return "", usageErrorf("%s has more than %d debug files; split it", zipPath, maxSymbolsPerUpload)
	}
	dir, err := os.MkdirTemp("", "chauffeur-debug-files-*")
	if err != nil {
		return "", err
	}
	if err := unzipDebugFiles(zipPath, found, dir); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func unzipDebugFiles(zipPath string, entries []*zip.File, dir string) error {
	left := int64(maxDebugZipBytes)
	for i, e := range entries {
		// Only the last part of the name is used, inside a folder of our own.
		name := path.Base(strings.ReplaceAll(e.Name, `\`, "/"))
		if !symbolModuleRe.MatchString(strings.ReplaceAll(name, " ", "_")) || strings.Contains(name, "..") {
			return usageErrorf("%s has a file with an unusable name: %q", zipPath, e.Name)
		}
		sub := filepath.Join(dir, strconv.Itoa(i))
		if err := os.Mkdir(sub, 0o700); err != nil {
			return err
		}
		n, err := unzipTo(e, filepath.Join(sub, name), left)
		if err != nil {
			return usageErrorf("%s in %s cannot be unpacked: %v", e.Name, zipPath, err)
		}
		if left -= n; left < 0 {
			return usageErrorf("the debug files in %s add up to more than %s", zipPath, sizeText(maxDebugZipBytes))
		}
	}
	return nil
}

func unzipTo(e *zip.File, dst string, limit int64) (int64, error) {
	r, err := e.Open()
	if err != nil {
		return 0, err
	}
	defer r.Close()
	w, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(w, io.LimitReader(r, limit+1))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return n, err
}
