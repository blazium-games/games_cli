package main

import (
	"bytes"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"strings"

	xdraw "golang.org/x/image/draw"
)

const fitFlagHelp = "Scale an image down to fit the slot (keeps its aspect ratio) instead of rejecting it"

// isOversize reports whether a checkImage error is about the slot's size limits
// rather than its type, aspect ratio or minimum size.
func isOversize(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "maximum is") || strings.Contains(msg, "must be at most")
}

// prepareImage returns the file to upload for path. Without fit it returns path
// unchanged. With fit, an image larger than the slot's maximum width or height is
// scaled down to fit inside it, keeping its aspect ratio, and an image over the
// byte limit is re-encoded. The new file is a temporary file that cleanup removes.
// An image that already fits is returned unchanged. Images are never enlarged.
func prepareImage(path string, slot imageSlot, fit bool) (string, func(), error) {
	noop := func() {}
	if !fit {
		return path, noop, nil
	}
	f, err := openNoSymlink(path)
	if err != nil {
		return path, noop, nil // checkImage reports unreadable paths, directories and symlinks
	}
	data, err := io.ReadAll(f)
	f.Close()
	if err != nil {
		return "", noop, usageErrorf("cannot read image %s: %v", path, err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return path, noop, nil // checkImage reports the decode error
	}
	tooBig := cfg.Width > slot.maxW || cfg.Height > slot.maxH
	tooHeavy := int64(len(data)) > slot.maxBytes
	if !tooBig && !tooHeavy {
		return path, noop, nil
	}
	if format == "gif" {
		g, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return "", noop, usageErrorf("%s could not be decoded as an image: %v", path, err)
		}
		if len(g.Image) > 1 {
			return "", noop, usageErrorf("%s is an animated GIF, and --fit cannot scale it. Export one frame as PNG and try again.", path)
		}
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", noop, usageErrorf("%s could not be decoded as an image: %v", path, err)
	}
	if tooBig {
		img = scaleToFit(img, slot.maxW, slot.maxH)
	}
	out, ext, err := encodeFitted(img, format, slot.maxBytes)
	if err != nil {
		return "", noop, usageErrorf("cannot resize %s: %v", path, err)
	}
	tmp, err := os.CreateTemp("", "chauffeur-fit-*"+ext)
	if err != nil {
		return "", noop, err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := tmp.Write(out); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", noop, err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", noop, err
	}
	return name, cleanup, nil
}

// scaleToFit scales src down so both sides fit within maxW x maxH. Each side is
// rounded down, so the result never exceeds the bounds.
func scaleToFit(src image.Image, maxW, maxH int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	scale := math.Min(float64(maxW)/float64(w), float64(maxH)/float64(h))
	nw := max(1, int(math.Floor(float64(w)*scale)))
	nh := max(1, int(math.Floor(float64(h)*scale)))
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	return dst
}

// encodeFitted encodes img as PNG, or as JPEG when the source was a JPEG or the PNG
// is over the byte limit. It returns the bytes and the file extension to use.
func encodeFitted(img image.Image, format string, maxBytes int64) ([]byte, string, error) {
	if format != "jpeg" {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		if int64(buf.Len()) <= maxBytes {
			return buf.Bytes(), ".png", nil
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), ".jpg", nil
}
