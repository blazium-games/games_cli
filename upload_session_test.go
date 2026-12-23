package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeUploader mimics games_upload's single-shot and session endpoints.
type fakeUploader struct {
	mu         sync.Mutex
	session    map[string]string
	data       []byte
	partOrder  []string
	fail503    int // fail this many chunk requests with 503
	loseOnce   bool
	chunkCalls int
	sessions   int
	current    string
	expireAt   int  // forget the session once it holds this many bytes
	busyLast   int  // refuse this many last chunks because the scan queue is full (429 4292)
	failWrite  bool // reject one chunk as unwritten (400 4044 with current_size)
}

func writeEnvelope(w http.ResponseWriter, status int, data map[string]any, code int, msg string, errData map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := map[string]any{"success": status < 300}
	if status < 300 {
		body["data"] = data
	} else {
		body["error"] = map[string]any{"code": code, "message": msg, "data": errData}
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeUploader) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("X-Access-Token") != "tok" || r.Header.Get("X-Secret-Key") != "sekrit" {
		writeEnvelope(w, 401, nil, 4025, "Asset authentication required", nil)
		return
	}
	switch {
	case r.URL.Path == "/tool/upload/sessions":
		_ = r.ParseForm()
		f.session = map[string]string{}
		for _, k := range []string{"filename", "checksum", "os", "arch", "channel", "build_id", "total_size"} {
			f.session[k] = r.PostForm.Get(k)
		}
		f.sessions++
		f.current = fmt.Sprintf("sess-%d", f.sessions)
		f.data = nil
		writeEnvelope(w, 201, map[string]any{"session_id": f.current, "current_size": 0}, 0, "", nil)
	case r.URL.Path == "/tool/upload/files" && r.Header.Get("X-Upload-Session-ID") == "":
		mr, err := r.MultipartReader()
		if err != nil {
			writeEnvelope(w, 400, nil, 4037, "bad body", nil)
			return
		}
		fields := map[string]string{}
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			f.partOrder = append(f.partOrder, p.FormName())
			b, _ := io.ReadAll(p)
			if p.FileName() != "" {
				f.data = b
			} else {
				fields[p.FormName()] = string(b)
			}
		}
		sum := sha256.Sum256(f.data)
		if fields["checksum"] != hex.EncodeToString(sum[:]) {
			writeEnvelope(w, 400, nil, 4046, "Checksum mismatch", nil)
			return
		}
		writeEnvelope(w, 201, map[string]any{"file_uid": "file-1", "status": "clean"}, 0, "", nil)
	case r.URL.Path == "/tool/upload/files":
		f.chunkCalls++
		if f.fail503 > 0 {
			f.fail503--
			writeEnvelope(w, 503, nil, 5000, "busy", nil)
			return
		}
		if f.expireAt > 0 && len(f.data) >= f.expireAt {
			f.expireAt = 0
			f.current = ""
		}
		if r.Header.Get("X-Upload-Session-ID") != f.current {
			writeEnvelope(w, 404, nil, 4045, "Upload session not found", nil)
			return
		}
		var start, end, total int64
		if _, err := fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &total); err != nil {
			writeEnvelope(w, 400, nil, 4044, "bad range", nil)
			return
		}
		if start != int64(len(f.data)) {
			writeEnvelope(w, 409, nil, 4044, "range mismatch", map[string]any{"current_size": len(f.data)})
			return
		}
		if end == total-1 && f.busyLast > 0 {
			f.busyLast--
			writeEnvelope(w, 429, nil, 4292, "this account already has uploads waiting for a scan", nil)
			return
		}
		mr, err := r.MultipartReader()
		if err != nil {
			writeEnvelope(w, 400, nil, 4037, "bad body", nil)
			return
		}
		p, err := mr.NextPart()
		if err != nil || p.FormName() != "file" {
			writeEnvelope(w, 400, nil, 4037, "no file", nil)
			return
		}
		b, _ := io.ReadAll(p)
		if int64(len(b)) != end-start+1 {
			writeEnvelope(w, 400, nil, 4044, "short chunk", nil)
			return
		}
		if f.failWrite && len(f.data) > 0 {
			f.failWrite = false
			writeEnvelope(w, 400, nil, 4044, "the chunk could not be written; retry it", map[string]any{"session_id": f.current, "current_size": len(f.data)})
			return
		}
		f.data = append(f.data, b...)
		acked := len(f.data)
		if f.loseOnce && len(f.data) > len(b) {
			// Acknowledge the chunk, then lose it, so the next chunk gets a 409.
			f.loseOnce = false
			f.data = f.data[:len(f.data)-len(b)]
		}
		if int64(acked) < total {
			writeEnvelope(w, 202, map[string]any{"session_id": f.current, "current_size": acked}, 0, "", nil)
			return
		}
		sum := sha256.Sum256(f.data)
		if f.session["checksum"] != hex.EncodeToString(sum[:]) {
			writeEnvelope(w, 400, nil, 4046, "Checksum mismatch", nil)
			return
		}
		writeEnvelope(w, 201, map[string]any{"file_uid": "file-2", "status": "clean"}, 0, "", nil)
	default:
		http.NotFound(w, r)
	}
}

