package main

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Page packs (web and phaser) may only name Blazium hosts, and the play
// session stays in the HttpOnly cookie. This rule is copied in games_upload.
// There is no shared module between the two repositories.

const webTextFileLimit = 256 << 10

var (
	schemeURL     = regexp.MustCompile(`(?i)(?:https?|wss?)://[^\s"'<>)]+`)
	protoRelURL   = regexp.MustCompile(`(?:^|[^A-Za-z0-9:/])(//[A-Za-z0-9][^\s"'<>)]*)`)
	postMessageTo = regexp.MustCompile(`(?i)postMessage\s*\([^)]*['"]\*['"]`)
)

func pageEngine(engine string) bool {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "web", "phaser":
		return true
	default:
		return false
	}
}

func scannedPageExt(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".html", ".js", ".css", ".json", ".svg":
		return true
	default:
		return false
	}
}

func reservedPageName(name string) bool {
	switch strings.ToLower(path.Base(name)) {
	case "play.js", "bug.js", "blazium-sdk.js":
		return true
	default:
		return false
	}
}

func blaziumHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "blazium.games" || host == "blazium.online" {
		return true
	}
	return strings.HasSuffix(host, ".blazium.games") || strings.HasSuffix(host, ".blazium.online")
}

func pageHostOK(host string, allow func(string) bool) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if blaziumHost(host) {
		return true
	}
	return allow != nil && allow(host)
}

func outsideURL(raw string, protocolRelative bool, allow func(string) bool) string {
	raw = strings.TrimRight(raw, ".,;")
	if protocolRelative {
		u, err := url.Parse("https:" + raw)
		if err != nil || u.User != nil || u.Hostname() == "" || !pageHostOK(u.Hostname(), allow) {
			return raw
		}
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" {
		return raw
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		if pageHostOK(u.Hostname(), allow) {
			return ""
		}
	}
	return raw
}

func outsideHost(body []byte, allow func(string) bool) string {
	text := string(body)
	for _, raw := range schemeURL.FindAllString(text, -1) {
		if bad := outsideURL(raw, false, allow); bad != "" {
			return bad
		}
	}
	for _, m := range protoRelURL.FindAllStringSubmatch(text, -1) {
		if len(m) < 2 {
			continue
		}
		if bad := outsideURL(m[1], true, allow); bad != "" {
			return bad
		}
	}
	return ""
}

func sessionRefusal(body []byte) string {
	lower := strings.ToLower(string(body))
	for _, needle := range []string{
		"__host-play", "play-token", "playtoken", "document.cookie",
		"<base", "serviceworker", "<iframe", "<frame", "<object", "<embed",
	} {
		if strings.Contains(lower, needle) {
			return "reads the play session"
		}
	}
	if postMessageTo.Match(body) {
		return "reads the play session"
	}
	return ""
}

func rejectPageText(name string, body []byte, allow func(string) bool) error {
	if bad := outsideHost(body, allow); bad != "" {
		return fmt.Errorf("%s contains %s", name, bad)
	}
	if why := sessionRefusal(body); why != "" {
		return fmt.Errorf("%s %s", name, why)
	}
	return nil
}

// scanWebPack checks the bytes that would be zipped. It does not create a zip
// or call the upload service.
func scanWebPack(engine string, filePaths []string, follow bool, allow func(string) bool) error {
	if !pageEngine(engine) {
		return nil
	}
	names, err := zipEntryNames(filePaths)
	if err != nil {
		return usageErrorf("%v", err)
	}
	for i, filePath := range filePaths {
		if err := scanWebFile(names[i], filePath, follow, allow); err != nil {
			return err
		}
	}
	return nil
}

func scanWebFile(name, filePath string, follow bool, allow func(string) bool) error {
	info, err := os.Lstat(filePath)
	if err != nil {
		return usageErrorf("failed to open file %s: %v", filePath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if !follow {
			return usageErrorf("refusing symlink %s", filePath)
		}
		info, err = os.Stat(filePath)
		if err != nil {
			return usageErrorf("failed to open file %s: %v", filePath, err)
		}
	}
	if !info.Mode().IsRegular() {
		return usageErrorf("%s is not a regular file", filePath)
	}
	if reservedPageName(name) || reservedPageName(filepath.Base(filePath)) {
		return usageErrorf("%s is reserved by the web player", name)
	}
	if !scannedPageExt(name) {
		return nil
	}
	if info.Size() > webTextFileLimit {
		return usageErrorf("%s is too large to check", name)
	}
	body, err := os.ReadFile(filePath)
	if err != nil {
		return usageErrorf("failed to open file %s: %v", filePath, err)
	}
	if err := rejectPageText(name, body, allow); err != nil {
		return usageErrorf("%v", err)
	}
	return nil
}
