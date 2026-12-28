package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const ciMaxBytes int64 = 2 << 30
const ciMaxFiles = 100000

type ciRepository struct {
	game    string
	profile gitProfile
}

func (r ciRepository) generation(ctx context.Context) (string, error) {
	s, err := r.profile.call(ctx, "status")
	if err != nil {
		return "", err
	}
	if s.GameID != r.profile.GameID || !s.Ready || s.URL != r.profile.url() || !ciGeneration.MatchString(s.Generation) {
		return "", errors.New("check the private repository and device approval with chauffeur repo status")
	}
	return s.Generation, nil
}

// Start from an allowlist so deploy credentials, Git overrides and Docker
// settings from the caller cannot change checkout or enter a build container.
func ciEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "TMPDIR", "USERPROFILE", "HOME", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "LANG"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func (r ciRepository) git(ctx context.Context, dir string, args ...string) *exec.Cmd {
	opts := []string{"-c", "http.followRedirects=false", "-c", "credential.useHttpPath=true", "-c", "credential.helper=", "-c", "credential.helper=!chauffeur git-credential --game " + r.game, "-c", "core.hooksPath=" + filepath.ToSlash(filepath.Join(dir, "no-hooks"))}
	c := exec.CommandContext(ctx, "git", append(opts, args...)...)
	c.Dir = dir
	c.Env = append(ciEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https", "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir), "GIT_NO_REPLACE_OBJECTS=1")
	return c
}

func runCIGit(c *exec.Cmd) error {
	var diag gitDiagnostics
	c.Stderr = &diag
	if err := c.Run(); err != nil {
		if diag.retry != nil {
			return diag.retry
		}
		return fmt.Errorf("could not run Git. Check the approved login and that git and chauffeur are on PATH: %w", err)
	}
	return nil
}

func (r ciRepository) head(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "chauffeur-tip-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	c := r.git(ctx, dir, "ls-remote", "--refs", r.profile.url(), "refs/heads/main")
	var out bytes.Buffer
	c.Stdout = &out
	if err := runCIGit(c); err != nil {
		return "", err
	}
	if out.Len() == 0 {
		return "", nil
	}
	hash, ref, ok := strings.Cut(strings.TrimSpace(out.String()), "\t")
	if !ok || ref != "refs/heads/main" || !ciCommit.MatchString(hash) {
		return "", errors.New("unexpected response for main")
	}
	return hash, nil
}

func (r ciRepository) snapshot(ctx context.Context, dir, commit string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	if err := runCIGit(r.git(ctx, dir, "init", "--bare", "--quiet", "--template=", ".")); err != nil {
		return err
	}
	if err := runCIGit(r.git(ctx, dir, "fetch", "--quiet", "--no-tags", "--depth=1", r.profile.url(), "refs/heads/main")); err != nil {
		return err
	}
	got, err := r.git(ctx, dir, "rev-parse", "--verify", "FETCH_HEAD^{commit}").Output()
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(got)) != commit {
		return errCISuperseded
	}
	return r.archive(ctx, dir, commit)
}

func ciPath(name string) bool {
	if !fs.ValidPath(name) || name == "." || len(name) > 1024 || strings.ContainsAny(name, "\\:") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.EqualFold(part, ".git") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	return true
}

var ciPointer = regexp.MustCompile(`^version https://git-lfs.github.com/spec/v1\noid sha256:([0-9a-f]{64})\nsize ([0-9]+)\n?$`)

