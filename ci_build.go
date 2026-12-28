package main

import (
	"archive/tar"
	"archive/zip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The script and toolchain only see this container's filesystem. Input and
// output are byte streams. There are no bind mounts and no inherited env.
const ciScript = `set -eu
umask 022
mkdir /work/src /work/out /work/home /work/tmp
cd /work/src
tar -xf -
sh -e ci/build.sh "$1" "$2" "$3" /work/out </dev/null >&2
cd /work/out
tar -cf - .
`

func ciDocker(ctx context.Context, dir string, args ...string) *exec.Cmd {
	// Ignore the operator's Docker config, including automatically injected proxy
	// secrets. The local daemon must already have the exact image.
	cmd := exec.CommandContext(ctx, "docker", append([]string{"--config", filepath.Join(dir, "docker")}, args...)...)
	cmd.Dir = dir
	cmd.Env = ciEnv()
	return cmd
}

func ciContainer(ctx context.Context, dir, name, commit string, t ciTarget) *exec.Cmd {
	return ciDocker(ctx, dir, "run", "--name", name, "--rm", "--pull=never", "-i",
		"--network=none", "--read-only", "--user=65532:65532", "--cap-drop=ALL", "--security-opt=no-new-privileges",
		"--cpus=2", "--memory=4g", "--memory-swap=4g", "--pids-limit=256", "--log-driver=none",
		"--tmpfs=/work:rw,exec,nosuid,nodev,size=3g,mode=1777", "--env=HOME=/work/home", "--env=TMPDIR=/work/tmp",
		"--entrypoint=/bin/sh", t.Image, "-c", ciScript, "build", t.OS, t.Arch, commit)
}

func ciBuild(ctx context.Context, dir, commit string, t ciTarget, client *Client) (buildFileUpload, error) {
	var u buildFileUpload
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	allow, unreadable := client.pageHosts(&FilesAsset{WebEngine: t.WebEngine})
	source, err := os.Open(filepath.Join(dir, "source.tar"))
	if err != nil {
		return u, err
	}
	defer source.Close()
	output := filepath.Join(dir, t.OS+"-"+t.Arch+".zip")
	f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return u, err
	}
	defer f.Close()
	name := "chauffeur-ci-" + rand.Text()
	cmd := ciContainer(ctx, dir, name, commit, t)
	cmd.Stdin = source
	out, err := cmd.StdoutPipe()
	if err != nil {
		return u, err
	}
	if err := cmd.Start(); err != nil {
		return u, fmt.Errorf("start the local Docker daemon and check your pinned image: %w", err)
	}
	packErr := ciPack(out, f, t, allow, unreadable)
	// If validation fails, stop reading, including when a script writes forever.
	if packErr != nil {
		cancel()
	}
	runErr := cmd.Wait()
	if ctx.Err() != nil {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		_ = ciDocker(cleanup, dir, "rm", "-f", name).Run()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return u, errors.New("the 30 minute target limit expired")
	}
	if runErr != nil && packErr == nil {
		return u, fmt.Errorf("check the local image, ci/build.sh and its tests: %w", runErr)
	}
	if packErr != nil {
		return u, packErr
	}
	if err := f.Close(); err != nil {
		return u, err
	}
	st, err := os.Stat(output)
	if err != nil {
		return u, err
	}
	checksum, err := CalculateSHA256(output)
	if err != nil {
		return u, err
	}
	return buildFileUpload{Path: output, Size: st.Size(), Checksum: checksum, Platform: t.platform(),
		WebEngine: t.WebEngine, WebVersion: t.WebVersion, WebVariant: t.WebVariant, WebPack: t.WebPack, ExportTargets: t.ExportTargets}, nil
}

// Never extract a builder-controlled path onto the runner. Repackage regular
// files only, with stable timestamps and without setuid or special modes.
func ciPack(src io.Reader, dst io.Writer, t ciTarget, allow pageAllow, unreadable bool) error {
	bounded := &io.LimitedReader{R: src, N: ciMaxBytes + (128 << 20)}
	tr := tar.NewReader(bounded)
	zw := zip.NewWriter(dst)
	seen := map[string]bool{}
	var total int64
	index := false
	for i := 0; ; i++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || i >= ciMaxFiles {
			return errors.New("invalid or oversized build archive")
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		name := strings.TrimPrefix(h.Name, "./")
		key := strings.ToLower(name)
		if h.Typeflag != tar.TypeReg || !ciPath(name) || seen[key] || h.Size < 0 || h.Size > ciMaxBytes-total {
			return errors.New("build output contains an unsafe, duplicate or oversized entry")
		}
		seen[key] = true
		total += h.Size
		if name == "index.html" && h.Size > 0 {
			index = true
		}
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(0644 | os.FileMode(h.Mode&0111))
		file, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		if pageEngine(t.WebEngine) {
			if reservedPageName(name) || reservedPageName(filepath.Base(name)) {
				return errors.New("output includes a reserved web player file")
			}
			if scannedPageExt(name) {
				if h.Size > webTextFileLimit {
					return errors.New("web text file is too large to check")
				}
				body, err := io.ReadAll(tr)
				if err != nil {
					return err
				}
				if err := rejectPageText(name, body, allow, unreadable); err != nil {
					return err
				}
				if _, err := file.Write(body); err != nil {
					return err
				}
				continue
			}
		}
		if _, err := io.CopyN(file, tr, h.Size); err != nil {
			return err
		}
	}
	if _, err := io.Copy(io.Discard, bounded); err != nil {
		return err
	}
	if bounded.N == 0 {
		return errors.New("build output stream is too large")
	}
	if total == 0 {
		return errors.New("no build files. Check Docker, the pinned image and ci/build.sh. Write output to the fourth argument")
	}
	if pageEngine(t.WebEngine) && !index {
		return errors.New("the web build needs index.html at the root")
	}
	return zw.Close()
}
