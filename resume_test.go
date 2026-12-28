package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
)

func TestResumeAfterLostChunkReplyAndRelaunch(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("relaunch=%t", restart), func(t *testing.T) {
			shrinkUploads(t, 1024, 4096)
			const size = 12000
			path, sum := randomFile(t, size)
			u := buildFileUpload{Path: path, Size: size, Checksum: sum, BuildID: "b1", Platform: testPlatform}
			fu := &fakeUploader{}
			var mu sync.Mutex
			var starts []string
			offline, busy := false, true
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if offline {
					writeEnvelope(w, 503, nil, 5000, "offline", nil)
					return
				}
				if r.URL.Path == "/tool/upload/sessions" {
					if err := r.ParseForm(); err != nil || r.PostForm.Get("resume") != "1" {
						t.Error("missing resume request")
					}
					if !restart && busy && r.PostForm.Get("resume_session") == "pending" {
						busy = false
						writeEnvelope(w, 409, nil, 4047, "part still uploading", nil)
						return
					}
					if fu.current == "" {
						fu.current = "pending"
						fu.session = map[string]string{"checksum": sum}
					} else if !restart && r.PostForm.Get("resume_session") != fu.current {
						t.Error("did not check current upload")
					}
					writeEnvelope(w, 201, map[string]any{"session_id": fu.current, "current_size": len(fu.data), "resume_supported": true}, 0, "", nil)
					return
				}
				starts = append(starts, r.Header.Get("Content-Range"))
				if len(starts) == 1 {
					result := httptest.NewRecorder()
					fu.ServeHTTP(result, r)
					if result.Code != 202 {
						t.Errorf("first part: %s", result.Body.String())
					}
					offline = restart
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
					return
				}
				fu.ServeHTTP(w, r)
			}))
			defer srv.Close()
			_, err := uploadBuildFile(testClient(srv.URL), u)
			if restart {
				if err == nil {
					t.Fatal("expected interruption")
				}
				mu.Lock()
				offline = false
				mu.Unlock()
				_, err = uploadBuildFile(testClient(srv.URL), u)
			}
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if (!restart && busy) || len(starts) != 3 || starts[1] != "bytes 4096-8191/"+strconv.Itoa(size) || len(fu.data) != size {
				t.Fatalf("sent %v, stored %d", starts, len(fu.data))
			}
		})
	}
}

func TestSingleShotChecksReceiptBeforeRepeatingBody(t *testing.T) {
	shrinkUploads(t, 1<<20, 64<<10)
	var mu sync.Mutex
	bodies, lookups := 0, 0
	attempt := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "POST" {
			bodies++
			attempt = r.Header.Get("X-Upload-Attempt")
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(502)
			return
		}
		if len(attempt) != 32 || r.URL.Path != "/tool/upload/receipts/"+attempt {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		lookups++
		writeEnvelope(w, 200, map[string]any{"file_uid": "accepted", "status": "clean"}, 0, "", nil)
	}))
	defer srv.Close()
	path, sum := randomFile(t, 1000)
	data, err := uploadBuildFile(testClient(srv.URL), buildFileUpload{Path: path, Size: 1000, Checksum: sum, BuildID: "b1", Platform: testPlatform})
	mu.Lock()
	defer mu.Unlock()
	if err != nil || data["file_uid"] != "accepted" || bodies != 1 || lookups != 1 {
		t.Fatalf("bodies=%d lookups=%d data=%v err=%v", bodies, lookups, data, err)
	}
}
