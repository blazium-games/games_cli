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

// Page packs (web and phaser) may only name Blazium hosts, verified and
// grandfathered connect hosts, and turned-on staff services. The play session
// stays in the HttpOnly cookie. This rule is copied in games_upload.
// There is no shared module between the two repositories.

const webTextFileLimit = 4 << 20

var (
	schemeURL     = regexp.MustCompile(`(?i)(?:https?|wss?)://[^\s"'<>)]+`)
	protoRelURL   = regexp.MustCompile(`(?:^|[^A-Za-z0-9:/])(//[A-Za-z0-9][^\s"'<>)]*)`)
	postMessageTo = regexp.MustCompile(`(?i)postMessage\s*\([^)]*['"]\*['"]`)
)

// pageAllow reports whether scheme://host[:port] is on the game's connect list.
// port is empty when the URL did not write one. scheme is https or wss.
type pageAllow func(scheme, host, port string) bool

// pageSlot is one origin the scanner may accept, in the shape connect-src uses.
type pageSlot struct {
	host     string
	port     string
	scheme   string
	wildcard bool
}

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

func foldDots(host string) string {
	return strings.NewReplacer("\u3002", ".", "\uff0e", ".").Replace(host)
}

func normHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(foldDots(host)), "."))
}

func blaziumHost(host string) bool {
	host = normHost(host)
	if host == "blazium.games" || host == "blazium.online" {
		return true
	}
	return strings.HasSuffix(host, ".blazium.games") || strings.HasSuffix(host, ".blazium.online")
}

// protocolHost is a protocol-relative token that names a host. A single label
// such as //optimized is a comment fragment, not a host. CSP still blocks it.
func protocolHost(host string) bool {
	host = normHost(host)
	if host == "localhost" || strings.HasSuffix(host, ".local") {
		return true
	}
	return strings.Contains(host, ".")
}

func w3Namespace(raw string) bool {
	const root = "http://www.w3.org"
	if len(raw) < len(root) || !strings.EqualFold(raw[:len(root)], root) {
		return false
	}
	path := raw[len(root):]
	for _, prefix := range []string{
		"/2000/svg",
		"/1999/xlink",
		"/1999/xhtml",
		"/XML/1998/namespace",
		"/TR/xhtml1/DTD/",
	} {
		if !strings.HasPrefix(path, prefix) {
			continue
		}
		if strings.HasSuffix(prefix, "/") {
			return true
		}
		tail := path[len(prefix):]
		return tail == "" || strings.HasPrefix(tail, "?") || strings.HasPrefix(tail, "#")
	}
	return false
}

func oneLabelUnder(host, apex string) bool {
	if !strings.HasSuffix(host, "."+apex) {
		return false
	}
	return strings.Count(host, ".") == strings.Count(apex, ".")+1
}

// slotAllows matches the origins connectSources keeps: one wildcard label,
// both https and wss when the row has no port, and one stored scheme when it does.
func slotAllows(scheme, host, port string, slots []pageSlot) bool {
	scheme = strings.ToLower(scheme)
	host = normHost(host)
	if (scheme == "https" || scheme == "wss") && port == "443" {
		port = ""
	}
	for _, slot := range slots {
		apex := normHost(slot.host)
		if slot.wildcard {
			if !oneLabelUnder(host, apex) {
				continue
			}
		} else if host != apex {
			continue
		}
		if slot.port == "" {
			if port == "" && (scheme == "https" || scheme == "wss") {
				return true
			}
			continue
		}
		slotScheme := slot.scheme
		if slotScheme != "https" && slotScheme != "wss" {
			slotScheme = "https"
		}
		if scheme == slotScheme && port == slot.port {
			return true
		}
	}
	return false
}

func pageHostOK(scheme, host, port string, allow pageAllow) bool {
	host = normHost(host)
	if blaziumHost(host) {
		return true
	}
	return allow != nil && allow(scheme, host, port)
}

