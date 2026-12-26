package main

import (
	"archive/zip"
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

// These match games_upload's Breakpad MODULE line: a known os, a short arch, a
// hex debug id, and a module name.
var (
	symbolDebugIDRe = regexp.MustCompile(`^[A-F0-9]{8,64}$`)
	symbolArchRe    = regexp.MustCompile(`^[a-z0-9_]{1,16}$`)
	symbolOSes      = map[string]bool{"windows": true, "linux": true, "mac": true, "ios": true, "android": true}
)

// symbolUpload is a prepared symbols payload: one .sym or one .zip of .sym files.
type symbolUpload struct {
	Path    string
	Count   int
	Size    int64
	cleanup func()
}

// prepareSymbols turns .sym files or debug files into a single file ready for
// /tool/upload/symbols, checked against the service limits.
func prepareSymbols(path string) (*symbolUpload, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, usageErrorf("cannot read %s: %v", path, err)
	}
	if st.IsDir() {
		return prepareSymbolDir(path, path)
	}
	debug, err := debugFilesIn(path)
	if err != nil {
		return nil, usageErrorf("cannot use %s: %v", path, err)
	}
	if len(debug) > 0 {
		return convertAndZip(path, nil, debug, true)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".sym":
		if st.Size() > maxSymbolFileBytes {
			return nil, usageErrorf("%s is %s; a symbol file can be at most 512 MB", path, sizeText(st.Size()))
		}
		if err := checkSymHeader(path); err != nil {
			return nil, err
		}
		return &symbolUpload{Path: path, Count: 1, Size: st.Size(), cleanup: func() {}}, nil
	case ".zip":
		dir, err := extractDebugZip(path)
		if err != nil {
			return nil, err
		}
		if dir != "" {
			defer os.RemoveAll(dir)
			return prepareSymbolDir(dir, path)
		}
		n, err := checkSymbolZip(path, st.Size())
		if err != nil {
			return nil, err
		}
		return &symbolUpload{Path: path, Count: n, Size: st.Size(), cleanup: func() {}}, nil
	}
	return nil, usageErrorf("%s has no symbols; give %s", path, debugFormatsText)
}

// prepareSymbolDir collects everything in dir. from is the path to name to the
// developer.
func prepareSymbolDir(dir, from string) (*symbolUpload, error) {
	syms, debug, err := findSymbolFiles(dir)
	if err != nil {
		return nil, usageErrorf("cannot scan %s: %v", from, err)
	}
	n := len(syms) + len(debug)
	if n == 0 {
		return nil, usageErrorf("%s has no .sym files and no files with debug information", from)
	}
	if n > maxSymbolsPerUpload {
		return nil, usageErrorf("%s has %d symbol and debug files; upload at most %d at a time", from, n, maxSymbolsPerUpload)
	}
	if len(debug) == 0 {
		return zipSymbolFiles(from, syms)
	}
	return convertAndZip(from, syms, debug, n == 1)
}

func convertAndZip(from string, syms []string, debug []debugFile, strict bool) (*symbolUpload, error) {
	converted, cleanup, err := convertDebugFiles(debug, strict)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	files, err := dropDoubles(syms, converted)
	if err != nil {
		return nil, err
	}
	return zipSymbolFiles(from, files)
}

// symHeaderLine is the "MODULE <os> <arch> <id> <name>" line. Length is its size
// in the file. The name is the rest of the line and may contain spaces.
type symHeaderLine struct {
	OS, Arch, DebugID, Module string
	Length                    int
}

func readSymHeader(path string) (symHeaderLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return symHeaderLine{}, usageErrorf("cannot open %s: %v", path, err)
	}
	defer f.Close()
	line, _ := bufio.NewReader(io.LimitReader(f, 4096)).ReadString('\n')
	parts := strings.SplitN(strings.TrimSpace(line), " ", 5)
	if len(parts) != 5 || parts[0] != "MODULE" || strings.TrimSpace(parts[4]) == "" {
		return symHeaderLine{}, usageErrorf("%s is not a Breakpad symbol file (the first line must be MODULE <os> <arch> <id> <name>)", path)
	}
	return symHeaderLine{OS: parts[1], Arch: parts[2], DebugID: parts[3], Module: strings.TrimSpace(parts[4]), Length: len(line)}, nil
}

