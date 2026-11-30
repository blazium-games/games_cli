package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeBuildService struct {
	t       *testing.T
	api     *httptest.Server
	files   *httptest.Server
	symbols []map[string]any
	builds  []map[string]any
	blobs   map[string][]byte
	media   map[string]any
}

func newFakeBuildService(t *testing.T) *fakeBuildService {
	f := &fakeBuildService{t: t, blobs: map[string][]byte{}}
	f.files = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Secret-Key") != "" {
			t.Errorf("deploy key reached the file host")
		}
		b, ok := f.blobs[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(b)
	}))
	f.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/api/v1/tool")
		parts := strings.Split(strings.Trim(p, "/"), "/")
		switch {
		case p == "/media":
			okJSON(w, f.media)
		case p == "/builds":
			okJSON(w, map[string]any{"builds": f.builds, "page": 1, "page_size": 100, "total": len(f.builds)})
		case len(parts) == 3 && parts[0] == "builds" && parts[2] == "symbols":
			okJSON(w, map[string]any{"build_id": parts[1], "symbols": f.symbols, "count": len(f.symbols), "truncated": false})
		case len(parts) == 5 && parts[0] == "builds" && parts[2] == "symbols" && parts[4] == "download":
			for _, s := range f.symbols {
				if s["uid"] == parts[3] {
					okJSON(w, map[string]any{"url": f.files.URL + "/sym-" + parts[3], "checksum": s["checksum"], "size": s["size"]})
					return
				}
			}
			errJSON(w, 404, 4004, "Symbol file not found")
		case len(parts) == 5 && parts[0] == "builds" && parts[2] == "files" && parts[4] == "download":
			if parts[3] == "webfile" {
				errJSON(w, 403, 4035, "hosted")
				return
			}
			okJSON(w, map[string]any{"url": f.files.URL + "/file-" + parts[3]})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(func() { f.api.Close(); f.files.Close() })
	return f
}

func (f *fakeBuildService) client() *Client {
	return NewClient(f.api.URL+"/api/v1", "tok", testSecret)
}

func (f *fakeBuildService) addSymbol(uid, module, debug string, body []byte) {
	f.blobs["sym-"+uid] = body
	f.symbols = append(f.symbols, map[string]any{"uid": uid, "module_name": module, "debug_id": debug, "os": "windows", "arch": "x86_64",
		"size": len(body), "checksum": sumHex(body)})
}

func TestPullSymbolsUsesStackwalkerLayoutAndVerifies(t *testing.T) {
	fastDownloads(t)
	f := newFakeBuildService(t)
	good := []byte("MODULE windows x86_64 ABCDEF0123456789ABCDEF0123456789A game.pdb\n")
	f.addSymbol("s1", "game.pdb", "abcdef0123456789abcdef0123456789a", good)
	f.addSymbol("s2", "../evil", "ABCDEF01", []byte("x"))
	f.addSymbol("s3", "bad.pdb", "ABCDEF01", []byte("tampered"))
	f.symbols[2]["checksum"] = strings.Repeat("0", 64)
	dir := t.TempDir()
	c := f.client()
	data, err := listBuildSymbols(c, "build1")
	if err != nil {
		t.Fatal(err)
	}
	rows := parseSymbolRows(data)
	var items []pullItem
	failed := 0
	for _, s := range rows {
		it := pullItem{ID: s.UID, Name: s.Module}
		if err := pullSymbol(c, "build1", dir, s, false, true, 1<<20, &it); err != nil {
			it.Status, it.Error = "failed", err.Error()
			failed++
		}
		items = append(items, it)
	}
	if failed != 2 || items[0].Status != "saved" {
		t.Fatalf("items: %+v", items)
	}
	want := filepath.Join(dir, "game.pdb", "ABCDEF0123456789ABCDEF0123456789A", "game.sym")
	if got, err := os.ReadFile(want); err != nil || !bytes.Equal(got, good) {
		t.Fatalf("symbol not at %s: %v", want, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "evil")); err == nil {
		t.Fatal("a hostile module name escaped the directory")
	}
	if _, err := os.Stat(filepath.Join(dir, "bad.pdb", "ABCDEF01", "bad.sym")); !os.IsNotExist(err) {
		t.Fatal("a symbol that failed its checksum was kept")
	}
	// A second run keeps the file that is already there with the right size.
	it := pullItem{}
	if err := pullSymbol(c, "build1", dir, rows[0], false, true, 1<<20, &it); err != nil || it.Status != "kept" {
		t.Fatalf("second run: %+v %v", it, err)
	}
	if err := pullResult("symbols", dir, items, failed, false); err == nil || exitCode(err) != exitAPI {
		t.Fatalf("want exit 2 for a partial pull, got %v", err)
	}
}