func outsideURL(raw string, protocolRelative bool, allow pageAllow) string {
	raw = foldDots(strings.TrimRight(raw, ".,;"))
	if w3Namespace(raw) {
		return ""
	}
	if protocolRelative {
		u, err := url.Parse("https:" + raw)
		if err != nil || u.User != nil || u.Hostname() == "" {
			return raw
		}
		if !protocolHost(u.Hostname()) {
			return ""
		}
		if pageHostOK("https", u.Hostname(), u.Port(), allow) {
			return ""
		}
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" {
		return raw
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "wss":
		if pageHostOK(u.Scheme, u.Hostname(), u.Port(), allow) {
			return ""
		}
	}
	return raw
}

func outsideHost(text string, allow pageAllow) string {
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

func sessionRefusal(text string) string {
	lower := strings.ToLower(text)
	for _, needle := range []string{
		"__host-play", "play-token", "playtoken", "document.cookie",
		"<base", "serviceworker", "<iframe", "<frame", "<object", "<embed",
	} {
		if strings.Contains(lower, needle) {
			return "reads the play session"
		}
	}
	if postMessageTo.MatchString(text) {
		return "reads the play session"
	}
	return ""
}

func pageScanText(name string, body []byte) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".js":
		return stripJSComments(string(body))
	case ".css":
		return stripCSSComments(string(body))
	case ".html", ".svg":
		return stripMarkupComments(string(body))
	default:
		return string(body)
	}
}

func rejectPageText(name string, body []byte, allow pageAllow, hostsUnreadable bool) error {
	text := pageScanText(name, body)
	if bad := outsideHost(text, allow); bad != "" {
		if hostsUnreadable {
			return fmt.Errorf("%s contains %s; the host list could not be loaded", name, bad)
		}
		return fmt.Errorf("%s contains %s", name, bad)
	}
	if why := sessionRefusal(text); why != "" {
		return fmt.Errorf("%s %s", name, why)
	}
	return nil
}

// scanWebPack checks the bytes that would be zipped. It does not create a zip
// or call the upload service. hostsUnreadable is set when the connect-host
// list could not be loaded. A pack that only names Blazium hosts still passes.
func scanWebPack(engine string, filePaths []string, follow bool, allow pageAllow, hostsUnreadable bool) error {
	if !pageEngine(engine) {
		return nil
	}
	names, err := zipEntryNames(filePaths)
	if err != nil {
		return usageErrorf("%v", err)
	}
	for i, filePath := range filePaths {
		if err := scanWebFile(names[i], filePath, follow, allow, hostsUnreadable); err != nil {
			return err
		}
	}
	return nil
}

func scanWebFile(name, filePath string, follow bool, allow pageAllow, hostsUnreadable bool) error {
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
	if err := rejectPageText(name, body, allow, hostsUnreadable); err != nil {
		return usageErrorf("%v", err)
	}
	return nil
}

func stripJSComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	stripJSInto(&b, src, 0, len(src), false)
	return b.String()
}

func stripJSInto(b *strings.Builder, src string, i, end int, stopBrace bool) int {
	if end > len(src) {
		end = len(src)
	}
	depth := 0
	for i < end {
		c := src[i]
		if c == '"' || c == '\'' || c == '`' {
			i = writeJSString(b, src, i, end)
			continue
		}
		if c == '/' && i+1 < end {
			next := src[i+1]
			if next == '/' {
				i += 2
				for i < end && src[i] != '\n' {
					i++
				}
				continue
			}
			if next == '*' {
				i += 2
				for i+1 < end && !(src[i] == '*' && src[i+1] == '/') {
					i++
				}
				if i+1 < end {
					i += 2
				} else {
					i = end
				}
				continue
			}
			if jsRegexStart(src, i) {
				i = writeJSRegex(b, src, i, end)
				continue
			}
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			if stopBrace && depth == 0 {
				return i
			}
			if depth > 0 {
				depth--
			}
		}
		b.WriteByte(c)
		i++
	}
	return i
}

