package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type ciMock struct {
	mu                    sync.Mutex
	game, scan            string
	builds                map[string]map[string]any
	posts, uploads, scans int
}

func (m *ciMock) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	send := func(data map[string]any) { writeEnvelope(w, 200, data, 0, "", nil) }
	if r.Header.Get("X-Access-Token") != "test-access" || r.Header.Get("X-Secret-Key") != "test-deploy" {
		http.Error(w, "bad key", http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case "/tool/info":
		send(map[string]any{"game_uid": m.game, "asset_type": "game"})
	case "/tool/web-player/hosts":
		send(map[string]any{})
	case "/tool/builds":
		q := r.URL.Query()
		rows := []any{}
		if b := m.builds[q.Get("os")]; b != nil && b["version"] == q.Get("version") && b["arch"] == q.Get("arch") && q.Get("channel") == "dev" {
			rows = append(rows, b)
		}
		send(map[string]any{"game_uid": m.game, "builds": rows, "total": len(rows)})
	case "/tool/upload/build":
		var b map[string]any
		if json.NewDecoder(r.Body).Decode(&b) != nil || b["channel"] != "dev" || b["build_type"] != "game" || b["app"] != nil || b["external_id"] == "" {
			http.Error(w, "invalid build", http.StatusBadRequest)
			return
		}
		m.posts++
		b["build_id"] = fmt.Sprintf("00000000-1111-2222-3333-%012d", m.posts)
		b["app_id"], b["app"] = m.game, ""
		b["stable_playable"], b["for_sale"] = false, false
		b["files"] = []any{}
		m.builds[str(b["os"])] = b
		send(b)
	case "/tool/upload/files":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
		name := r.FormValue("os")
		b := m.builds[name]
		if b == nil || b["build_id"] != r.FormValue("build_id") || r.FormValue("channel") != "dev" || r.FormValue("for_sale") != "" || r.FormValue("arch") != b["arch"] {
			http.Error(w, "bad destination", http.StatusBadRequest)
			return
		}
		if name == "web" && (r.FormValue("web_engine") != "web" || r.FormValue("web_variant") != "custom" || r.FormValue("web_version") != "1" || r.FormValue("web_pack") != "browser") {
			http.Error(w, "missing web fields", http.StatusBadRequest)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "missing zip", http.StatusBadRequest)
			return
		}
		defer f.Close()
		raw, err := io.ReadAll(f)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != r.FormValue("checksum") {
			http.Error(w, "bad checksum", http.StatusBadRequest)
			return
		}
		z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil || len(z.File) == 0 {
			http.Error(w, "bad zip", http.StatusBadRequest)
			return
		}
		m.uploads++
		uid := fmt.Sprintf("10000000-1111-2222-3333-%012d", m.uploads)
		b["files"] = []any{map[string]any{"uid": uid, "os": name, "arch": b["arch"], "channel": "dev", "checksum": r.FormValue("checksum")}}
		send(map[string]any{"status": "pending", "file_uid": uid, "build_id": b["build_id"]})
	default:
		for _, b := range m.builds {
			for _, f := range b["files"].([]any) {
				id := str(f.(map[string]any)["uid"])
				if r.URL.Path == "/tool/upload/files/"+id {
					m.scans++
					send(map[string]any{"status": m.scan, "file_uid": id, "build_id": b["build_id"]})
					return
				}
			}
		}
		http.NotFound(w, r)
	}
}

func ciTestRunner(t *testing.T) (*ciRunner, *ciMock) {
	t.Helper()
	prior := scanPollInterval
	scanPollInterval = time.Millisecond
	t.Cleanup(func() { scanPollInterval = prior })
	mock := &ciMock{game: ciGame, scan: "clean", builds: make(map[string]map[string]any)}
	srv := httptest.NewServer(http.HandlerFunc(mock.serve))
	t.Cleanup(srv.Close)
	r := &ciRunner{
		dir: t.TempDir(), generation: ciTestGeneration,
		pipeline: ciTestPolicy(t, "sha256:"+strings.Repeat("1", 64)),
		client:   NewClient(srv.URL, "test-access", "test-deploy"),
		head:     func(context.Context) (string, error) { return ciTestCommit, nil },
		status:   func(context.Context) (string, error) { return ciTestGeneration, nil },
		snapshot: func(context.Context, string, string) error { return nil },
		build: func(_ context.Context, dir, tip string, target ciTarget, _ *Client) (buildFileUpload, error) {
			var buf bytes.Buffer
			z := zip.NewWriter(&buf)
			f, err := z.Create("game")
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprint(f, tip, target.name())
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, target.OS+".zip")
			if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			return buildFileUpload{Path: path, Size: int64(buf.Len()), Checksum: fmt.Sprintf("%x", sha256.Sum256(buf.Bytes())), Platform: target.platform(), WebEngine: target.WebEngine, WebVariant: target.WebVariant, WebVersion: target.WebVersion}, nil
		},
	}
	return r, mock
}

func (m *ciMock) counts() (int, int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.posts, m.uploads, m.scans
}