func randomFile(t *testing.T, size int) (string, string) {
	t.Helper()
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "game.zip")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return p, hex.EncodeToString(sum[:])
}

func shrinkUploads(t *testing.T, single, chunk int64) {
	t.Helper()
	oldS, oldC, oldB := singleShotMaxBytes, chunkBytes, backoff
	singleShotMaxBytes, chunkBytes = single, chunk
	backoff = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { singleShotMaxBytes, chunkBytes, backoff = oldS, oldC, oldB })
}

func testClient(url string) *Client {
	c := NewClient(url, "tok", "sekrit")
	c.SetUploadURL(url)
	return c
}

var testPlatform = PlatformSpec{OS: "windows", Arch: "x86_64", Channel: "stable"}

func TestSingleShotUploadSendsFieldsBeforeFile(t *testing.T) {
	shrinkUploads(t, 1<<20, 64<<10)
	fu := &fakeUploader{}
	srv := httptest.NewServer(fu)
	defer srv.Close()
	path, sum := randomFile(t, 100_000)
	data, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: 100_000, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	if err != nil {
		t.Fatal(err)
	}
	if data["file_uid"] != "file-1" {
		t.Fatalf("data = %v", data)
	}
	if got := strings.Join(fu.partOrder, ","); got != "build_id,os,arch,channel,checksum,file" {
		t.Fatalf("part order = %s", got)
	}
}

func TestChunkedUploadResumesAndRetries(t *testing.T) {
	shrinkUploads(t, 1<<10, 64<<10)
	fu := &fakeUploader{fail503: 2, loseOnce: true}
	srv := httptest.NewServer(fu)
	defer srv.Close()
	const size = 300_000
	path, sum := randomFile(t, size)
	data, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: size, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	if err != nil {
		t.Fatal(err)
	}
	if data["file_uid"] != "file-2" {
		t.Fatalf("data = %v", data)
	}
	if len(fu.data) != size {
		t.Fatalf("server has %d bytes, want %d", len(fu.data), size)
	}
	if fu.session["total_size"] != "300000" || fu.session["os"] != "windows" || fu.session["filename"] != "game.zip" {
		t.Fatalf("session fields = %v", fu.session)
	}
	// 5 chunks, 2 retried 503s, 1 resend after the lost chunk, 1 rejected 409.
	if fu.chunkCalls < 8 {
		t.Fatalf("chunk calls = %d; retries or resume did not happen", fu.chunkCalls)
	}
}

func TestChunkedUploadReopensLostSession(t *testing.T) {
	shrinkUploads(t, 1<<10, 64<<10)
	fu := &fakeUploader{expireAt: 128 << 10}
	srv := httptest.NewServer(fu)
	defer srv.Close()
	const size = 300_000
	path, sum := randomFile(t, size)
	data, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: size, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	if err != nil {
		t.Fatal(err)
	}
	if data["file_uid"] != "file-2" || fu.sessions != 2 || len(fu.data) != size {
		t.Fatalf("data = %v, sessions = %d, bytes = %d", data, fu.sessions, len(fu.data))
	}
}

func TestChunkedUploadStopsReopeningEventually(t *testing.T) {
	shrinkUploads(t, 1<<10, 64<<10)
	fu := &fakeUploader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tool/upload/files" {
			fu.mu.Lock()
			fu.chunkCalls++
			fu.mu.Unlock()
			writeEnvelope(w, 404, nil, 4045, "Upload session not found", nil)
			return
		}
		fu.ServeHTTP(w, r)
	}))
	defer srv.Close()
	path, sum := randomFile(t, 100_000)
	_, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: 100_000, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	if err == nil || !strings.Contains(err.Error(), "4045") {
		t.Fatalf("err = %v", err)
	}
	if fu.sessions != 1+maxSessionReopens {
		t.Fatalf("opened %d sessions, want %d", fu.sessions, 1+maxSessionReopens)
	}
}

