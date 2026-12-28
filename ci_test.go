package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const ciGame = "6ba7b810-9dad-11d1-80b4-00c04fd430c8"
const ciTestGeneration = "1234567890abcdeffedcba0987654321"
const ciTestCommit = "1234567890abcdef1234567890abcdef12345678"
const ciTestAsset = "synthetic asset content"
const ciTestMatrix = `
targets:
  - {os: web, arch: wasm32, web_engine: web, web_version: "1", web_variant: custom}
  - {os: windows, arch: amd64}
  - {os: linux, arch: x86_64}
  - {os: macos, arch: universal}
  - {os: android, arch: arm64}
  - {os: ios, arch: arm64}
`

func ciTestPolicy(t *testing.T, image string) ciPipeline {
	t.Helper()
	p := filepath.Join(t.TempDir(), "policy.yml")
	if err := os.WriteFile(p, []byte("game_id: "+ciGame+"\nimage: "+image+"\n"+ciTestMatrix), 0600); err != nil {
		t.Fatal(err)
	}
	policy, err := readPipeline(p, ciGame)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestCIPolicy(t *testing.T) {
	image := "sha256:" + strings.Repeat("a", 64)
	p := ciTestPolicy(t, image)
	if p.Targets[1].Arch != "x86_64" || len(p.Targets) != 6 {
		t.Fatal("matrix not normalized")
	}
	p2 := p
	p2.Targets = append([]ciTarget(nil), p.Targets...)
	p2.Targets[1].Image = "sha256:" + strings.Repeat("b", 64)
	version := newCIRun(p, ciTestGeneration, ciTestCommit).Version
	if len(version) > maxVersionLen || version == newCIRun(p2, ciTestGeneration, ciTestCommit).Version || version == newCIRun(p, strings.Repeat("a", 32), ciTestCommit).Version {
		t.Fatal("unsafe version identity")
	}
	for _, entry := range []string{
		"{os: linux, arch: amd64, channel: stable}", "{os: web, arch: wasm32}", "{os: unknown, arch: arm64}",
		"{os: linux, arch: x86, image: unpinned:latest}", "{os: linux, arch: arm64, command: unsafe}",
		"{os: windows, arch: x86_64}, {os: windows, arch: amd64}", "{os: linux, arch: x86, web_pack: browser}",
	} {
		file := filepath.Join(t.TempDir(), "runner.yml")
		if err := os.WriteFile(file, []byte("game_id: "+ciGame+"\nimage: "+image+"\ntargets: ["+entry+"]"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readPipeline(file, ciGame); err == nil {
			t.Fatalf("accepted %s", entry)
		}
	}
}

func ciTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(ciEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v %s", args[0], err, data)
	}
	return strings.TrimSpace(string(data))
}

const ciFixtureScript = `set -eu
test "$(id -u)" = 65532
test ! -e .git
test ! -e /var/run/docker.sock
test -z "${BLAZIUM_SECRET_KEY:-}"
test -z "${BLAZIUM_ACCESS_TOKEN:-}"
test -z "${HTTP_PROXY:-}"
test "$(cat art.bin)" = "synthetic asset content"
test "$(cat game.txt)" = "my demo"
test "${#3}" = 40
printf '%s %s %s' "$1" "$2" "$3" > "$4/game.txt"
if [ "$1" = web ]; then printf '<html>game</html>' > "$4/index.html"; fi
`

// A local Git remote stands in for the approved service, never a developer's
// working copy. Only the synthetic credential and LFS object use HTTP doubles.
func ciFixtureRepo(t *testing.T, script string) (string, string, ciRepository) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	src, remote := t.TempDir(), t.TempDir()
	ciTestGit(t, src, "init", "-b", "main")
	ciTestGit(t, remote, "init", "--bare")
	if err := os.Mkdir(filepath.Join(src, "ci"), 0700); err != nil {
		t.Fatal(err)
	}
	oid := fmt.Sprintf("%x", sha256.Sum256([]byte(ciTestAsset)))
	for name, body := range map[string]string{
		"ci/build.sh": script, "game.txt": "my demo",
		".lfsconfig": "[lfs]\nurl=https://unused.invalid/",
		"art.bin":    fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", oid, len(ciTestAsset)),
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("CHAUFFEUR_TEST_IMAGE") != "" {
		key := filepath.Join(t.TempDir(), "fixture")
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "fixture", "-f", key).CombinedOutput(); err != nil {
			t.Fatalf("test signing key: %v %s", err, out)
		}
		pub, err := os.ReadFile(key + ".pub")
		if err != nil {
			t.Fatal(err)
		}
		allowed := filepath.Join(t.TempDir(), "allowed")
		if err := os.WriteFile(allowed, append([]byte("fixture "), pub...), 0600); err != nil {
			t.Fatal(err)
		}
		ciTestGit(t, src, "config", "gpg.format", "ssh")
		ciTestGit(t, src, "config", "user.signingkey", filepath.ToSlash(key))
		ciTestGit(t, src, "config", "commit.gpgsign", "true")
		ciTestGit(t, remote, "config", "gpg.ssh.allowedSignersFile", filepath.ToSlash(allowed))
	}
	ciTestGit(t, src, "add", ".")
	ciTestGit(t, src, "-c", "user.name=Test", "-c", "user.email=owner@example.invalid", "commit", "-m", "game fixture")
	ciTestGit(t, src, "push", remote, "main")
	tip := ciTestGit(t, remote, "rev-parse", "refs/heads/main")
	if os.Getenv("CHAUFFEUR_TEST_IMAGE") != "" {
		ciTestGit(t, remote, "verify-commit", tip)
	}
	repo := ciRepository{game: "my-game", profile: gitProfile{GameID: ciGame, Token: "fixture-api-only"}}
	oldLogin, oldHTTP := loginHTTPClient, http.DefaultTransport
	t.Cleanup(func() { loginHTTPClient = oldLogin; http.DefaultTransport = oldHTTP })
	loginHTTPClient = func() *http.Client {
		return &http.Client{Transport: gitTestTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != defaultAPIURL+"/public/source/client" {
				return nil, errors.New("unexpected credential request")
			}
			w := httptest.NewRecorder()
			io.WriteString(w, `{"success":true,"data":{"password":"bgg_temporary_fixture","expiry":4000000000}}`)
			return w.Result(), nil
		})}
	}
	http.DefaultTransport = gitTestTransport(func(req *http.Request) (*http.Response, error) {
		user, pass, ok := req.BasicAuth()
		if !ok || user != "chauffeur" || pass != "bgg_temporary_fixture" || req.URL.String() != repo.profile.url()+"/info/lfs/objects/basic/"+oid {
			return nil, errors.New("unexpected LFS destination")
		}
		w := httptest.NewRecorder()
		io.WriteString(w, ciTestAsset)
		return w.Result(), nil
	})
	return remote, tip, repo
}