func writeJSString(b *strings.Builder, src string, i, end int) int {
	quote := src[i]
	b.WriteByte(quote)
	i++
	for i < end {
		if src[i] == '\\' && i+1 < end {
			b.WriteByte('\\')
			b.WriteByte(src[i+1])
			i += 2
			continue
		}
		if quote == '`' && src[i] == '$' && i+1 < end && src[i+1] == '{' {
			b.WriteByte('$')
			b.WriteByte('{')
			i += 2
			i = stripJSInto(b, src, i, end, true)
			if i < end && src[i] == '}' {
				b.WriteByte('}')
				i++
			}
			continue
		}
		b.WriteByte(src[i])
		if src[i] == quote {
			return i + 1
		}
		i++
	}
	return i
}

func writeJSRegex(b *strings.Builder, src string, i, end int) int {
	b.WriteByte('/')
	i++
	inClass := false
	for i < end {
		c := src[i]
		if c == '\\' && i+1 < end {
			b.WriteByte('\\')
			b.WriteByte(src[i+1])
			i += 2
			continue
		}
		if c == '\n' {
			return i
		}
		b.WriteByte(c)
		i++
		if c == '[' {
			inClass = true
		} else if c == ']' {
			inClass = false
		} else if c == '/' && !inClass {
			return i
		}
	}
	return i
}

func jsRegexStart(src string, i int) bool {
	j := i - 1
	for j >= 0 {
		c := src[j]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			j--
			continue
		}
		break
	}
	if j < 0 {
		return true
	}
	c := src[j]
	if strings.ContainsRune("([{:;,=!?&|~^*%<>+-}", rune(c)) {
		return true
	}
	if !isJSIdent(c) {
		return false
	}
	k := j
	for k >= 0 && isJSIdent(src[k]) {
		k--
	}
	switch src[k+1 : j+1] {
	case "return", "throw", "case", "else", "do", "typeof", "void", "delete", "in", "of", "instanceof", "yield", "await", "new":
		return true
	}
	return false
}

func isJSIdent(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func stripCSSComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	i := 0
	n := len(src)
	for i < n {
		if src[i] == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			continue
		}
		b.WriteByte(src[i])
		i++
	}
	return b.String()
}

func stripMarkupComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	lower := strings.ToLower(src)
	i := 0
	n := len(src)
	for i < n {
		if markupTag(lower, i, "script") {
			gt := strings.IndexByte(src[i:], '>')
			if gt < 0 {
				b.WriteString(src[i:])
				break
			}
			b.WriteString(src[i : i+gt+1])
			i += gt + 1
			end := markupClose(lower, i, "script")
			chunk := src[i:]
			if end >= 0 {
				chunk = src[i:end]
			}
			b.WriteString(stripJSComments(chunk))
			if end < 0 {
				break
			}
			i = end
			continue
		}
		if markupTag(lower, i, "style") {
			gt := strings.IndexByte(src[i:], '>')
			if gt < 0 {
				b.WriteString(src[i:])
				break
			}
			b.WriteString(src[i : i+gt+1])
			i += gt + 1
			end := markupClose(lower, i, "style")
			chunk := src[i:]
			if end >= 0 {
				chunk = src[i:end]
			}
			b.WriteString(stripCSSComments(chunk))
			if end < 0 {
				break
			}
			i = end
			continue
		}
		if strings.HasPrefix(src[i:], "<!--") {
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}
		b.WriteByte(src[i])
		i++
	}
	return b.String()
}

func markupTag(lower string, i int, tag string) bool {
	needle := "<" + tag
	if !strings.HasPrefix(lower[i:], needle) {
		return false
	}
	after := i + len(needle)
	if after >= len(lower) {
		return false
	}
	c := lower[after]
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '>' || c == '/'
}

func markupClose(lower string, i int, tag string) int {
	needle := "</" + tag
	for i < len(lower) {
		j := strings.Index(lower[i:], needle)
		if j < 0 {
			return -1
		}
		at := i + j
		after := at + len(needle)
		if after < len(lower) {
			c := lower[after]
			if c == '>' || c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				return at
			}
		}
		i = at + len(needle)
	}
	return -1
}
