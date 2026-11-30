package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fastDownloads(t *testing.T) {
	t.Helper()
	old := retryDelay
	retryDelay = func(int) time.Duration { return 0 }
	t.Cleanup(func() { retryDelay = old })
}

func sumHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func bigBody(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + i%23)
	}
	return b
}

// rangeServer serves body with Range support, like object storage does.
func rangeServer(t *testing.T, body []byte, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Secret-Key") != "" || r.Header.Get("X-Access-Token") != "" {
			t.Errorf("deploy key reached the storage host")
		}
		if hits != nil {
			hits.Add(1)
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(body))
	}))
}

func TestDownloadLargeWritesAtomicallyAndVerifies(t *testing.T) {
	body := bigBody(300_000)
	srv := rangeServer(t, body, nil)
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "out.bin")
	c := NewClient("https://api.invalid/api/v1", "tok", "sekrit")
	res, err := c.DownloadLarge(srv.URL+"/f", dest, largeOpts{Size: int64(len(body)), Checksum: "sha256:" + sumHex(body), Quiet: true, Label: "out.bin"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Verified || res.Bytes != int64(len(body)) {
		t.Fatalf("result %+v", res)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, body) {
		t.Fatal("content differs")
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Fatalf("part file left behind: %v", err)
	}
}

func TestDownloadLargeResumesFromPartFile(t *testing.T) {
	body := bigBody(200_000)
	var ranges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(body))
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "out.bin")
	if err := os.WriteFile(dest+".part", body[:70_000], 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewClient("https://api.invalid", "tok", "sekrit")
	res, err := c.DownloadLarge(srv.URL+"/f", dest, largeOpts{Checksum: sumHex(body), Quiet: true, Label: "out.bin"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Resumed || !res.Verified {
		t.Fatalf("result %+v", res)
	}
	if len(ranges) != 1 || ranges[0] != "bytes=70000-" {
		t.Fatalf("range headers: %v", ranges)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, body) {
		t.Fatal("resumed file differs")
	}
}

func TestDownloadLargeResumesAfterDroppedConnection(t *testing.T) {
	fastDownloads(t)
	body := bigBody(100_000)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body[:40_000])
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(body))
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "out.bin")
	c := NewClient("https://api.invalid", "tok", "sekrit")
	if _, err := c.DownloadLarge(srv.URL+"/f", dest, largeOpts{Checksum: sumHex(body), Quiet: true, Label: "out.bin"}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected one retry, got %d requests", calls.Load())
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, body) {
		t.Fatal("content differs after a resume")
	}
}

func TestDownloadLargeServerIgnoringRangeRestarts(t *testing.T) {
	body := bigBody(50_000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "out.bin")
	_ = os.WriteFile(dest+".part", []byte("stale-prefix"), 0o600)
	c := NewClient("https://api.invalid", "tok", "sekrit")
	if _, err := c.DownloadLarge(srv.URL+"/f", dest, largeOpts{Checksum: sumHex(body), Quiet: true, Label: "x"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, body) {
		t.Fatal("content differs")
	}
}

func TestDownloadLargeChecksumMismatchRemovesFiles(t *testing.T) {
	body := bigBody(10_000)
	srv := rangeServer(t, body, nil)
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "out.bin")
	c := NewClient("https://api.invalid", "tok", "sekrit")
	_, err := c.DownloadLarge(srv.URL+"/f", dest, largeOpts{Checksum: strings.Repeat("0", 64), Quiet: true, Label: "x"})
	var ie *integrityError
	if !errors.As(err, &ie) {
		t.Fatalf("want an integrity error, got %v", err)
	}
	if exitCode(err) != exitAPI {
		t.Fatalf("exit code %d", exitCode(err))
	}
	for _, p := range []string{dest, dest + ".part"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s should not exist", p)
		}
	}
}

func TestDownloadLargeKeepsExistingFileWhenVerificationFails(t *testing.T) {
	srv := rangeServer(t, bigBody(1000), nil)
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "out.bin")
	_ = os.WriteFile(dest, []byte("good old file"), 0o600)
	c := NewClient("https://api.invalid", "tok", "sekrit")
	if _, err := c.DownloadLarge(srv.URL+"/f", dest, largeOpts{Checksum: strings.Repeat("1", 64), Quiet: true, Label: "x"}); err == nil {
		t.Fatal("expected a mismatch")
	}
	got, _ := os.ReadFile(dest)
	if string(got) != "good old file" {
		t.Fatalf("existing file was replaced: %q", got)
	}
}