func TestCIArchive(t *testing.T) {
	remote, tip, repo := ciFixtureRepo(t, ciFixtureScript)
	if err := repo.archive(t.Context(), remote, tip); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(remote, "source.tar"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	files := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name] = string(data)
	}
	if len(files) != 4 || files["art.bin"] != ciTestAsset || files["ci/build.sh"] != ciFixtureScript {
		t.Fatal("source did not match Git and LFS")
	}
	if err := copyCIObject(io.Discard, strings.NewReader("bad"), 3, strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted corrupt object")
	}
	if err := copyCIObject(io.Discard, strings.NewReader("ok!"), 2, fmt.Sprintf("%x", sha256.Sum256([]byte("ok!")))); err == nil {
		t.Fatal("accepted oversized object")
	}
}

func TestCIPack(t *testing.T) {
	for _, test := range []struct {
		name string
		mode byte
		ok   bool
	}{
		{"./game", tar.TypeReg, true}, {"../game", tar.TypeReg, false}, {"./.git/config", tar.TypeReg, false}, {"./game", tar.TypeSymlink, false}, {"./game", tar.TypeLink, false}, {"./C:\\game", tar.TypeReg, false},
	} {
		var src, dst bytes.Buffer
		tw := tar.NewWriter(&src)
		h := &tar.Header{Name: test.name, Typeflag: test.mode, Mode: 0755}
		if test.mode == tar.TypeReg {
			h.Size = 1
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size == 1 {
			tw.Write([]byte("x"))
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		err := ciPack(&src, &dst, ciTarget{}, nil, false)
		if (err == nil) != test.ok {
			t.Fatalf("%s, %d: %v", test.name, test.mode, err)
		}
	}
}

func TestCILock(t *testing.T) {
	file := filepath.Join(t.TempDir(), "runner.lock")
	release, err := ciLock(file)
	if err != nil {
		t.Fatal(err)
	}
	if unlock, err := ciLock(file); err == nil {
		unlock()
		t.Fatal("accepted a second watcher")
	}
	release()
	unlock, err := ciLock(file)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestCIDockerPolicy(t *testing.T) {
	t.Setenv("BLAZIUM_SECRET_KEY", "test-value")
	t.Setenv("DOCKER_HOST", "test-value")
	t.Setenv("HTTP_PROXY", "test-value")
	command := ciContainer(t.Context(), t.TempDir(), "test", ciTestCommit, ciTarget{OS: "linux", Arch: "x86_64", Image: "sha256:" + strings.Repeat("3", 64)})
	args := strings.Join(command.Args, " ")
	if strings.Contains(strings.Join(command.Env, " "), "test-value") || strings.Contains(args, "test-value") || strings.Contains(args, "--volume") || strings.Contains(args, "--mount") {
		t.Fatal("unexpected settings")
	}
	for _, want := range []string{"--cap-drop=ALL", "--network=none", "--read-only", "--pull=never", "--pids-limit=256", "--user=65532:65532", "--security-opt=no-new-privileges", "--memory=4g", "--cpus=2"} {
		if !strings.Contains(args, want) {
			t.Fatal("missing " + want)
		}
	}
}
