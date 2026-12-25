package main

import (
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	_ "golang.org/x/image/webp"
)

var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// checkImage validates one image the way games_service does: type sniffed from
// the bytes (not the extension), then the slot's pixel bounds, aspect and file size.
func checkImage(path string, slot imageSlot) error {
	f, _, err := openImage(path, slot)
	if err != nil {
		return err
	}
	return f.Close()
}

// openImage opens path without following a symlink and checks it as
// checkImage does. It returns the open file and the size that was checked;
// upload exactly those bytes from that handle.
func openImage(path string, slot imageSlot) (*os.File, int64, error) {
	f, err := openNoSymlink(path)
	if err != nil {
		return nil, 0, usageErrorf("cannot open image %s: %v", path, err)
	}
	size, err := checkImageFile(f, path, slot)
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, size, nil
}

func checkImageFile(f *os.File, path string, slot imageSlot) (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, usageErrorf("cannot read image %s: %v", path, err)
	}
	if st.Size() > slot.maxBytes {
		return 0, usageErrorf("%s is %s; %s must be at most %s", path, sizeText(st.Size()), slot.article(), imageByteText(slot.maxBytes))
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(io.NewSectionReader(f, 0, st.Size()), head)
	ctype := http.DetectContentType(head[:n])
	if !imageTypes[ctype] {
		return 0, usageErrorf("%s is %s; %s must be PNG, JPEG, GIF or WebP", path, ctype, slot.article())
	}
	cfg, _, err := image.DecodeConfig(io.NewSectionReader(f, 0, st.Size()))
	if err != nil {
		return 0, usageErrorf("%s could not be decoded as an image: %v", path, err)
	}
	if cfg.Width < slot.minW || cfg.Height < slot.minH {
		return 0, usageErrorf("%s is %dx%d; %s minimum is %dx%d", path, cfg.Width, cfg.Height, slot.article()+"'s", slot.minW, slot.minH)
	}
	if cfg.Width > slot.maxW || cfg.Height > slot.maxH {
		return 0, usageErrorf("%s is %dx%d; %s maximum is %dx%d", path, cfg.Width, cfg.Height, slot.article()+"'s", slot.maxW, slot.maxH)
	}
	ratio := float64(cfg.Width) / float64(cfg.Height)
	if ratio < slot.ratioMin || ratio > slot.ratioMax {
		return 0, usageErrorf("%s is %dx%d; %s must be %s", path, cfg.Width, cfg.Height, slot.article(), slot.shape())
	}
	return st.Size(), nil
}

// mediaState is GET /tool/media.
type mediaState struct {
	GameUID    string         `json:"game_uid"`
	Cover      string         `json:"cover"`
	Thumbnail  string         `json:"thumbnail"`
	Gallery    []galleryImage `json:"gallery"`
	GalleryMax int            `json:"gallery_max"`
}

type galleryImage struct {
	UID      string `json:"uid"`
	URL      string `json:"url"`
	Position int    `json:"position"`
}

func parseMedia(data map[string]any) mediaState {
	m := mediaState{GalleryMax: maxGalleryImages}
	m.GameUID, _ = data["game_uid"].(string)
	m.Cover, _ = data["cover"].(string)
	m.Thumbnail, _ = data["thumbnail"].(string)
	if n := int(int64Of(data["gallery_max"])); n > 0 {
		m.GalleryMax = n
	}
	items, _ := data["gallery"].([]any)
	for _, it := range items {
		g, ok := it.(map[string]any)
		if !ok {
			continue
		}
		uid, _ := g["uid"].(string)
		u, _ := g["url"].(string)
		m.Gallery = append(m.Gallery, galleryImage{UID: uid, URL: u, Position: int(int64Of(g["position"]))})
	}
	return m
}

func (m mediaState) uids() []string {
	out := make([]string, len(m.Gallery))
	for i, g := range m.Gallery {
		out[i] = g.UID
	}
	return out
}

