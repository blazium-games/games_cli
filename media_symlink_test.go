//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Store-image tests expect a symlink to be refused before its target is read
// for validation or copied into a /tool/media request. A path that is only
// looked up again between that check and the open still follows the link, so
// the swap tests fail unless the open itself does not follow a symlink.

type imageEncode func(io.Writer, image.Image) error

func encodePNG(w io.Writer, m image.Image) error  { return png.Encode(w, m) }
func encodeJPEG(w io.Writer, m image.Image) error { return jpeg.Encode(w, m, nil) }
func encodeGIF(w io.Writer, m image.Image) error  { return gif.Encode(w, m, nil) }

func writeMarkedImage(t *testing.T, path string, w, h int, mark byte, enc imageEncode) []byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.SetRGBA(0, 0, color.RGBA{R: mark, G: 255 - mark, B: mark, A: 255})
	img.SetRGBA(w-1, h-1, color.RGBA{R: mark, A: 255})
	var buf bytes.Buffer
	if err := enc(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return append([]byte(nil), buf.Bytes()...)
}

// plantFileSymlink puts a valid store image outside the project and a relative
// symlink of the given name inside it, the shape a checkout of a committed
// link has.
func plantFileSymlink(t *testing.T, name string, w, h int, mark byte, enc imageEncode) (link string, secret []byte) {
	t.Helper()
	root := t.TempDir()
	project := filepath.Join(root, "game")
	target := filepath.Join(root, "private", "secret"+name)
	secret = writeMarkedImage(t, target, w, h, mark, enc)
	link = filepath.Join(project, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Dir(link), target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, link); err != nil {
		t.Fatal(err)
	}
	return link, secret
}

func plantDirSymlink(t *testing.T, w, h int, mark byte, enc imageEncode) (path string, secret []byte) {
	t.Helper()
	root := t.TempDir()
	project := filepath.Join(root, "game")
	outside := filepath.Join(root, "private")
	secret = writeMarkedImage(t, filepath.Join(outside, "cover.png"), w, h, mark, enc)
	rel, err := filepath.Rel(project, outside)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, filepath.Join(project, "art")); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(project, "art", "cover.png"), secret
}

type capturedMedia struct {
	mu     sync.Mutex
	files  [][]byte
	builds int
}

func (c *capturedMedia) bodies() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([][]byte, len(c.files))
	copy(out, c.files)
	return out
}

func (c *capturedMedia) reset() {
	c.mu.Lock()
	c.files = nil
	c.mu.Unlock()
}

func (c *capturedMedia) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/tool/upload/build" && r.Method == http.MethodPost:
		c.mu.Lock()
		c.builds++
		c.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"build_id": "build-1"}})
	case r.URL.Path == "/tool/media" && r.Method == http.MethodPost:
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var files [][]byte
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			body, _ := io.ReadAll(part)
			if part.FormName() == "file" {
				files = append(files, body)
			}
		}
		c.mu.Lock()
		c.files = append(c.files, files...)
		c.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data": map[string]any{
				"game_uid": "game-1", "cover": "", "thumbnail": "",
				"gallery": []any{}, "gallery_max": 20,
			},
		})
	default:
		http.NotFound(w, r)
	}
}

func mediaTestServer(t *testing.T) (*capturedMedia, *httptest.Server) {
	t.Helper()
	cap := &capturedMedia{}
	srv := httptest.NewServer(http.HandlerFunc(cap.serve))
	t.Cleanup(srv.Close)
	return cap, srv
}

func assertPrivateNotSent(t *testing.T, err error, bodies [][]byte, secrets ...[]byte) {
	t.Helper()
	for _, body := range bodies {
		for _, secret := range secrets {
			if bytes.Equal(body, secret) {
				t.Fatalf("store media request contained the private image (%d bytes); call error: %v", len(secret), err)
			}
		}
	}
	if err == nil {
		t.Fatal("symlink image was accepted")
	}
}

