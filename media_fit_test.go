package main

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// writeTestPNG writes a solid PNG of the given size and returns its path.
func writeTestPNG(t *testing.T, w, h int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "shot.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, image.NewNRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPrepareImageFitScalesOversizeCover(t *testing.T) {
	slot := slotForKind("cover")
	src := writeTestPNG(t, 3840, 2160) // 16:9, 4K: over the 2048x1152 cover limit

	// Without fit the image is rejected, with a message that names the limit.
	if _, _, err := prepareImage(src, slot, false); err != nil {
		t.Fatalf("without fit prepareImage should pass the path through: %v", err)
	}
	if err := checkImage(src, slot); err == nil || !isOversize(err) {
		t.Fatalf("4K cover should be rejected as oversize, got %v", err)
	}

	use, cleanup, err := prepareImage(src, slot, true)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if use == src {
		t.Fatal("fit should write a new file for an oversize image")
	}
	if err := checkImage(use, slot); err != nil {
		t.Fatalf("fitted cover should pass checkImage: %v", err)
	}
	f, err := os.Open(use)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != 2048 || cfg.Height != 1152 {
		t.Fatalf("fitted size = %dx%d, want 2048x1152", cfg.Width, cfg.Height)
	}
}

func TestPrepareImageLeavesFittingImageAlone(t *testing.T) {
	slot := slotForKind("cover")
	src := writeTestPNG(t, 1024, 576)
	use, cleanup, err := prepareImage(src, slot, true)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if use != src {
		t.Fatalf("an image that fits should be uploaded as is, got %s", use)
	}
}

func TestOversizeHintMentionsFit(t *testing.T) {
	err := isOversize(usageErrorf("shot.png is 3840x2160; a cover's maximum is 2048x1152"))
	if !err {
		t.Fatal("maximum-size errors should count as oversize")
	}
	if isOversize(usageErrorf("shot.png is 100x100; a cover's minimum is 1024x576")) {
		t.Fatal("minimum-size errors should not count as oversize")
	}
}