func getMedia(c *Client) (mediaState, error) {
	resp, err := c.GetJSON("/tool/media")
	if err != nil {
		return mediaState{}, err
	}
	return parseMedia(resp.Data), nil
}

// addMedia uploads a cover, a thumbnail, or 1-10 gallery images. position < 0
// appends gallery images.
func addMedia(c *Client, kind string, paths []string, position int) (mediaState, error) {
	return addMediaFit(c, kind, paths, position, false)
}

// addMediaFit is addMedia. With fit, an image larger than the slot allows is
// scaled down to fit before upload (see prepareImage).
func addMediaFit(c *Client, kind string, paths []string, position int, fit bool) (mediaState, error) {
	switch kind {
	case "cover", "thumbnail":
		if len(paths) != 1 {
			return mediaState{}, usageErrorf("%s takes exactly one image", kind)
		}
	case "gallery":
		if len(paths) == 0 || len(paths) > maxGalleryPerRequest {
			return mediaState{}, usageErrorf("add 1-%d gallery images at a time", maxGalleryPerRequest)
		}
	default:
		return mediaState{}, usageErrorf("kind must be cover, thumbnail or gallery")
	}
	if position >= maxGalleryImages {
		return mediaState{}, usageErrorf("--position must be 0-%d", maxGalleryImages-1)
	}
	slot := slotForKind(kind)
	files := make([]formFile, 0, len(paths))
	var cleanups []func()
	defer func() {
		for _, f := range files {
			f.File.Close()
		}
		for _, cleanup := range cleanups {
			cleanup()
		}
	}()
	for _, p := range paths {
		use, cleanup, err := prepareImage(p, slot, fit)
		if err != nil {
			return mediaState{}, err
		}
		cleanups = append(cleanups, cleanup)
		f, size, err := openImage(use, slot)
		if err != nil {
			if !fit && isOversize(err) {
				return mediaState{}, usageErrorf("%v Run again with --fit to scale it down.", err)
			}
			return mediaState{}, err
		}
		files = append(files, formFile{Field: "file", Path: use, File: f, Length: size})
	}
	fields := []formField{{"kind", kind}}
	if position >= 0 && kind == "gallery" {
		fields = append(fields, formField{"position", strconv.Itoa(position)})
	}
	resp, _, err := c.PostMultipart(c.buildURL("/tool/media"), fields, files, nil)
	if err != nil {
		return mediaState{}, err
	}
	return parseMedia(resp.Data), nil
}

// uploadMediaSpec applies a build.yml media section and legacy images list.
func uploadMediaSpec(c *Client, m *MediaSpec, legacyImages []string) (*mediaState, error) {
	var gallery []string
	gallery = append(gallery, legacyImages...)
	if m != nil {
		gallery = append(gallery, m.Gallery...)
	}
	var last *mediaState
	if m != nil {
		for _, kv := range [][2]string{{"cover", m.Cover}, {"thumbnail", m.Thumbnail}} {
			if kv[1] == "" {
				continue
			}
			logf("Uploading %s %s...\n", kv[0], kv[1])
			st, err := addMedia(c, kv[0], []string{kv[1]}, -1)
			if err != nil {
				return nil, err
			}
			last = &st
		}
	}
	for start := 0; start < len(gallery); start += maxGalleryPerRequest {
		batch := gallery[start:min(start+maxGalleryPerRequest, len(gallery))]
		logf("Uploading %d gallery image(s)...\n", len(batch))
		st, err := addMedia(c, "gallery", batch, -1)
		if err != nil {
			return nil, err
		}
		last = &st
	}
	return last, nil
}

// reorderMove moves uid to index to within order.
func reorderMove(order []string, uid string, to int) ([]string, error) {
	i := slices.Index(order, uid)
	if i < 0 {
		return nil, usageErrorf("%s is not in the gallery (see chauffeur media list)", uid)
	}
	if to < 0 || to >= len(order) {
		return nil, usageErrorf("--to must be 0-%d", len(order)-1)
	}
	out := slices.Delete(slices.Clone(order), i, i+1)
	return slices.Insert(out, to, uid), nil
}