// symbolModuleName reports whether s can be the module name of a symbol file.
// An exported game carries its title, so spaces, brackets, quotes and letters
// of any language are normal. games_service and games_upload have the same rule.
func symbolModuleName(s string) bool {
	if s == "" || s == "." || len(s) > 255 || !utf8.ValidString(s) || strings.TrimSpace(s) != s || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			return false
		}
	}
	return true
}

// checkSymHeader applies the rules of the upload service.
func checkSymHeader(path string) error {
	h, err := readSymHeader(path)
	if err != nil {
		return err
	}
	if !symbolOSes[strings.ToLower(h.OS)] {
		return usageErrorf("%s has unsupported symbol os %q", path, h.OS)
	}
	if !symbolArchRe.MatchString(strings.ToLower(h.Arch)) {
		return usageErrorf("%s has an invalid symbol arch", path)
	}
	if !symbolDebugIDRe.MatchString(strings.ToUpper(h.DebugID)) {
		return usageErrorf("%s has an invalid debug id", path)
	}
	if !symbolModuleName(h.Module) {
		return usageErrorf("%s has an invalid module name", path)
	}
	return nil
}

func checkSymbolZip(path string, size int64) (int, error) {
	if size > maxSymbolUploadBytes {
		return 0, usageErrorf("%s is %s; a symbols upload can be at most 1 GB", path, sizeText(size))
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return 0, usageErrorf("%s is not a readable zip: %v", path, err)
	}
	defer zr.Close()
	var count int
	var total uint64
	for _, e := range zr.File {
		if e.FileInfo().IsDir() || !strings.EqualFold(filepath.Ext(e.Name), ".sym") {
			continue
		}
		count++
		total += e.UncompressedSize64
		switch {
		case count > maxSymbolsPerUpload:
			return 0, usageErrorf("%s has more than %d .sym files; split it", path, maxSymbolsPerUpload)
		case e.UncompressedSize64 > maxSymbolFileBytes:
			return 0, usageErrorf("%s in %s is larger than 512 MB", e.Name, path)
		case total > maxSymbolZipBytes:
			return 0, usageErrorf("the .sym files in %s add up to more than 2 GB", path)
		}
	}
	if count == 0 {
		return 0, usageErrorf("%s has no .sym files", path)
	}
	return count, nil
}

// zipSymbolFiles checks .sym files and packs them. from names their origin.
func zipSymbolFiles(from string, files []string) (*symbolUpload, error) {
	var total int64
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil {
			return nil, usageErrorf("cannot read %s: %v", p, err)
		}
		if st.Size() > maxSymbolFileBytes {
			return nil, usageErrorf("a symbol file of %s is %s; it can be at most 512 MB", from, sizeText(st.Size()))
		}
		if err := checkSymHeader(p); err != nil {
			return nil, err
		}
		total += st.Size()
	}
	if total > maxSymbolZipBytes {
		return nil, usageErrorf("the .sym files of %s add up to %s; the limit is 2 GB", from, sizeText(total))
	}
	tmp, err := os.CreateTemp("", "chauffeur-symbols-*.zip")
	if err != nil {
		return nil, err
	}
	tmp.Close()
	cleanup := func() { os.Remove(tmp.Name()) }
	if err := CreateZip(tmp.Name(), files); err != nil {
		cleanup()
		return nil, usageErrorf("cannot zip the symbols of %s: %v", from, err)
	}
	st, err := os.Stat(tmp.Name())
	if err != nil {
		cleanup()
		return nil, err
	}
	if st.Size() > maxSymbolUploadBytes {
		cleanup()
		return nil, usageErrorf("the zipped symbols are %s; a symbols upload can be at most 1 GB", sizeText(st.Size()))
	}
	return &symbolUpload{Path: tmp.Name(), Count: len(files), Size: st.Size(), cleanup: cleanup}, nil
}