func TestCIStageAndRecover(t *testing.T) {
	r, m := ciTestRunner(t)
	// A newer tip between two targets leaves an incomplete candidate. Reconcile
	// its first clean file when a retry starts with the original commit.
	calls := 0
	r.head = func(context.Context) (string, error) {
		calls++
		if calls == 4 {
			return strings.Repeat("1", 40), nil
		}
		return ciTestCommit, nil
	}
	if _, err := r.run(t.Context()); !errors.Is(err, errCISuperseded) {
		t.Fatalf("wanted superseded, got %v", err)
	}
	if posts, uploads, _ := m.counts(); posts != 1 || uploads != 1 {
		t.Fatalf("%d posts, %d uploads", posts, uploads)
	}
	run, err := r.run(t.Context())
	if err != nil || run.State != "staged" || len(run.Builds) != 6 {
		t.Fatalf("incomplete run: %v %v", run, err)
	}
	if posts, uploads, scans := m.counts(); posts != 6 || uploads != 6 || scans != 7 {
		t.Fatalf("incorrect recovery: %d %d %d", posts, uploads, scans)
	}
	for _, b := range run.Builds {
		if b.Channel != "dev" || b.AppID != ciGame || !strings.HasPrefix(b.ExternalID, ciTestCommit) || len(b.Checksum) != 64 || !validUID(b.FileUID) {
			t.Fatalf("incomplete receipt: %v", b)
		}
	}
	copyRunner := *r
	if got, err := copyRunner.run(t.Context()); err != nil || got.State != "unchanged" {
		t.Fatalf("restart: %s %v", got.State, err)
	}
	if _, uploads, _ := m.counts(); uploads != 6 {
		t.Fatal("repeated completed upload")
	}
}

func TestCIStopsBeforeUpload(t *testing.T) {
	for _, scenario := range []string{"wrong game", "changed generation", "failed target", "cancelled", "no push", "build only", "paused tip"} {
		t.Run(scenario, func(t *testing.T) {
			r, m := ciTestRunner(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch scenario {
			case "wrong game":
				m.game = "unrelated"
			case "changed generation":
				r.generation = strings.Repeat("a", 32)
			case "failed target":
				build := r.build
				r.build = func(ctx context.Context, dir, tip string, tgt ciTarget, c *Client) (buildFileUpload, error) {
					if tgt.OS == "ios" {
						return buildFileUpload{}, errors.New("simulated export failure")
					}
					return build(ctx, dir, tip, tgt, c)
				}
			case "cancelled":
				cancel()
			case "no push":
				r.head = func(context.Context) (string, error) { return "", nil }
			case "paused tip":
				r.paused = ciTestCommit
			case "build only":
				r.client = nil
			}
			got, err := r.run(ctx)
			if scenario == "build only" || scenario == "no push" || scenario == "paused tip" {
				if err != nil || (got.State != "built" && got.State != "waiting" && got.State != "paused") {
					t.Fatalf("%s %v", got.State, err)
				}
			} else if err == nil {
				t.Fatal("expected failure")
			}
			if posts, uploads, _ := m.counts(); posts != 0 || uploads != 0 {
				t.Fatal("unexpected write")
			}
		})
	}
}

func TestCIDirtyScan(t *testing.T) {
	r, m := ciTestRunner(t)
	m.scan = "infected"
	if _, err := r.run(t.Context()); err == nil {
		t.Fatal("accepted infected file")
	}
	if _, err := r.run(t.Context()); err == nil {
		t.Fatal("accepted infected file on restart")
	}
	if posts, uploads, _ := m.counts(); posts != 1 || uploads != 1 {
		t.Fatal("uploaded again or continued to other targets")
	}
	m.mu.Lock()
	m.scan = "clean"
	m.builds["web"]["files"].([]any)[0].(map[string]any)["checksum"] = "different"
	m.mu.Unlock()
	if _, err := r.run(t.Context()); err == nil {
		t.Fatal("adopted unrelated file")
	}
}

func TestCIDockerStopsOnScriptFailure(t *testing.T) {
	image := os.Getenv("CHAUFFEUR_TEST_IMAGE")
	if image == "" {
		t.Skip("requires a local Docker test image")
	}
	dir, tip, repo := ciFixtureRepo(t, "false\necho unexpected > \"$4/game\"\n")
	if err := repo.archive(t.Context(), dir, tip); err != nil {
		t.Fatal(err)
	}
	if _, err := ciBuild(t.Context(), dir, tip, ciTarget{OS: "linux", Arch: "x86_64", Image: image}, nil); err == nil {
		t.Fatal("a failed command must stop the build")
	}
}

func TestCIDockerMatrix(t *testing.T) {
	image := os.Getenv("CHAUFFEUR_TEST_IMAGE")
	if image == "" {
		t.Skip("set CHAUFFEUR_TEST_IMAGE to a trusted local Linux image ID with sh and tar")
	}
	remote, tip, repo := ciFixtureRepo(t, ciFixtureScript)
	r, m := ciTestRunner(t)
	r.pipeline = ciTestPolicy(t, image)
	r.head = func(context.Context) (string, error) {
		return ciTestGit(t, remote, "rev-parse", "refs/heads/main"), nil
	}
	r.snapshot = func(ctx context.Context, dir, sha string) error {
		ciTestGit(t, dir, "clone", "--no-local", "--bare", "--branch", "main", remote, ".")
		return repo.archive(ctx, dir, sha)
	}
	r.build = ciBuild
	t.Setenv("BLAZIUM_SECRET_KEY", "must-not-be-passed")
	t.Setenv("BLAZIUM_ACCESS_TOKEN", "must-not-be-passed")
	run, err := r.run(t.Context())
	if err != nil || run.Commit != tip || run.State != "staged" {
		t.Fatalf("matrix failed: %v", err)
	}
	if posts, uploads, scans := m.counts(); posts != 6 || uploads != 6 || scans != 6 {
		t.Fatal("expected six clean targets")
	}
}
