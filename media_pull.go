package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

var imageExt = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}

// pullImage saves one store image as <base>.<ext>, the extension chosen from
// the bytes. Store images are public CDN files, so no key is sent.
func pullImage(c *Client, dir, base, link string, force bool) pullItem {
	it := pullItem{ID: base, Name: base}
	if link == "" {
		it.Status, it.Error = "failed", "no image URL"
		return it
	}
	if !force {
		for _, ext := range imageExt {
			if st, err := os.Lstat(filepath.Join(dir, base+ext)); err == nil && st.Mode().IsRegular() {
				it.Name, it.Status, it.Bytes = base+ext, "kept", st.Size()
				return it
			}
		}
	}
	body, err := c.DownloadBytes(link)
	if err != nil {
		it.Status, it.Error = "failed", err.Error()
		return it
	}
	ext, ok := imageExt[http.DetectContentType(body)]
	if !ok {
		it.Status, it.Error = "failed", "the file is not a PNG, JPEG, GIF or WebP image"
		return it
	}
	dest, err := fileInDir(dir, base+ext)
	if err == nil {
		err = writePrivateFile(dest, body)
	}
	if err != nil {
		it.Status, it.Error = "failed", err.Error()
		return it
	}
	it.Name, it.Status, it.Bytes = base+ext, "saved", int64(len(body))
	return it
}

var mediaPullCmd = &cobra.Command{
	Use:   "pull",
	Short: "Save the cover, thumbnail and gallery images to a directory",
	Long: `Save the store page images of the game into --dir: cover.<ext>, thumbnail.<ext>
and gallery-<position>-<uid>.<ext>. The extension comes from the image itself.
An image already there is kept (--force fetches it again). One failed image
does not stop the others; the command exits 2 when any failed.

` + mediaAuthNote,
	Example: "  chauffeur media pull --dir ./store-art",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, _ := cmd.Flags().GetString("dir")
		force, _ := cmd.Flags().GetBool("force")
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		m, err := getMedia(c)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		var items []pullItem
		add := func(it pullItem) {
			items = append(items, it)
			if !jsonOutput {
				logf("%s  %s  %s\n", it.Name, it.Status, it.Error)
			}
		}
		if m.Cover != "" {
			add(pullImage(c, dir, "cover", m.Cover, force))
		}
		if m.Thumbnail != "" {
			add(pullImage(c, dir, "thumbnail", m.Thumbnail, force))
		}
		for _, g := range m.Gallery {
			if !buildIDRe.MatchString(g.UID) {
				add(pullItem{ID: g.UID, Name: "gallery", Status: "failed", Error: "the listing has an image id the CLI will not write to disk"})
				continue
			}
			add(pullImage(c, dir, fmt.Sprintf("gallery-%02d-%s", g.Position, strings.ToLower(g.UID)), g.URL, force))
		}
		failed := 0
		for _, it := range items {
			if it.Status == "failed" {
				failed++
			}
		}
		return pullResult("images", dir, items, failed, false)
	},
}

func init() {
	mediaPullCmd.Flags().String("dir", ".", "Directory to save into")
	mediaPullCmd.Flags().Bool("force", false, "Fetch images again even when they are already in --dir")
	mediaCmd.AddCommand(mediaPullCmd)
}