// uploadSymbols sends Breakpad symbols for buildID and returns the service data.
func uploadSymbols(c *Client, buildID, path string) (map[string]any, error) {
	if !validUID(strings.ToLower(strings.TrimSpace(buildID))) {
		return nil, usageErrorf("--build-id must be a build uid (printed by chauffeur build)")
	}
	up, err := prepareSymbols(path)
	if err != nil {
		return nil, err
	}
	defer up.cleanup()
	return sendSymbols(c, buildID, up)
}

// sendSymbols uploads what prepareSymbols made ready.
func sendSymbols(c *Client, buildID string, up *symbolUpload) (map[string]any, error) {
	buildID = strings.ToLower(strings.TrimSpace(buildID))
	sum, err := CalculateSHA256(up.Path)
	if err != nil {
		return nil, err
	}
	logf("Uploading %d symbol file(s) (%s) for build %s...\n", up.Count, sizeText(up.Size), buildID)
	name := filepath.Base(up.Path)
	if strings.EqualFold(filepath.Ext(up.Path), ".zip") {
		name = "symbols.zip"
	}
	return withRetry("symbols upload", func() (map[string]any, error) {
		resp, _, err := c.PostMultipart(c.filesURL("/tool/upload/symbols"),
			[]formField{{"build_id", buildID}, {"checksum", sum}},
			[]formFile{{Field: "file", Path: up.Path, Name: name, Length: -1}},
			map[string]string{"Idempotency-Key": idempotencyKey(sum, buildID)})
		if err != nil {
			return nil, err
		}
		return resp.Data, nil
	})
}

var symbolsCmd = &cobra.Command{
	Use:   "symbols --build-id <build-id> <file|directory>",
	Short: "Upload debug symbols for a build",
	Long: `Upload debug symbols, so crash reports of a build show function names and lines.

The path can be:
  - a Breakpad .sym file
  - a Windows .pdb, a macOS or iOS .dSYM, or an unstripped Linux or Android
    binary (also the separate debug file of one)
  - a .zip of these, such as Android's native-debug-symbols.zip
  - a directory, which is searched for all of them

Everything except .sym is converted on this computer with Mozilla's dump_syms;
only the finished .sym files are uploaded. Install it once with
"cargo install dump_syms", or from https://github.com/mozilla/dump_syms/releases.

Limits: 512 MB per .sym file, 200 files and 2 GB uncompressed per upload, 1 GB
upload size.

Symbols are private: only the game's developers can list or delete them, on
the web or through MCP. Uploading is only possible here, with the game's
deploy key (BLAZIUM_ACCESS_TOKEN and BLAZIUM_SECRET_KEY).`,
	Example: `  chauffeur symbols --build-id 5f1c2d3e-0000-4000-8000-000000000000 build/game.sym
  chauffeur symbols --build-id "$BLAZIUM_GAMES_BUILD_ID" build/symbols/
  chauffeur symbols --build-id "$BLAZIUM_GAMES_BUILD_ID" "build/My Game.pdb"`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		buildID, _ := cmd.Flags().GetString("build-id")
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		data, err := uploadSymbols(c, buildID, args[0])
		if err != nil {
			return err
		}
		n := int64Of(data["count"])
		logf("Uploaded %d symbol file(s).\n", n)
		if jsonOutput {
			return emit(map[string]any{"ok": true, "build_id": data["build_id"], "count": n, "symbols": data["symbols"]})
		}
		return nil
	},
}

func init() {
	symbolsCmd.Flags().String("build-id", "", "Build uid the symbols belong to (required)")
	_ = symbolsCmd.MarkFlagRequired("build-id")
	symbolsCmd.Flags().StringVar(&dumpSymsPath, "dump-syms", "", "Path of dump_syms, when it is not on PATH")
}