func TestChunkedUploadResumesAfterFailedWrite(t *testing.T) {
	shrinkUploads(t, 1<<10, 64<<10)
	fu := &fakeUploader{failWrite: true}
	srv := httptest.NewServer(fu)
	defer srv.Close()
	const size = 200_000
	path, sum := randomFile(t, size)
	data, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: size, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	if err != nil {
		t.Fatal(err)
	}
	if data["file_uid"] != "file-2" || fu.sessions != 1 || len(fu.data) != size {
		t.Fatalf("data = %v, sessions = %d, bytes = %d", data, fu.sessions, len(fu.data))
	}
}

func TestChunkedUploadGivesUpAfterMaxTries(t *testing.T) {
	shrinkUploads(t, 1<<10, 64<<10)
	fu := &fakeUploader{fail503: 100}
	srv := httptest.NewServer(fu)
	defer srv.Close()
	path, sum := randomFile(t, 100_000)
	_, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: 100_000, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	if err == nil || exitCode(err) != exitAPI {
		t.Fatalf("err = %v, exit %d", err, exitCode(err))
	}
	if fu.chunkCalls != maxChunkTries {
		t.Fatalf("chunk calls = %d, want %d", fu.chunkCalls, maxChunkTries)
	}
}

func TestChecksumMismatchIsNotRetried(t *testing.T) {
	shrinkUploads(t, 1<<20, 64<<10)
	fu := &fakeUploader{}
	srv := httptest.NewServer(fu)
	defer srv.Close()
	path, _ := randomFile(t, 10_000)
	_, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: 10_000, Checksum: strings.Repeat("0", 64), BuildID: "b1", Platform: testPlatform})
	if err == nil || !strings.Contains(err.Error(), "4046") || !strings.Contains(err.Error(), "hint") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitForCleanRejectsFirstFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("status %s was polled", r.URL.Path)
	}))
	defer srv.Close()
	c := testClient(srv.URL)
	for _, status := range []string{"infected", "error", "processing", ""} {
		_, err := waitForClean(c, map[string]any{"status": status, "file_uid": "f", "error": "bad file"})
		if err == nil {
			t.Fatalf("status %q reported as success", status)
		}
	}
}

func TestWaitForCleanMapsMissingFileTo4099(t *testing.T) {
	old := scanPollInterval
	scanPollInterval = time.Millisecond
	t.Cleanup(func() { scanPollInterval = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEnvelope(w, http.StatusNotFound, nil, 4040, "missing", nil)
	}))
	defer srv.Close()
	_, err := waitForClean(testClient(srv.URL), map[string]any{"status": "pending", "file_uid": "f1"})
	ae, ok := err.(*apiError)
	if !ok || ae.Code != 4099 || ae.Status != http.StatusConflict {
		t.Fatalf("err = %#v", err)
	}
}

func TestChunkedUploadRejectsStuckOffset(t *testing.T) {
	shrinkUploads(t, 1<<10, 64<<10)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tool/upload/sessions" {
			writeEnvelope(w, 201, map[string]any{"session_id": "s", "current_size": 0}, 0, "", nil)
			return
		}
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		writeEnvelope(w, 202, map[string]any{"session_id": "s", "current_size": 0}, 0, "", nil)
	}))
	defer srv.Close()
	path, sum := randomFile(t, 100_000)
	errc := make(chan error, 1)
	go func() {
		_, err := uploadInChunks(testClient(srv.URL), buildFileUpload{Path: path, Size: 100_000, Checksum: sum, BuildID: "b1", Platform: testPlatform})
		errc <- err
	}()
	select {
	case err := <-errc:
		if err == nil || !strings.Contains(err.Error(), "no progress") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stuck offset looped")
	}
	if n := calls.Load(); n == 0 || n > maxChunkTries+2 {
		t.Fatalf("chunk calls = %d", n)
	}
}

