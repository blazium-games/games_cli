package main

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// guidText writes 16 bytes the way crash dumps and Breakpad do.
func guidText(b []byte) string {
	return fmt.Sprintf("%08X%04X%04X%X", binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint16(b[4:]), binary.LittleEndian.Uint16(b[6:]), b[8:16])
}

// programDebugID reads the debug ID from the program itself, without dump_syms.
// A crash dump of this program carries the same ID.
func programDebugID(t *testing.T, program string) string {
	t.Helper()
	b, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(b, []byte("MZ")) {
		i := bytes.Index(b, []byte("RSDS"))
		if i < 0 || i+24 > len(b) {
			t.Fatal("the program has no CodeView record")
		}
		return guidText(b[i+4:]) + fmt.Sprintf("%X", binary.LittleEndian.Uint32(b[i+20:]))
	}
	if f, err := macho.NewFile(bytes.NewReader(b)); err == nil {
		// LC_UUID stores the program UUID in display order. Breakpad appends age zero.
		for _, load := range f.Loads {
			raw := load.Raw()
			if len(raw) == 24 && f.ByteOrder.Uint32(raw) == 0x1b {
				return fmt.Sprintf("%X0", raw[8:24])
			}
		}
		t.Fatal("the Mach-O program has no UUID")
	}
	f, err := elf.NewFile(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	s := f.Section(".note.gnu.build-id")
	if s == nil {
		t.Fatal("the program has no build ID")
	}
	note, err := s.Data()
	if err != nil || len(note) < 32 {
		t.Fatalf("build ID note: %d bytes, %v", len(note), err)
	}
	return guidText(note[16:]) + "0"
}

// TestSymbolsWithRealDumpSyms runs "chauffeur symbols" with Mozilla's dump_syms
// on a program that .github/workflows/symbol-formats.yml compiled. The server is
// a stand-in; nothing reaches the live service.
func TestSymbolsWithRealDumpSyms(t *testing.T) {
	tool, dir, program := os.Getenv("CHAUFFEUR_REAL_DUMP_SYMS"), os.Getenv("CHAUFFEUR_REAL_DIR"), os.Getenv("CHAUFFEUR_REAL_PROGRAM")
	if tool == "" {
		t.Skip("CHAUFFEUR_REAL_DUMP_SYMS is not set")
	}
	wantID := programDebugID(t, filepath.Join(dir, program))
	source, err := os.ReadFile(filepath.Join("testdata", "symbols", "tiny.c"))
	if err != nil {
		t.Fatal(err)
	}
	const build = "5f1c2d3e-0000-4000-8000-000000000000"
	uploads := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tool/upload/symbols" || r.FormValue("build_id") != build {
			t.Errorf("unexpected request %s for build %q", r.URL.Path, r.FormValue("build_id"))
			http.NotFound(w, r)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		p := filepath.Join(t.TempDir(), "up.zip")
		out, _ := os.Create(p)
		io.Copy(out, f)
		out.Close()
		for name, text := range zippedSyms(t, &symbolUpload{Path: p}) {
			uploads[name] = text
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"build_id": build, "count": len(uploads)}})
	}))
	defer srv.Close()
	run := func(file string) (string, error) {
		clear(uploads)
		env := map[string]string{"BLAZIUM_ACCESS_TOKEN": "test", "BLAZIUM_SECRET_KEY": "test", "BLAZIUM_API_URL": srv.URL, "BLAZIUM_UPLOAD_URL": srv.URL}
		return runCLI(t, env, "symbols", "--build-id", build, "--dump-syms", tool, filepath.Join(dir, file))
	}

	// CHAUFFEUR_REAL_CASES lists "file=module name" pairs, separated by |.
	for _, pair := range strings.Split(os.Getenv("CHAUFFEUR_REAL_CASES"), "|") {
		file, module, _ := strings.Cut(pair, "=")
		t.Run(file, func(t *testing.T) {
			out, err := run(file)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			sym, ok := uploads[module]
			if !ok || len(uploads) != 1 {
				t.Fatalf("no module %q in the upload: %d files\n%s", module, len(uploads), out)
			}
			first, _, _ := strings.Cut(sym, "\n")
			t.Logf("%s", first)
			if h := strings.SplitN(strings.TrimSpace(first), " ", 5); len(h) != 5 || h[2] != "x86_64" || h[3] != wantID {
				t.Fatalf("header %q, want the ID %s of the program", first, wantID)
			}
			for _, fn := range []string{"inner", "outer"} {
				line := bytes.Count(source[:bytes.Index(source, []byte("line "+fn))], []byte("\n")) + 1
				if !functionHasLine(sym, "chauffeur_"+fn, line) {
					t.Errorf("chauffeur_%s has no record for line %d", fn, line)
				}
			}
			if !strings.Contains(sym, "tiny.c") {
				t.Error("the source file is not named")
			}
		})
	}
	if stripped := os.Getenv("CHAUFFEUR_REAL_STRIPPED"); stripped != "" {
		_, err := run(stripped)
		if exitCode(err) != exitUsage || !strings.Contains(err.Error(), "stripped") || len(uploads) != 0 {
			t.Fatalf("stripped program: %v, %d uploads", err, len(uploads))
		}
	}
}

// functionHasLine looks for "address size line file" below the FUNC of name.
func functionHasLine(sym, name string, line int) bool {
	inside := false
	for _, l := range strings.Split(sym, "\n") {
		f := strings.Fields(l)
		switch {
		case len(f) == 0:
		case f[0] == "FUNC":
			inside = strings.Contains(l, name)
		case inside && len(f) == 4 && f[2] == strconv.Itoa(line):
			return true
		}
	}
	return false
}
