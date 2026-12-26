package main

import (
	"archive/zip"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The test program stands in for dump_syms when this variable is set. The real
// tool is tested in symbols_real_test.go.
const fakeDumpSymsEnv = "CHAUFFEUR_FAKE_DUMP_SYMS"

func init() {
	if os.Getenv(fakeDumpSymsEnv) == "" {
		return
	}
	src, out := os.Args[len(os.Args)-1], ""
	for i, a := range os.Args {
		if a == "-o" {
			out = os.Args[i+1]
		}
	}
	b, _ := os.ReadFile(src)
	if strings.Contains(string(b), "broken") {
		fmt.Fprintln(os.Stderr, "first line\ncannot parse the file")
		os.Exit(1)
	}
	sum := 0
	for _, c := range string(b) {
		sum += int(c)
	}
	text := fmt.Sprintf("MODULE linux x86_64 %032X0 %s\nFILE 0 main.cpp\nFUNC 10 4 0 main\n", sum, filepath.Base(src))
	if err := os.WriteFile(out, []byte(text), 0o600); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func fakeDumpSyms(t *testing.T) {
	t.Helper()
	t.Setenv(fakeDumpSymsEnv, "1")
	old := dumpSymsPath
	dumpSymsPath = os.Args[0]
	t.Cleanup(func() { dumpSymsPath = old })
}

const pdbHead = "Microsoft C/C++ MSF 7.00\r\n\x1aDS\x00\x00\x00"

// testELF is a 64-bit file with one section of the given name.
func testELF(kind elf.Type, section, extra string) string {
	names := "\x00.shstrtab\x00" + section + "\x00"
	h := elf.Header64{Type: uint16(kind), Machine: uint16(elf.EM_X86_64), Version: 1, Shoff: 64, Ehsize: 64, Shentsize: 64, Shnum: 3, Shstrndx: 1}
	copy(h.Ident[:], elf.ELFMAG)
	h.Ident[elf.EI_CLASS], h.Ident[elf.EI_DATA], h.Ident[elf.EI_VERSION] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), 1
	var b strings.Builder
	binary.Write(&b, binary.LittleEndian, h)
	binary.Write(&b, binary.LittleEndian, elf.Section64{})
	binary.Write(&b, binary.LittleEndian, elf.Section64{Name: 1, Type: uint32(elf.SHT_STRTAB), Off: 256, Size: uint64(len(names))})
	binary.Write(&b, binary.LittleEndian, elf.Section64{Name: 11, Type: uint32(elf.SHT_PROGBITS), Off: 256, Size: 1})
	return b.String() + names + extra
}

func zippedSyms(t *testing.T, up *symbolUpload) map[string]string {
	t.Helper()
	zr, err := zip.OpenReader(up.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := map[string]string{}
	for _, e := range zr.File {
		r, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		line, _, _ := strings.Cut(string(b), "\n")
		out[strings.SplitN(line, " ", 5)[4]] = string(b)
	}
	if len(out) != len(zr.File) || !strings.HasSuffix(up.Path, ".zip") {
		t.Fatalf("%d names in %d files of %s", len(out), len(zr.File), up.Path)
	}
	return out
}

func leftovers(t *testing.T) func() {
	t.Helper()
	tmp := t.TempDir()
	for _, k := range []string{"TMP", "TEMP", "TMPDIR"} {
		t.Setenv(k, tmp)
	}
	return func() {
		t.Helper()
		if rest, _ := os.ReadDir(tmp); len(rest) != 0 {
			t.Fatalf("temporary files were left: %v", rest)
		}
	}
}

func TestDebugFilesAreConverted(t *testing.T) {
	fakeDumpSyms(t)
	check := leftovers(t)
	dir := t.TempDir()
	for file, module := range map[string]string{
		"My Game.pdb":            "My Game.pdb",
		"game.x86_64":            "game.x86_64",
		"game2.x86_64.debug":     "game2.x86_64",
		"libgodot.so.dbg":        "libgodot.so",
		"game.debugsymbols":      "game",
		"no-extension-and-a-dot": "no-extension-and-a-dot",
	} {
		content := testELF(elf.ET_DYN, ".debug_info", file)
		if strings.HasSuffix(file, ".pdb") {
			content = pdbHead
		}
		up, err := prepareSymbols(writeSym(t, filepath.Join(dir, file), content))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		syms := zippedSyms(t, up)
		if up.Count != 1 || !strings.Contains(syms[module], "\nFILE 0 main.cpp\nFUNC 10 4 0 main\n") {
			t.Fatalf("%s: count %d, %q", file, up.Count, syms)
		}
		up.cleanup()
	}
	check()
}

func TestFilesWithoutDebugInformationAreRefused(t *testing.T) {
	fakeDumpSyms(t)
	check := leftovers(t)
	dir := t.TempDir()
	for file, tc := range map[string]struct{ content, want string }{
		"stripped.so": {testELF(elf.ET_DYN, ".dynsym", ""), "stripped"},
		"broken.pdb":  {pdbHead + "broken", "cannot parse the file"},
		"object.o":    {testELF(elf.ET_REL, ".debug_info", ""), "has no symbols"},
		"notes.txt":   {"hello", "has no symbols"},
	} {
		_, err := prepareSymbols(writeSym(t, filepath.Join(dir, file), tc.content))
		if err == nil || exitCode(err) != exitUsage || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", file, err)
		}
	}
	check()
}

func TestDirectoryMixesSymAndDebugFiles(t *testing.T) {
	fakeDumpSyms(t)
	check := leftovers(t)
	dir := t.TempDir()
	writeSym(t, filepath.Join(dir, "ready", "game.sym"), symHeader)
	writeSym(t, filepath.Join(dir, "bin", "tool.pdb"), pdbHead)
	writeSym(t, filepath.Join(dir, "bin", "vc143.pdb"), pdbHead+"broken") // left out, not fatal
	writeSym(t, filepath.Join(dir, "bin", "stripped.so"), testELF(elf.ET_DYN, ".dynsym", ""))
	writeSym(t, filepath.Join(dir, "obj", "main.o"), testELF(elf.ET_REL, ".debug_info", ""))
	writeSym(t, filepath.Join(dir, "a", "lib.so"), testELF(elf.ET_DYN, ".symtab", "same"))
	writeSym(t, filepath.Join(dir, "b", "lib.so"), testELF(elf.ET_DYN, ".symtab", "same"))
	up, err := prepareSymbols(dir)
	if err != nil {
		t.Fatal(err)
	}
	syms := zippedSyms(t, up)
	if up.Count != 3 || syms["game.pdb"] != symHeader || syms["tool.pdb"] == "" || syms["lib.so"] == "" {
		t.Fatalf("count %d, %q", up.Count, syms)
	}
	up.cleanup()
	check()
}

func TestAndroidZipIsConverted(t *testing.T) {
	fakeDumpSyms(t)
	check := leftovers(t)
	write := func(files map[string]string) string {
		p := filepath.Join(t.TempDir(), "native-debug-symbols.zip")
		f, _ := os.Create(p)
		zw := zip.NewWriter(f)
		for name, content := range files {
			w, _ := zw.Create(name)
			io.WriteString(w, content)
		}
		zw.Close()
		f.Close()
		return p
	}
	// Android calls these ELF files .sym as well.
	up, err := prepareSymbols(write(map[string]string{
		"arm64-v8a/libgodot.so.sym":  testELF(elf.ET_DYN, ".symtab", "arm"),
		"../../x86_64/libother.so":   testELF(elf.ET_DYN, ".debug_info", "intel"),
		"arm64-v8a/BUNDLE-README.md": "text",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if syms := zippedSyms(t, up); up.Count != 2 || syms["libgodot.so"] == "" || syms["libother.so"] == "" {
		t.Fatalf("count %d, %q", up.Count, syms)
	}
	up.cleanup()
	// A zip of finished files is sent as it is, without dump_syms.
	ready := write(map[string]string{"a/game.sym": symHeader})
	dumpSymsPath = filepath.Join(t.TempDir(), "missing")
	if up, err := prepareSymbols(ready); err != nil || up.Path != ready || up.Count != 1 {
		t.Fatalf("%+v %v", up, err)
	}
	check()
}

func TestMissingDumpSymsSaysHowToInstallIt(t *testing.T) {
	old := dumpSymsPath
	dumpSymsPath = ""
	t.Cleanup(func() { dumpSymsPath = old })
	t.Setenv("PATH", t.TempDir())
	_, err := prepareSymbols(writeSym(t, filepath.Join(t.TempDir(), "game.pdb"), pdbHead))
	if exitCode(err) != exitUsage || !strings.Contains(err.Error(), "cargo install dump_syms") {
		t.Fatal(err)
	}
}