// validateOrder checks that order is an exact permutation of current.
func validateOrder(order, current []string) error {
	if len(order) != len(current) {
		return usageErrorf("give all %d gallery image uids; got %d", len(current), len(order))
	}
	seen := map[string]bool{}
	for _, u := range order {
		if !slices.Contains(current, u) {
			return usageErrorf("%s is not in the gallery", u)
		}
		if seen[u] {
			return usageErrorf("%s is listed twice", u)
		}
		seen[u] = true
	}
	return nil
}

func printMedia(m mediaState) {
	show := func(v string) string {
		if v == "" {
			return "(none)"
		}
		return v
	}
	logf("Cover:     %s\n", show(m.Cover))
	logf("Thumbnail: %s\n", show(m.Thumbnail))
	logf("Gallery:   %d of %d\n", len(m.Gallery), m.GalleryMax)
	for _, g := range m.Gallery {
		logf("  %2d  %s  %s\n", g.Position, g.UID, g.URL)
	}
}

func mediaResult(action string, m mediaState) error {
	if !jsonOutput {
		printMedia(m)
		return nil
	}
	return emit(map[string]any{"ok": true, "action": action, "media": m})
}

const mediaAuthNote = `Authenticates with the game's deploy key: BLAZIUM_ACCESS_TOKEN and
BLAZIUM_SECRET_KEY (or --secret-stdin).`

var mediaCmd = &cobra.Command{
	Use:   "media",
	Short: "Manage store page images (cover, thumbnail, gallery)",
	Long: `Manage the store page images of the game that owns the deploy key.

Images must be PNG, JPEG, GIF or WebP. The type is checked from the file
contents, not the extension.

  Thumbnail:  960x540 to 1920x1080, 16:9, at most 5 MB.
  Cover:      1024x576 to 2048x1152, 16:9, at most 8 MB.
  Screenshot: 1280x720 to 2048x1152, 16:9, at most 10 MB.

The gallery holds up to 20 screenshots; a public listing needs at least 4,
a cover and a thumbnail.

` + mediaAuthNote,
	Example: `  chauffeur media list
  chauffeur media cover art/cover.png
  chauffeur media add shots/*.png --position 0
  chauffeur media move 5f1c...-uid --to 2`,
}

var mediaListCmd = &cobra.Command{
	Use:     "list",
	Short:   "Show the cover, thumbnail and gallery with image uids",
	Args:    cobra.NoArgs,
	Example: "  chauffeur media list\n  chauffeur media list --json",
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		m, err := getMedia(c)
		if err != nil {
			return err
		}
		return mediaResult("list", m)
	},
}

func singleImageCmd(kind string) *cobra.Command {
	return &cobra.Command{
		Use:     kind + " <image>",
		Short:   "Replace the " + kind + " image",
		Long:    "Upload one image as the " + kind + ", replacing the current one.\n\n" + mediaAuthNote,
		Args:    cobra.ExactArgs(1),
		Example: "  chauffeur media " + kind + " art/" + kind + ".png",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := deployClient(cmd)
			if err != nil {
				return err
			}
			fit, _ := cmd.Flags().GetBool("fit")
			m, err := addMediaFit(c, kind, args, -1, fit)
			if err != nil {
				return err
			}
			return mediaResult(kind, m)
		},
	}
}

var mediaAddCmd = &cobra.Command{
	Use:   "add <image>...",
	Short: "Add 1-10 gallery images",
	Long: `Add gallery images. Without --position they are appended; with it they are
inserted at that index (0 is first) and the rest shift down.

` + mediaAuthNote,
	Args:    cobra.RangeArgs(1, maxGalleryPerRequest),
	Example: "  chauffeur media add shot1.png shot2.png\n  chauffeur media add hero.png --position 0",
	RunE: func(cmd *cobra.Command, args []string) error {
		pos, _ := cmd.Flags().GetInt("position")
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		fit, _ := cmd.Flags().GetBool("fit")
		m, err := addMediaFit(c, "gallery", args, pos, fit)
		if err != nil {
			return err
		}
		return mediaResult("add", m)
	},
}