func TestChunkedUploadRejectsOffsetOutsideFile(t *testing.T) {
	shrinkUploads(t, 1<<10, 64<<10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tool/upload/sessions" {
			writeEnvelope(w, 201, map[string]any{"session_id": "s", "current_size": -1}, 0, "", nil)
			return
		}
		t.Errorf("chunk sent after a bad session offset")
		writeEnvelope(w, 500, nil, 5000, "no", nil)
	}))
	defer srv.Close()
	path, sum := randomFile(t, 1000)
	_, err := uploadInChunks(testClient(srv.URL), buildFileUpload{Path: path, Size: 1000, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	if err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("err = %v", err)
	}
}

func TestSingleShotRetriesSendTheSameIdempotencyKey(t *testing.T) {
	shrinkUploads(t, 1<<20, 64<<10)
	var keys []string
	var fails int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tool/upload/files" {
			http.NotFound(w, r)
			return
		}
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		_, _ = io.Copy(io.Discard, r.Body)
		fails++
		if fails == 1 {
			writeEnvelope(w, 503, nil, 5000, "busy", nil)
			return
		}
		writeEnvelope(w, 201, map[string]any{"file_uid": "file-1", "status": "clean"}, 0, "", nil)
	}))
	defer srv.Close()
	path, sum := randomFile(t, 1000)
	if _, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: 1000, Checksum: sum, BuildID: "b1", Platform: testPlatform}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] || !strings.Contains(keys[0], sum) || !strings.Contains(keys[0], "b1") {
		t.Fatalf("keys = %v", keys)
	}
}

func TestUploadRejectsOversizeLocally(t *testing.T) {
	_, err := uploadBuildFile(testClient("https://example.invalid"), buildFileUpload{Path: "x.zip", Size: maxBuildFileBytes + 1})
	if exitCode(err) != exitUsage {
		t.Fatalf("err = %v", err)
	}
}

func TestUploadSlotDelay(t *testing.T) {
	now := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	for value, seconds := range map[string]int{
		"": 90, "-1": 90, "xyz": 90, "0": 90, "5": 90, "180": 180, "7200": 7200, now.Add(125 * time.Second).Format(http.TimeFormat): 125,
	} {
		got := uploadSlotDelay(value, now)
		want := time.Duration(seconds) * time.Second
		if got < want || got >= want+15*time.Second {
			t.Errorf("Retry-After %q: %s", value, got)
		}
	}
	if uploadSlotsFull(&apiError{Status: 429, Code: 4290}) || uploadSlotsFull(&apiError{Status: 403, Code: 4291}) {
		t.Fatal("misclassified a different error")
	}
}

func TestClassUploadWaitsForSessionSlot(t *testing.T) {
	shrinkUploads(t, 1024, 64<<10)
	oldDelay, oldOut, oldErr, oldJSON := nextSlotDelay, stdout, stderr, jsonOutput
	t.Cleanup(func() { nextSlotDelay, stdout, stderr, jsonOutput = oldDelay, oldOut, oldErr, oldJSON })
	var out, progress strings.Builder
	stdout, stderr, jsonOutput = &out, &progress, true
	nextSlotDelay = func(value string, _ time.Time) time.Duration {
		if value != "90" {
			t.Fatalf("missing Retry-After: %q", value)
		}
		return time.Millisecond
	}
	var calls atomic.Int32
	fu := &fakeUploader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tool/upload/sessions" && calls.Add(1) <= 7 {
			w.Header().Set("Retry-After", "90")
			writeEnvelope(w, 429, nil, 4291, "busy", nil)
			return
		}
		fu.ServeHTTP(w, r)
	}))
	defer srv.Close()
	const size = 150000
	path, sum := randomFile(t, size)
	data, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: size, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	if err != nil {
		t.Fatal(err)
	}
	fu.mu.Lock()
	defer fu.mu.Unlock()
	if data["file_uid"] != "file-2" || calls.Load() != 8 || fu.sessions != 1 || len(fu.data) != size || fu.chunkCalls != 3 {
		t.Fatal("expected one file and one successful session")
	}
	if out.Len() != 0 || strings.Count(progress.String(), "no free upload slots") != 1 {
		t.Fatalf("stdout=%q stderr=%q", out.String(), progress.String())
	}
}

func TestClassUploadSlotWaitIsBounded(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "7200")
		writeEnvelope(w, 429, nil, 4291, "busy", nil)
	}))
	defer srv.Close()
	_, err := requestUploadSlot(testClient(srv.URL), nil)
	if !uploadSlotsFull(err) || calls.Load() != 1 || !strings.Contains(err.Error(), "Try again") {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
}
