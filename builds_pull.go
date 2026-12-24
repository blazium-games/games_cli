package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

var buildIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func canonicalBuildID(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !buildIDRe.MatchString(s) {
		return "", usageErrorf("build id must be 1-64 letters, digits, - or _ (see chauffeur builds list)")
	}
	return s, nil
}

var windowsReserved = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true}

// safeFileName reports whether a name from the service is one plain file name
// that is safe to create on Linux, macOS and Windows.
func safeFileName(name string) bool {
	if name == "" || len(name) > 255 || name == "." || name == ".." || name != filepath.Base(name) {
		return false
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	stem := strings.ToLower(name)
	if i := strings.Index(stem, "."); i >= 0 {
		stem = stem[:i]
	}
	if windowsReserved[stem] {
		return false
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "com") || strings.HasPrefix(stem, "lpt")) && stem[3] >= '1' && stem[3] <= '9' {
		return false
	}
	return true
}

// buildPullFlags are the flags the symbols and files pull commands share.
func buildPullFlags(cmd *cobra.Command) {
	cmd.Flags().String("dir", ".", "Directory to save into")
	cmd.Flags().Bool("force", false, "Fetch files again even when they are already in --dir")
	addDownloadFlags(cmd)
}

// ---- symbols ----

type symbolRow struct {
	UID, Module, DebugID, OS, Arch, Checksum string
	Size                                     int64
}

func parseSymbolRows(data map[string]any) []symbolRow {
	items, _ := data["symbols"].([]any)
	var rows []symbolRow
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		rows = append(rows, symbolRow{UID: str(m["uid"]), Module: str(m["module_name"]), DebugID: str(m["debug_id"]),
			OS: str(m["os"]), Arch: str(m["arch"]), Checksum: str(m["checksum"]), Size: int64Of(m["size"])})
	}
	return rows
}

func listBuildSymbols(c *Client, buildID string) (map[string]any, error) {
	resp, err := c.GetJSON("/tool/builds/" + url.PathEscape(buildID) + "/symbols")
	if err != nil {
		return nil, friendlySymbolError(err)
	}
	return resp.Data, nil
}

func friendlySymbolError(err error) error {
	ae, ok := err.(*apiError)
	if !ok {
		return err
	}
	out := *ae
	if ae.Status == http.StatusNotFound && ae.Code == 0 {
		out.Message = "this Blazium service does not have the symbol routes yet; try again after the next deploy"
	}
	return &out
}

// symbolDest is <dir>/<module>/<DEBUGID>/<module>.sym, the layout Breakpad's
// stackwalker reads. Module and debug id are checked first, so a hostile
// listing cannot name a path outside dir.
func symbolDest(dir string, s symbolRow) (string, error) {
	debug := strings.ToUpper(s.DebugID)
	if !symbolModuleRe.MatchString(s.Module) || !safeFileName(s.Module) || !symbolDebugIDRe.MatchString(debug) {
		return "", fmt.Errorf("symbol %s has a module or debug id the CLI will not write to disk", s.UID)
	}
	name := strings.TrimSuffix(s.Module, ".pdb") + ".sym"
	if !safeFileName(name) {
		return "", fmt.Errorf("symbol %s has a module name the CLI will not write to disk", s.UID)
	}
	return filepath.Join(dir, s.Module, debug, name), nil
}

type pullItem struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // saved, kept, failed
	Bytes  int64  `json:"bytes,omitempty"`
	Error  string `json:"error,omitempty"`
}