var mediaDeleteCmd = &cobra.Command{
	Use:   "delete <image-uid|cover|thumbnail>",
	Short: "Delete a gallery image, or clear the cover or thumbnail",
	Long: `Delete one gallery image by uid (see chauffeur media list), or clear the cover
or thumbnail. A public listing keeps its cover and thumbnail: replace them
instead.

` + mediaAuthNote,
	Args:    cobra.ExactArgs(1),
	Example: "  chauffeur media delete 5f1c2d3e-0000-4000-8000-000000000000\n  chauffeur media delete thumbnail",
	RunE: func(cmd *cobra.Command, args []string) error {
		target := strings.ToLower(strings.TrimSpace(args[0]))
		if target != "cover" && target != "thumbnail" && !validUID(target) {
			return usageErrorf("give a gallery image uid, cover or thumbnail")
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := c.Delete("/tool/media/" + url.PathEscape(target))
		if err != nil {
			return err
		}
		return mediaResult("delete", parseMedia(resp.Data))
	},
}

var mediaMoveCmd = &cobra.Command{
	Use:     "move <image-uid> --to N",
	Short:   "Move one gallery image to a new position",
	Long:    "Move one gallery image to index N (0 is first); the others keep their order.\n\n" + mediaAuthNote,
	Args:    cobra.ExactArgs(1),
	Example: "  chauffeur media move 5f1c2d3e-0000-4000-8000-000000000000 --to 0",
	RunE: func(cmd *cobra.Command, args []string) error {
		to, _ := cmd.Flags().GetInt("to")
		uid := strings.ToLower(strings.TrimSpace(args[0]))
		if !validUID(uid) {
			return usageErrorf("give a gallery image uid (see chauffeur media list)")
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		m, err := getMedia(c)
		if err != nil {
			return err
		}
		order, err := reorderMove(m.uids(), uid, to)
		if err != nil {
			return err
		}
		resp, err := c.PutJSON("/tool/media/order", map[string]any{"order": order})
		if err != nil {
			return err
		}
		return mediaResult("move", parseMedia(resp.Data))
	},
}

var mediaOrderCmd = &cobra.Command{
	Use:     "order <image-uid>...",
	Short:   "Set the full gallery order",
	Long:    "Set the gallery order. List every gallery image uid exactly once.\n\n" + mediaAuthNote,
	Args:    cobra.MinimumNArgs(1),
	Example: "  chauffeur media order uid-3 uid-1 uid-2",
	RunE: func(cmd *cobra.Command, args []string) error {
		order := make([]string, len(args))
		for i, a := range args {
			order[i] = strings.ToLower(strings.TrimSpace(a))
			if !validUID(order[i]) {
				return usageErrorf("%s is not an image uid", a)
			}
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		m, err := getMedia(c)
		if err != nil {
			return err
		}
		if err := validateOrder(order, m.uids()); err != nil {
			return err
		}
		resp, err := c.PutJSON("/tool/media/order", map[string]any{"order": order})
		if err != nil {
			return err
		}
		return mediaResult("order", parseMedia(resp.Data))
	},
}

func init() {
	mediaAddCmd.Flags().Int("position", -1, fmt.Sprintf("Insert at this gallery index (0-%d); default appends", maxGalleryImages-1))
	mediaMoveCmd.Flags().Int("to", -1, "New gallery index (0 is first)")
	_ = mediaMoveCmd.MarkFlagRequired("to")
	coverCmd, thumbnailCmd := singleImageCmd("cover"), singleImageCmd("thumbnail")
	for _, c := range []*cobra.Command{coverCmd, thumbnailCmd, mediaAddCmd} {
		c.Flags().Bool("fit", false, fitFlagHelp)
	}
	mediaCmd.AddCommand(mediaListCmd, coverCmd, thumbnailCmd, mediaAddCmd, mediaDeleteCmd, mediaMoveCmd, mediaOrderCmd)
}