func TestStoreImageSymlinkScan(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "game")
	art := filepath.Join(project, "art")
	target := filepath.Join(root, "private", "secret.png")
	secret := writeMarkedImage(t, target, 1280, 720, 9, encodePNG)
	writeMarkedImage(t, filepath.Join(art, "ok.png"), 1280, 720, 8, encodePNG)
	for _, name := range []string{"shot.png", "shot.jpg", "shot.jpeg", "shot.gif", "shot.webp", "shot.bmp", "shot.svg", "nested/shot.png"} {
		link := filepath.Join(art, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(filepath.Dir(link), target)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(rel, link); err != nil {
			t.Fatal(err)
		}
	}
	files, err := ScanImageDirectory(art)
	for _, f := range files {
		if strings.Contains(f, "shot.") || bytes.Equal(mustRead(t, f), secret) {
			t.Fatalf("scan recorded symlink %s (err=%v)", f, err)
		}
	}
	if err == nil {
		t.Fatalf("scan accepted symlinks: %v", files)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStoreImageSymlinkGenbuild(t *testing.T) {
	silenceCommandLogs(t)
	root := t.TempDir()
	project := filepath.Join(root, "game")
	art := filepath.Join(project, "art")
	target := filepath.Join(root, "private", "secret.png")
	writeMarkedImage(t, target, 1280, 720, 4, encodePNG)
	link := filepath.Join(art, "shot.png")
	if err := os.MkdirAll(art, 0o755); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(art, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	t.Cleanup(func() {
		_ = genbuildCmd.Flags().Set("images", "")
		_ = genbuildCmd.Flags().Set("version", "")
		_ = genbuildCmd.Flags().Set("engine-version", "")
	})
	if err := genbuildCmd.Flags().Set("images", "art"); err != nil {
		t.Fatal(err)
	}
	if err := genbuildCmd.Flags().Set("version", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	err = genbuildCmd.RunE(genbuildCmd, nil)
	if data, readErr := os.ReadFile(filepath.Join(project, "build.yml")); readErr == nil {
		if bytes.Contains(data, []byte("shot.png")) || bytes.Contains(data, []byte("secret.png")) || bytes.Contains(data, []byte("private")) {
			t.Fatalf("genbuild wrote the symlink into build.yml (call error: %v):\n%s", err, data)
		}
	}
	if err == nil {
		t.Fatal("genbuild accepted a directory that contains an image symlink")
	}
}

func TestStoreImageSymlinkCheck(t *testing.T) {
	link, _ := plantFileSymlink(t, "cover.png", 1024, 576, 11, encodePNG)
	if err := checkImage(link, slotCover); err == nil {
		t.Fatal("checkImage accepted a relative symlink")
	}
	root := t.TempDir()
	target := filepath.Join(root, "private", "secret.jpg")
	writeMarkedImage(t, target, 960, 540, 12, encodeJPEG)
	abs := filepath.Join(root, "game", "thumb.jpg")
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, abs); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(root, "game", "plain.jpg")
	if err := os.WriteFile(plain, mustRead(t, target), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkImage(plain, slotThumbnail); err != nil {
		t.Fatalf("control jpeg rejected: %v", err)
	}
	if err := checkImage(abs, slotThumbnail); err == nil {
		t.Fatal("checkImage accepted an absolute symlink")
	}
}

func TestStoreImageSymlinkCheckDirectory(t *testing.T) {
	path, _ := plantDirSymlink(t, 1024, 576, 21, encodePNG)
	if err := checkImage(path, slotCover); err == nil {
		t.Fatal("checkImage followed a directory symlink")
	}
	fi, err := os.Lstat(filepath.Join(filepath.Dir(filepath.Dir(path)), "art"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("art is not a symlink: %v", fi.Mode())
	}
}

func TestStoreImageSymlinkAddMedia(t *testing.T) {
	cap, srv := mediaTestServer(t)
	client := testClient(srv.URL)
	cases := []struct {
		kind string
		name string
		w, h int
		enc  imageEncode
		slot imageSlot
	}{
		{"cover", "cover.png", 1024, 576, encodePNG, slotCover},
		{"thumbnail", "thumb.jpg", 960, 540, encodeJPEG, slotThumbnail},
		{"gallery", "shot.gif", 1280, 720, encodeGIF, slotScreenshot},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			cap.reset()
			link, secret := plantFileSymlink(t, tc.name, tc.w, tc.h, 30, tc.enc)
			plain := filepath.Join(t.TempDir(), "plain"+filepath.Ext(tc.name))
			if err := os.WriteFile(plain, secret, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := checkImage(plain, tc.slot); err != nil {
				t.Fatalf("control image rejected: %v", err)
			}
			_, err := addMedia(client, tc.kind, []string{link}, -1)
			assertPrivateNotSent(t, err, cap.bodies(), secret)
		})
	}
}

func TestStoreImageSymlinkAddMediaDirectory(t *testing.T) {
	cap, srv := mediaTestServer(t)
	path, secret := plantDirSymlink(t, 1024, 576, 33, encodePNG)
	_, err := addMedia(testClient(srv.URL), "cover", []string{path}, -1)
	assertPrivateNotSent(t, err, cap.bodies(), secret)
}

func TestStoreImageSymlinkUploadSpec(t *testing.T) {
	cap, srv := mediaTestServer(t)
	cover, coverBytes := plantFileSymlink(t, "cover.png", 1024, 576, 41, encodePNG)
	thumb, thumbBytes := plantFileSymlink(t, "thumb.png", 960, 540, 42, encodePNG)
	shot, shotBytes := plantFileSymlink(t, "shot.png", 1280, 720, 43, encodePNG)
	legacy, legacyBytes := plantFileSymlink(t, "legacy.png", 1280, 720, 44, encodePNG)
	_, err := uploadMediaSpec(testClient(srv.URL), &MediaSpec{
		Cover: cover, Thumbnail: thumb, Gallery: []string{shot},
	}, []string{legacy})
	assertPrivateNotSent(t, err, cap.bodies(), coverBytes, thumbBytes, shotBytes, legacyBytes)
}

func TestStoreImageSymlinkProcessBuild(t *testing.T) {
	silenceCommandLogs(t)
	oldJSON := jsonOutput
	jsonOutput = false
	t.Cleanup(func() { jsonOutput = oldJSON })

	root := t.TempDir()
	project := filepath.Join(root, "game")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	type planted struct {
		name string
		w, h int
		mark byte
	}
	var secrets [][]byte
	for _, p := range []planted{
		{"cover.png", 1024, 576, 51},
		{"thumb.png", 960, 540, 52},
		{"shot.png", 1280, 720, 53},
		{"legacy.png", 1280, 720, 54},
	} {
		target := filepath.Join(root, "private", p.name)
		secrets = append(secrets, writeMarkedImage(t, target, p.w, p.h, p.mark, encodePNG))
		link := filepath.Join(project, p.name)
		rel, err := filepath.Rel(project, target)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(rel, link); err != nil {
			t.Fatal(err)
		}
	}
	yml := []byte(strings.Join([]string{
		"version: v1",
		"spec: build",
		"asset:",
		"  title: Untitled",
		"  type: game",
		"  description: No description provided",
		"  version: \"1.0.0\"",
		"  images:",
		"    - legacy.png",
		"  media:",
		"    cover: cover.png",
		"    thumbnail: thumb.png",
		"    gallery:",
		"      - shot.png",
		"",
	}, "\n"))
	if err := os.WriteFile(filepath.Join(project, "build.yml"), yml, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	cfg, err := ParseYAML("build.yml")
	if err != nil {
		t.Fatal(err)
	}
	cap, srv := mediaTestServer(t)
	err = ProcessBuild(testClient(srv.URL), cfg)
	assertPrivateNotSent(t, err, cap.bodies(), secrets...)
	for _, name := range []string{"cover.png", "thumb.png", "shot.png", "legacy.png"} {
		fi, statErr := os.Lstat(name)
		if statErr != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s should still be the planted symlink: %v %v", name, fi, statErr)
		}
	}
}