var buildSymbolsCmd = &cobra.Command{
	Use:   "symbols <build-id>",
	Short: "List the symbol files uploaded for a build",
	Long: `List the Breakpad symbol files uploaded for a build: module, debug id, size and
checksum. Save them with chauffeur builds symbols pull.

` + mediaAuthNote,
	Example: "  chauffeur builds symbols 8d1f2c3e-0000-4000-8000-000000000000\n  chauffeur builds symbols 8d1f2c3e-0000-4000-8000-000000000000 --json",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := canonicalBuildID(args[0])
		if err != nil {
			return err
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		data, err := listBuildSymbols(c, id)
		if err != nil {
			return err
		}
		if jsonOutput {
			return emit(map[string]any{"ok": true, "build_id": id, "symbols": data["symbols"], "count": data["count"], "total_bytes": data["total_bytes"], "truncated": data["truncated"]})
		}
		rows := parseSymbolRows(data)
		if len(rows) == 0 {
			logln("No symbol files for this build.")
			return nil
		}
		for _, s := range rows {
			logf("%s  %s  %s  %s/%s  %s\n", s.UID, s.Module, s.DebugID, s.OS, s.Arch, sizeText(s.Size))
		}
		if t, _ := data["truncated"].(bool); t {
			logln("The list is cut off at the service's page limit.")
		}
		return nil
	},
}

var buildSymbolsPullCmd = &cobra.Command{
	Use:   "pull <build-id>",
	Short: "Save a build's symbol files in the layout minidump_stackwalk reads",
	Long: `Save a build's Breakpad symbol files into --dir as <module>/<DEBUG_ID>/<module>.sym,
the layout minidump_stackwalk and other Breakpad tools expect. Each file is
checked against its sha256 before it replaces anything. A file already there
with the right size is kept (--force fetches it again). One failed file does
not stop the others; the command exits 2 when any failed.

` + mediaAuthNote,
	Example: "  chauffeur builds symbols pull 8d1f2c3e-0000-4000-8000-000000000000 --dir ./symbols",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := canonicalBuildID(args[0])
		if err != nil {
			return err
		}
		dir, _ := cmd.Flags().GetString("dir")
		force, _ := cmd.Flags().GetBool("force")
		quiet, _ := cmd.Flags().GetBool("quiet")
		maxSize, err := maxSizeFlag(cmd)
		if err != nil {
			return err
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		data, err := listBuildSymbols(c, id)
		if err != nil {
			return err
		}
		rows := parseSymbolRows(data)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		var items []pullItem
		failed := 0
		for _, s := range rows {
			it := pullItem{ID: s.UID, Name: s.Module}
			if err := pullSymbol(c, id, dir, s, force, quiet, maxSize, &it); err != nil {
				it.Status, it.Error = "failed", err.Error()
				failed++
			}
			items = append(items, it)
			if !jsonOutput {
				logf("%s  %s  %s\n", s.Module, it.Status, it.Error)
			}
		}
		truncated, _ := data["truncated"].(bool)
		return pullResult("symbols", dir, items, failed, truncated)
	},
}