// Read blobs, never a working tree. In particular, never run a checkout
// filter, consult .lfsconfig or copy .git into the input stream.
func (r ciRepository) archive(ctx context.Context, dir, commit string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f, err := os.OpenFile(filepath.Join(dir, "source.tar"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	tree := r.git(ctx, dir, "ls-tree", "-rz", commit)
	list, err := tree.StdoutPipe()
	if err != nil {
		return err
	}
	if err := tree.Start(); err != nil {
		return err
	}
	defer func() {
		if tree.ProcessState == nil {
			cancel()
			_ = tree.Wait()
		}
	}()
	blobs := r.git(ctx, dir, "cat-file", "--batch")
	input, err := blobs.StdinPipe()
	if err != nil {
		return err
	}
	output, err := blobs.StdoutPipe()
	if err != nil {
		return err
	}
	if err := blobs.Start(); err != nil {
		return err
	}
	defer func() {
		if blobs.ProcessState == nil {
			cancel()
			_ = blobs.Wait()
		}
	}()
	lines, b := bufio.NewReader(list), bufio.NewReader(output)
	var used int64
	var credential gitResult
	script := false
	for n := 0; ; n++ {
		line, err := lines.ReadSlice(0)
		if err == io.EOF && len(line) == 0 {
			break
		}
		if err != nil || n >= ciMaxFiles {
			return errors.New("invalid or oversized Git tree")
		}
		meta, name, _ := strings.Cut(string(line[:len(line)-1]), "\t")
		parts := strings.Fields(meta)
		if len(parts) != 3 || parts[1] != "blob" || (parts[0] != "100644" && parts[0] != "100755") || !ciCommit.MatchString(parts[2]) || !ciPath(name) {
			return errors.New("use regular files with portable names. Links and submodules are unsupported")
		}
		if name == "ci/build.sh" {
			script = true
		}
		if _, err := fmt.Fprintln(input, parts[2]); err != nil {
			return err
		}
		head, err := b.ReadString('\n')
		fields := strings.Fields(head)
		if err != nil || len(fields) != 3 || fields[0] != parts[2] || fields[1] != "blob" {
			return errors.New("missing Git blob")
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 || size > ciMaxBytes-used {
			return errors.New("source snapshot exceeds 2 GiB")
		}
		var src io.Reader = b
		var oid string
		if size <= 1024 {
			raw := make([]byte, size)
			if _, err := io.ReadFull(b, raw); err != nil {
				return err
			}
			src = bytes.NewReader(raw)
			if bytes.HasPrefix(raw, []byte("version https://git-lfs.github.com/")) {
				m := ciPointer.FindSubmatch(raw)
				if m == nil {
					return errors.New("invalid Git LFS pointer")
				}
				oid = string(m[1])
				size, err = strconv.ParseInt(string(m[2]), 10, 64)
				if err != nil || size > ciMaxBytes-used {
					return errors.New("the Git LFS data exceeds the 2 GiB snapshot limit")
				}
			}
		}
		used += size
		mode := int64(0644)
		if parts[0] == "100755" {
			mode = 0755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: size, Mode: mode}); err != nil {
			return err
		}
		if oid != "" {
			if err := r.lfs(ctx, &credential, oid, size, tw); err != nil {
				return err
			}
		} else if _, err := io.CopyN(tw, src, size); err != nil {
			return err
		}
		if end, err := b.ReadByte(); err != nil || end != '\n' {
			return errors.New("incomplete Git blob")
		}
	}
	if err := tree.Wait(); err != nil {
		return err
	}
	if err := input.Close(); err != nil {
		return err
	}
	if err := blobs.Wait(); err != nil {
		return err
	}
	if !script {
		return errors.New("add ci/build.sh to the game and push it to main")
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return f.Sync()
}

func (r ciRepository) lfs(ctx context.Context, grant *gitResult, oid string, size int64, dst io.Writer) error {
	if grant.Expiry <= time.Now().Unix()+20 {
		result, err := r.profile.call(ctx, "credential")
		if err != nil {
			return err
		}
		if !strings.HasPrefix(result.Password, "bgg_") || !loginOpaqueRe.MatchString(result.Password) || result.Expiry <= time.Now().Unix() {
			return errors.New("missing Git LFS credential")
		}
		*grant = result
	}
	req, err := http.NewRequestWithContext(ctx, "GET", r.profile.url()+"/info/lfs/objects/basic/"+oid, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth("chauffeur", grant.Password)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("could not download a Git LFS object")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("missing Git LFS object (HTTP %d)", resp.StatusCode)
	}
	return copyCIObject(dst, resp.Body, size, oid)
}

func copyCIObject(dst io.Writer, src io.Reader, size int64, oid string) error {
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, digest), io.LimitReader(src, size+1))
	if err != nil || n != size || fmt.Sprintf("%x", digest.Sum(nil)) != oid {
		return errors.New("unexpected Git LFS object size or SHA-256")
	}
	return nil
}
