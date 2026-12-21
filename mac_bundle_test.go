package main

import (
	"archive/zip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeTree(t *testing.T, root string, files map[string]string) []string {
	t.Helper()
	var paths []string
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

func TestZipKeepsAMacAppWhole(t *testing.T) {
	for name, c := range map[string]struct {
		files []string
		want  string
	}{
		"one app":            {[]string{"out/Sharks.app/Contents/Info.plist", "out/Sharks.app/Contents/MacOS/Sharks"}, "Sharks.app/Contents/Info.plist,Sharks.app/Contents/MacOS/Sharks"},
		"only the binary":    {[]string{"out/Sharks.app/Contents/MacOS/Sharks"}, "Sharks.app/Contents/MacOS/Sharks"},
		"app and a readme":   {[]string{"out/README.txt", "out/Sharks.app/Contents/MacOS/Sharks"}, "README.txt,Sharks.app/Contents/MacOS/Sharks"},
		"app in an app":      {[]string{"out/A.app/Contents/Helpers/B.app/Contents/MacOS/B"}, "A.app/Contents/Helpers/B.app/Contents/MacOS/B"},
		"folder named .app":  {[]string{"mygame.app/build/game.exe", "mygame.app/build/data.pck"}, "data.pck,game.exe"},
		"no app":             {[]string{"out/linux/game.x86_64", "out/linux/data/a.pck"}, "data/a.pck,game.x86_64"},
		"project in an .app": {[]string{"site.app/out/Sharks.app/Contents/MacOS/Sharks"}, "Sharks.app/Contents/MacOS/Sharks"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			tree := map[string]string{}
			for _, f := range c.files {
				tree[f] = "x"
			}
			got, err := zipEntryNames(writeTree(t, root, tree))
			if err != nil {
				t.Fatal(err)
			}
			sort.Strings(got)
			if strings.Join(got, ",") != c.want {
				t.Fatalf("got %v, want %s", got, c.want)
			}
		})
	}
}

func TestZipMarksProgramsExecutable(t *testing.T) {
	root := t.TempDir()
	files := writeTree(t, root, map[string]string{
		"elf":        "\x7fELF\x02\x01\x01\x00rest",
		"macho":      "\xcf\xfa\xed\xfe\x07\x00\x00\x01rest",
		"universal":  "\xca\xfe\xba\xbe\x00\x00\x00\x02rest",
		"run.sh":     "#!/bin/sh\n./game\n",
		"Main.class": "\xca\xfe\xba\xbe\x00\x00\x00\x34rest",
		"data.pck":   "GDPCdata",
		"empty":      "",
	})
	out := filepath.Join(t.TempDir(), "out.zip")
	if err := CreateZip(out, files); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	want := map[string]bool{"elf": true, "macho": true, "universal": true, "run.sh": true}
	if len(zr.File) != len(files) {
		t.Fatalf("%d entries, want %d", len(zr.File), len(files))
	}
	for _, f := range zr.File {
		if got := f.Mode().Perm()&0o111 == 0o111; got != want[f.Name] {
			t.Errorf("%s executable = %v, want %v", f.Name, got, want[f.Name])
		}
		st, err := os.Stat(filepath.Join(root, f.Name))
		if err != nil || uint64(st.Size()) != f.UncompressedSize64 {
			t.Errorf("%s was not copied whole", f.Name)
		}
	}
}

func shrinkQueuePause(t *testing.T) {
	t.Helper()
	pause, wait := scanQueuePause, scanQueueWait
	scanQueuePause, scanQueueWait = time.Millisecond, 5*time.Second
	t.Cleanup(func() { scanQueuePause, scanQueueWait = pause, wait })
}

func TestSmallUploadWaitsForTheScanQueue(t *testing.T) {
	shrinkQueuePause(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch n := calls.Add(1); {
		case n <= 6: // more than withRetry's own tries
			writeEnvelope(w, 429, nil, 4292, "this account already has uploads waiting for a scan", nil)
		case n == 7:
			writeEnvelope(w, 503, nil, 5032, "the upload scan queue is full", nil)
		default:
			writeEnvelope(w, 201, map[string]any{"file_uid": "f1", "status": "clean"}, 0, "", nil)
		}
	}))
	defer srv.Close()
	p := filepath.Join(t.TempDir(), "a.zip")
	if err := os.WriteFile(p, []byte("zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewClient(srv.URL, "tok", "sekrit")
	data, err := uploadBuildFile(c, buildFileUpload{Path: p, Size: 3, Checksum: "sha256:x", BuildID: "b", Platform: PlatformSpec{OS: "macos", Arch: "universal", Channel: "dev"}})
	if err != nil || data["file_uid"] != "f1" {
		t.Fatalf("data=%v err=%v", data, err)
	}
	if calls.Load() != 8 {
		t.Fatalf("%d calls, want 8", calls.Load())
	}
}

func TestScanQueueWaitEnds(t *testing.T) {
	shrinkQueuePause(t)
	scanQueueWait = 20 * time.Millisecond
	_, err := waitForScanQueue(func() (map[string]any, error) {
		return nil, &apiError{Status: 429, Code: 4292, Message: "busy"}
	})
	if !scanQueueBusy(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestChunkedUploadWaitsForTheScanQueue(t *testing.T) {
	shrinkUploads(t, 1<<10, 64<<10)
	shrinkQueuePause(t)
	fu := &fakeUploader{busyLast: 9}
	srv := httptest.NewServer(fu)
	defer srv.Close()
	const size = 150_000
	path, sum := randomFile(t, size)
	data, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: size, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	if err != nil {
		t.Fatal(err)
	}
	if data["file_uid"] != "file-2" || fu.sessions != 1 || len(fu.data) != size {
		t.Fatalf("data=%v sessions=%d bytes=%d; the file should be sent once", data, fu.sessions, len(fu.data))
	}
}