func pullSymbol(c *Client, buildID, dir string, s symbolRow, force, quiet bool, maxSize int64, it *pullItem) error {
	dest, err := symbolDest(dir, s)
	if err != nil {
		return err
	}
	if st, err := os.Lstat(dest); err == nil && !force && st.Mode().IsRegular() && s.Size > 0 && st.Size() == s.Size {
		it.Status, it.Bytes = "kept", st.Size()
		return nil
	}
	if !validUID(s.UID) && !buildIDRe.MatchString(s.UID) {
		return fmt.Errorf("symbol has an invalid id")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	link := func() (map[string]any, error) {
		resp, err := c.GetJSON("/tool/builds/" + url.PathEscape(buildID) + "/symbols/" + url.PathEscape(s.UID) + "/download")
		if err != nil {
			return nil, friendlySymbolError(err)
		}
		if str(resp.Data["url"]) == "" {
			return nil, fmt.Errorf("the service sent no download link")
		}
		return resp.Data, nil
	}
	first, err := link()
	if err != nil {
		return err
	}
	sum := s.Checksum
	if sum == "" {
		sum = str(first["checksum"])
	}
	res, err := c.DownloadLarge(str(first["url"]), dest, largeOpts{MaxBytes: maxSize, Size: s.Size, Checksum: sum, Quiet: quiet, Label: s.Module,
		Refetch: func() (string, error) {
			d, err := link()
			if err != nil {
				return "", err
			}
			return str(d["url"]), nil
		}})
	if err != nil {
		return err
	}
	it.Status, it.Bytes = "saved", res.Bytes
	return nil
}

// pullResult prints the outcome of a symbols, files or media pull and returns
// a partialError when something failed.
func pullResult(kind, dir string, items []pullItem, failed int, truncated bool) error {
	if jsonOutput {
		if err := emit(map[string]any{"ok": failed == 0, "dir": dir, kind: items, "count": len(items), "failed": failed, "truncated": truncated}); err != nil {
			return err
		}
	} else {
		logf("%d %s, %d failed. Saved in %s\n", len(items), kind, failed, dir)
		if truncated {
			logln("The list was cut off at the service's page limit; some files were not listed.")
		}
	}
	if failed > 0 {
		return &partialError{msg: fmt.Sprintf("%d of %d %s could not be pulled", failed, len(items), kind)}
	}
	return nil
}

// ---- build files ----

type buildFileRow struct {
	UID, Filename, OS, Arch, Channel, Checksum string
	Downloadable                               bool
}

// findBuildByID pages /tool/builds for one build id. The service has no route for a single build.
func findBuildByID(c *Client, buildID string) (map[string]any, error) {
	for page := 1; page <= 1000; page++ {
		q := url.Values{}
		q.Set("page", strconv.Itoa(page))
		q.Set("page_size", "100")
		resp, err := c.GetJSON("/tool/builds?" + q.Encode())
		if err != nil {
			return nil, err
		}
		builds, _ := resp.Data["builds"].([]any)
		for _, b := range builds {
			if m, ok := b.(map[string]any); ok && str(m["build_id"]) == buildID {
				return m, nil
			}
		}
		total := int(int64Of(resp.Data["total"]))
		if len(builds) == 0 || page*100 >= total {
			break
		}
	}
	return nil, &apiError{Status: http.StatusNotFound, Code: 4039, Message: "build not found for this deploy key's game"}
}

func parseBuildFiles(b map[string]any) []buildFileRow {
	items, _ := b["files"].([]any)
	var rows []buildFileRow
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		dl, _ := m["downloadable"].(bool)
		rows = append(rows, buildFileRow{UID: str(m["uid"]), Filename: str(m["filename"]), OS: str(m["os"]), Arch: str(m["arch"]),
			Channel: str(m["channel"]), Checksum: str(m["checksum"]), Downloadable: dl})
	}
	return rows
}

var buildFilesCmd = &cobra.Command{
	Use:   "files <build-id>",
	Short: "List a build's files with their checksums",
	Long: `List the files of a build: uid, name, platform, sha256 checksum, and whether
the service can serve it. Web builds are hosted by Blazium and cannot be
downloaded. Save files with chauffeur builds files pull.

` + mediaAuthNote,
	Example: "  chauffeur builds files 8d1f2c3e-0000-4000-8000-000000000000\n  chauffeur builds files 8d1f2c3e-0000-4000-8000-000000000000 --json",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := canonicalBuildID(args[0])
		if err != nil {
			return err
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		b, err := findBuildByID(c, id)
		if err != nil {
			return err
		}
		if jsonOutput {
			return emit(map[string]any{"ok": true, "build_id": id, "files": b["files"]})
		}
		rows := parseBuildFiles(b)
		if len(rows) == 0 {
			logln("No files for this build.")
			return nil
		}
		for _, f := range rows {
			logf("%s  %s  %s/%s  downloadable=%v  %s\n", f.UID, f.Filename, f.OS, f.Arch, f.Downloadable, f.Checksum)
		}
		return nil
	},
}

