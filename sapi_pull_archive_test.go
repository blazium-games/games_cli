package main

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type packEntry struct {
	name, body string
	size       uint64 // what the archive claims, when it is not the real size
	mode       os.FileMode
}

func writeRawZip(t *testing.T, path string, entries []packEntry) {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		var packed bytes.Buffer
		fw, _ := flate.NewWriter(&packed, flate.BestCompression)
		_, _ = fw.Write([]byte(e.body))
		_ = fw.Close()
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate, CRC32: crc32.ChecksumIEEE([]byte(e.body)),
			CompressedSize64: uint64(packed.Len()), UncompressedSize64: uint64(len(e.body))}
		if e.size != 0 {
			h.UncompressedSize64 = e.size
		}
		if e.mode != 0 {
			h.SetMode(e.mode)
		}
		out, err := w.CreateRaw(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := out.Write(packed.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Each pack is refused with a reason and leaves nothing behind, inside or outside the folder.
func TestExtractSapiPackOddArchives(t *testing.T) {
	const allowed, twice = "is not allowed", "two files with the same name"
	onWindows, onFolding := "", ""
	if runtime.GOOS == "windows" {
		onWindows = "cannot be used on Windows"
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		onFolding = twice
	}
	many := make([]packEntry, sapiPullMaxFiles+1)
	for i := range many {
		many[i].name = fmt.Sprintf("f%d.luau", i)
	}
	for _, tc := range []struct {
		name, reason string
		entries      []packEntry
	}{
		{"parent folder", allowed, []packEntry{{name: "a/../../x.luau"}}},
		{"parent folder with backslashes", allowed, []packEntry{{name: `..\x.luau`}}},
		{"absolute", allowed, []packEntry{{name: "/x.luau"}}},
		{"drive letter", allowed, []packEntry{{name: "C:/x.luau"}}},
		{"second stream", allowed, []packEntry{{name: "a.txt:x.luau"}}},
		{"device", onWindows, []packEntry{{name: "a.luau"}, {name: "CON.luau"}}},
		{"device folder", onWindows, []packEntry{{name: "a.luau"}, {name: "nul/x.luau"}}},
		{"folder with a dot at the end", onWindows, []packEntry{{name: "a./x.luau"}}},
		{"folder with a space at the end", onWindows, []packEntry{{name: "a /x.luau"}}},
		{"same name twice", twice, []packEntry{{name: "a.luau", body: "1"}, {name: "a.luau", body: "2"}}},
		{"same name in other letters", onFolding, []packEntry{{name: "a.luau", body: "1"}, {name: "A.luau", body: "2"}}},
		{"larger than it says", "damaged", []packEntry{{name: "a.luau", body: strings.Repeat("x", 5000), size: 5}}},
		{"smaller than it says", "damaged", []packEntry{{name: "a.luau", body: "x", size: 5000}}},
		{"huge", "larger than", []packEntry{{name: "a.luau", body: "x", size: sapiPullMaxBytes + 1}}},
		{"sizes that overflow", "larger than", []packEntry{{name: "a.luau", body: "x"}, {name: "b.luau", body: "x", size: 1<<64 - 1}}},
		{"many files", "more than", many},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			pack, dir := filepath.Join(root, "pack.zip"), filepath.Join(root, "in")
			writeRawZip(t, pack, tc.entries)
			_, err := extractSapiPack(pack, dir, true)
			if tc.reason == "" {
				if err != nil {
					t.Fatalf("refused here: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("got %v, want a reason with %q", err, tc.reason)
			}
			var left []string
			_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() && path != pack {
					left = append(left, path)
				}
				return nil
			})
			if len(left) > 0 {
				t.Fatalf("files were left: %v", left)
			}
		})
	}
}

// A link in a pack becomes a small text file, never a link.
func TestExtractSapiPackMakesNoLinks(t *testing.T) {
	root := t.TempDir()
	pack, dir := filepath.Join(root, "pack.zip"), filepath.Join(root, "in")
	writeRawZip(t, pack, []packEntry{{name: "link.luau", body: "../..", mode: os.ModeSymlink | 0o777}})
	if _, err := extractSapiPack(pack, dir, false); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "link.luau")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("%v, %v", fi, err)
	}
}