func TestBuildFilesPullChecksKeepsAndRefusesWeb(t *testing.T) {
	fastDownloads(t)
	f := newFakeBuildService(t)
	zip := bytes.Repeat([]byte("zipdata"), 5000)
	f.blobs["file-f1"] = zip
	f.blobs["file-f2"] = []byte("wrong bytes")
	f.builds = []map[string]any{
		{"build_id": "other", "files": []any{}},
		{"build_id": "b1", "files": []any{
			map[string]any{"uid": "f1", "filename": "game-win.zip", "os": "windows", "arch": "x86_64", "channel": "stable", "checksum": sumHex(zip), "downloadable": true},
			map[string]any{"uid": "f2", "filename": "game-linux.zip", "os": "linux", "arch": "x86_64", "channel": "stable", "checksum": strings.Repeat("a", 64), "downloadable": true},
			map[string]any{"uid": "webfile", "filename": "web.zip", "os": "web", "arch": "x86_64", "channel": "stable", "checksum": "", "downloadable": false},
			map[string]any{"uid": "f9", "filename": "../escape.zip", "os": "linux", "arch": "x86_64", "channel": "stable", "checksum": "", "downloadable": true},
		}},
	}
	c := f.client()
	b, err := findBuildByID(c, "b1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := findBuildByID(c, "nope"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing build: %v", err)
	}
	dir := t.TempDir()
	statuses := map[string]string{}
	for _, row := range parseBuildFiles(b) {
		it := pullItem{}
		if err := pullBuildFile(c, "b1", dir, row, false, true, 1<<20, &it); err != nil {
			statuses[row.UID] = "failed: " + err.Error()
		} else {
			statuses[row.UID] = it.Status
		}
	}
	if statuses["f1"] != "saved" {
		t.Fatalf("f1: %v", statuses)
	}
	for _, uid := range []string{"f2", "webfile", "f9"} {
		if !strings.HasPrefix(statuses[uid], "failed") {
			t.Errorf("%s should have failed: %q", uid, statuses[uid])
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "game-linux.zip")); !os.IsNotExist(err) {
		t.Fatal("a file with the wrong checksum was kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "escape.zip")); err == nil {
		t.Fatal("a hostile file name escaped the directory")
	}
	it := pullItem{}
	if err := pullBuildFile(c, "b1", dir, parseBuildFiles(b)[0], false, true, 1<<20, &it); err != nil || it.Status != "kept" {
		t.Fatalf("second run: %+v %v", it, err)
	}
	if !strings.Contains(codeHint(403, 4035), "web builds") {
		t.Fatal("no hint for a web build")
	}
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPullImagesNamesFilesByContent(t *testing.T) {
	f := newFakeBuildService(t)
	img := pngBytes(t)
	f.blobs["cover"] = img
	f.blobs["shot"] = img
	f.blobs["text"] = []byte("<html>not an image</html>")
	f.media = map[string]any{"game_uid": "g", "cover": f.files.URL + "/cover.jpg", "thumbnail": f.files.URL + "/text",
		"gallery": []any{map[string]any{"uid": "5f1c2d3e-0000-4000-8000-000000000000", "url": f.files.URL + "/shot", "position": 0}}}
	dir := t.TempDir()
	m, err := getMedia(f.client())
	if err != nil {
		t.Fatal(err)
	}
	f.blobs["cover.jpg"] = img
	cover := pullImage(f.client(), dir, "cover", m.Cover, false)
	if cover.Status != "saved" || cover.Name != "cover.png" {
		t.Fatalf("cover (a PNG served as .jpg) should be saved as cover.png: %+v", cover)
	}
	if again := pullImage(f.client(), dir, "cover", m.Cover, false); again.Status != "kept" {
		t.Fatalf("second run: %+v", again)
	}
	if bad := pullImage(f.client(), dir, "thumbnail", m.Thumbnail, false); bad.Status != "failed" {
		t.Fatalf("a non-image was saved: %+v", bad)
	}
	g := pullImage(f.client(), dir, "gallery-00-"+m.Gallery[0].UID, m.Gallery[0].URL, false)
	if g.Status != "saved" {
		t.Fatalf("gallery: %+v", g)
	}
	raw, _ := json.Marshal(m)
	if !strings.Contains(string(raw), "gallery") {
		t.Fatal("unexpected media state")
	}
}