var buildFilesPullCmd = &cobra.Command{
	Use:   "pull <build-id>",
	Short: "Save a build's files, checked against their sha256",
	Long: `Save the files of a build into --dir under their own names. Each file is
streamed to disk, resumed after a dropped connection, and checked against its
sha256 before it replaces anything. A file already there with the right
checksum is kept. --file picks one file by uid.

The service refuses files that are still being virus scanned or failed the
scan, and web builds, which Blazium hosts. One failed file does not stop the
others; the command exits 2 when any failed. Files can be several gigabytes:
--max-size sets the largest one it will write.

` + mediaAuthNote,
	Example: "  chauffeur builds files pull 8d1f2c3e-0000-4000-8000-000000000000 --dir ./builds\n  chauffeur builds files pull 8d1f2c3e-0000-4000-8000-000000000000 --file 5f1c2d3e-0000-4000-8000-000000000000 --dir ./builds --max-size 4GiB",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, err := canonicalBuildID(args[0])
		if err != nil {
			return err
		}
		dir, _ := cmd.Flags().GetString("dir")
		force, _ := cmd.Flags().GetBool("force")
		quiet, _ := cmd.Flags().GetBool("quiet")
		only, _ := cmd.Flags().GetString("file")
		maxSize, err := maxSizeFlag(cmd)
		if err != nil {
			return err
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		b, err := findBuildByID(c, id)
		if err != nil {
			return err
		}
		rows := parseBuildFiles(b)
		if only != "" {
			var pick []buildFileRow
			for _, f := range rows {
				if f.UID == strings.TrimSpace(only) {
					pick = append(pick, f)
				}
			}
			if len(pick) == 0 {
				return usageErrorf("this build has no file %s (see chauffeur builds files %s)", termSafe(only), id)
			}
			rows = pick
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		var items []pullItem
		failed := 0
		for _, f := range rows {
			it := pullItem{ID: f.UID, Name: f.Filename}
			if err := pullBuildFile(c, id, dir, f, force, quiet, maxSize, &it); err != nil {
				it.Status, it.Error = "failed", err.Error()
				failed++
			}
			items = append(items, it)
			if !jsonOutput {
				logf("%s  %s  %s\n", f.Filename, it.Status, it.Error)
			}
		}
		return pullResult("files", dir, items, failed, false)
	},
}

func pullBuildFile(c *Client, buildID, dir string, f buildFileRow, force, quiet bool, maxSize int64, it *pullItem) error {
	return saveBuildFile(c, dir, f, force, quiet, maxSize, it, func() (map[string]any, error) {
		resp, err := c.GetJSON("/tool/builds/" + url.PathEscape(buildID) + "/files/" + url.PathEscape(f.UID) + "/download")
		if err != nil {
			return nil, err
		}
		return resp.Data, nil
	})
}

// saveBuildFile writes one file below dir. ask returns a fresh download link.
func saveBuildFile(c *Client, dir string, f buildFileRow, force, quiet bool, maxSize int64, it *pullItem, ask func() (map[string]any, error)) error {
	if !safeFileName(f.Filename) {
		return fmt.Errorf("the listing names a file the CLI will not write to disk")
	}
	if !f.Downloadable {
		return fmt.Errorf("the service cannot serve this file (web builds are hosted by Blazium and cannot be downloaded)")
	}
	dest, err := fileInDir(dir, f.Filename)
	if err != nil {
		return err
	}
	if want := normalizeSum(f.Checksum); want != "" && !force {
		if st, err := os.Lstat(dest); err == nil && st.Mode().IsRegular() {
			if got, err := fileSHA256(dest); err == nil && got == want {
				it.Status, it.Bytes = "kept", st.Size()
				return nil
			}
		}
	}
	link := func() (map[string]any, error) {
		data, err := ask()
		if err == nil && str(data["url"]) == "" {
			err = fmt.Errorf("the service sent no download link")
		}
		return data, err
	}
	first, err := link()
	if err != nil {
		return err
	}
	sum := f.Checksum
	if sum == "" {
		sum = str(first["checksum"])
	}
	res, err := c.DownloadLarge(str(first["url"]), dest, largeOpts{MaxBytes: maxSize, Checksum: sum, Quiet: quiet, Label: f.Filename,
		Refetch: func() (string, error) {
			d, err := link()
			if err != nil {
				return "", err
			}
			return str(d["url"]), nil
		}})
	if err != nil {
		return err
	}
	it.Status, it.Bytes = "saved", res.Bytes
	return nil
}

func init() {
	buildPullFlags(buildSymbolsPullCmd)
	buildPullFlags(buildFilesPullCmd)
	buildFilesPullCmd.Flags().String("file", "", "Only this file uid (see chauffeur builds files)")
	buildSymbolsCmd.AddCommand(buildSymbolsPullCmd)
	buildFilesCmd.AddCommand(buildFilesPullCmd)
	buildsCmd.AddCommand(buildSymbolsCmd, buildFilesCmd)
}
