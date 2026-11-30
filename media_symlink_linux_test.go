//go:build linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// flipEntry exchanges name in dir between a real directory entry and a symlink
// to secretTarget. Both entries exist for the whole race.
func flipEntry(t *testing.T, dir, name, secretTarget string, seed func(path string) error) (stop func()) {
	t.Helper()
	realName := name + ".real"
	symName := name + ".link"
	if err := seed(filepath.Join(dir, realName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretTarget, filepath.Join(dir, symName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, realName), filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	if err := seed(filepath.Join(dir, realName)); err != nil {
		t.Fatal(err)
	}
	dirfd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stopped:
				return
			default:
				_ = unix.Renameat2(dirfd, symName, dirfd, name, unix.RENAME_EXCHANGE)
				_ = unix.Renameat2(dirfd, realName, dirfd, name, unix.RENAME_EXCHANGE)
			}
		}
	}()
	return func() {
		close(stopped)
		<-done
		_ = unix.Close(dirfd)
	}
}

func assertUploadSawBothStates(t *testing.T, regular, secret []byte, rounds int, upload func() error, bodies func() [][]byte, reset func()) {
	t.Helper()
	successes, refusals := 0, 0
	for i := 0; i < rounds; i++ {
		reset()
		err := upload()
		got := bodies()
		for _, body := range got {
			if bytes.Equal(body, secret) {
				t.Fatalf("upload followed a symlink swapped in between lookup and open (round %d, call error %v)", i, err)
			}
		}
		switch {
		case err != nil:
			if len(got) != 0 {
				t.Fatalf("round %d refused the path after sending %d file part(s)", i, len(got))
			}
			refusals++
		case len(got) != 1 || !bytes.Equal(got[0], regular):
			t.Fatalf("round %d uploaded %#v, want the project image (%d bytes)", i, lengths(got), len(regular))
		default:
			successes++
		}
	}
	if successes == 0 || refusals == 0 {
		t.Fatalf("race saw %d uploads and %d refusals; want both, so the swap was live", successes, refusals)
	}
}

func lengths(parts [][]byte) []int {
	out := make([]int, len(parts))
	for i, p := range parts {
		out[i] = len(p)
	}
	return out
}

func TestStoreImageSymlinkSwapBeforeUpload(t *testing.T) {
	cap, srv := mediaTestServer(t)
	client := testClient(srv.URL)
	dir := t.TempDir()
	secretPath := filepath.Join(t.TempDir(), "secret.png")
	secret := writeMarkedImage(t, secretPath, 960, 540, 70, encodePNG)
	regular := writeMarkedImage(t, filepath.Join(dir, "held.png"), 960, 540, 71, encodePNG)
	stop := flipEntry(t, dir, "thumb.png", secretPath, func(path string) error {
		return os.WriteFile(path, regular, 0o644)
	})
	defer stop()
	assertUploadSawBothStates(t, regular, secret, symlinkRaceRounds, func() error {
		_, err := addMedia(client, "thumbnail", []string{filepath.Join(dir, "thumb.png")}, -1)
		return err
	}, cap.bodies, cap.reset)
}

func TestStoreImageSymlinkDirectorySwapBeforeUpload(t *testing.T) {
	cap, srv := mediaTestServer(t)
	client := testClient(srv.URL)
	dir := t.TempDir()
	secretDir := t.TempDir()
	secret := writeMarkedImage(t, filepath.Join(secretDir, "cover.png"), 1024, 576, 80, encodePNG)
	regular := writeMarkedImage(t, filepath.Join(dir, "held-cover.png"), 1024, 576, 81, encodePNG)
	stop := flipEntry(t, dir, "art", secretDir, func(path string) error {
		if err := os.Mkdir(path, 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(path, "cover.png"), regular, 0o644)
	})
	defer stop()
	assertUploadSawBothStates(t, regular, secret, symlinkRaceRounds, func() error {
		_, err := addMedia(client, "cover", []string{filepath.Join(dir, "art", "cover.png")}, -1)
		return err
	}, cap.bodies, cap.reset)
}