func TestDownloadLargeMaxSize(t *testing.T) {
	srv := rangeServer(t, bigBody(5000), nil)
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "out.bin")
	c := NewClient("https://api.invalid", "tok", "sekrit")
	_, err := c.DownloadLarge(srv.URL+"/f", dest, largeOpts{MaxBytes: 1000, Quiet: true, Label: "x"})
	var ue *usageError
	if !errors.As(err, &ue) || !strings.Contains(err.Error(), "--max-size") {
		t.Fatalf("want a --max-size error, got %v", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("dest written")
	}
	// A listing that already says it is too big never makes a request.
	_, err = c.DownloadLarge(srv.URL+"/f", dest, largeOpts{MaxBytes: 1000, Size: 5000, Quiet: true, Label: "x"})
	if !errors.As(err, &ue) {
		t.Fatalf("want a usage error, got %v", err)
	}
}

func TestDownloadLargeRefetchesRefusedLink(t *testing.T) {
	body := bigBody(20_000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(body))
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "out.bin")
	c := NewClient("https://api.invalid", "tok", "sekrit")
	refetches := 0
	_, err := c.DownloadLarge(srv.URL+"/old", dest, largeOpts{Quiet: true, Label: "x", Refetch: func() (string, error) {
		refetches++
		return srv.URL + "/new", nil
	}})
	if err != nil || refetches != 1 {
		t.Fatalf("err=%v refetches=%d", err, refetches)
	}
	// A link that stays refused is an error, not a loop.
	refetches = 0
	_, err = c.DownloadLarge(srv.URL+"/old", dest+"2", largeOpts{Quiet: true, Label: "x", Refetch: func() (string, error) {
		refetches++
		return srv.URL + "/old", nil
	}})
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != 403 || refetches != 1 {
		t.Fatalf("err=%v refetches=%d", err, refetches)
	}
}

func TestDownloadLargeRefusesSymlinkAndHTTP(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	_ = os.WriteFile(target, []byte("keep"), 0o600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks are not available here")
	}
	c := NewClient("https://api.invalid", "tok", "sekrit")
	if _, err := c.DownloadLarge("https://files.invalid/f", link, largeOpts{Quiet: true, Label: "x"}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want a symlink refusal, got %v", err)
	}
	if _, err := c.DownloadLarge("http://files.example.com/f", filepath.Join(dir, "x"), largeOpts{Quiet: true, Label: "x"}); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("want an https refusal, got %v", err)
	}
}

func TestParseSizeAndSince(t *testing.T) {
	for in, want := range map[string]int64{"": defaultMaxDownload, "500": 500, "2KiB": 2048, "10MB": 10 << 20, "1.5GiB": 3 << 29} {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"-1", "abc", "0", "100GiB"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%q) should fail", bad)
		}
	}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	got, err := parseSince("7d", now)
	if err != nil || !got.Equal(now.Add(-7*24*time.Hour)) {
		t.Fatalf("7d: %v %v", got, err)
	}
	if got, err := parseSince("36h", now); err != nil || !got.Equal(now.Add(-36*time.Hour)) {
		t.Fatalf("36h: %v %v", got, err)
	}
	if got, err := parseSince("2026-11-01T00:00:00Z", now); err != nil || got.Day() != 1 {
		t.Fatalf("rfc3339: %v %v", got, err)
	}
	for _, bad := range []string{"yesterday", "-5h", "0h"} {
		if _, err := parseSince(bad, now); err == nil {
			t.Errorf("parseSince(%q) should fail", bad)
		}
	}
}

func TestSafeFileName(t *testing.T) {
	for _, ok := range []string{"game.exe", "My Game 1.2.zip", "libfoo.so.1", "a"} {
		if !safeFileName(ok) {
			t.Errorf("%q should be safe", ok)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "../x", "CON", "nul.txt", "com1.log", "x.", "x ", "a:b", "a\x00b", strings.Repeat("a", 256)} {
		if safeFileName(bad) {
			t.Errorf("%q should be refused", bad)
		}
	}
}
