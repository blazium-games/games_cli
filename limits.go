package main

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// These mirror the Blazium Games services so bad input fails before any
// network call. They are copied, not imported (see deps_test.go).
// Upload sizing; variables so tests can shrink them.
var (
	singleShotMaxBytes int64 = 64 << 20
	chunkBytes         int64 = 16 << 20
	// maxDownloadBytes caps bug screenshots. Tests shrink it. One extra byte
	// is read so a file at the cap succeeds and a larger one is an error.
	maxDownloadBytes int64 = 40 << 20
)

const (
	maxBuildFileBytes = 5 << 30
	maxChunkTries     = 5
	maxSessionReopens = 3

	maxVersionLen     = 32
	maxTitleLen       = 255
	maxDescriptionLen = 10000
	maxChangelogItems = 100
	maxDemoURLLen     = 255

	maxGalleryImages     = 20
	maxGalleryPerRequest = 10

	wideRatioMin = 1.70
	wideRatioMax = 1.85

	maxSymbolFileBytes   = 512 << 20
	maxSymbolUploadBytes = 1 << 30
	maxSymbolZipBytes    = 2 << 30
	maxSymbolsPerUpload  = 200
	maxDebugZipBytes     = 16 << 30 // unpacked debug files, which stay on this computer
)

// imageSlot mirrors one games_service upload slot. Wide slots are 16:9
// (ratio 1.70-1.85). The avatar is square (0.95-1.05).
type imageSlot struct {
	name                   string
	minW, minH, maxW, maxH int
	ratioMin, ratioMax     float64
	maxBytes               int64
}

var (
	slotThumbnail  = imageSlot{"thumbnail", 960, 540, 1920, 1080, wideRatioMin, wideRatioMax, 5 << 20}
	slotCover      = imageSlot{"cover", 1024, 576, 2048, 1152, wideRatioMin, wideRatioMax, 8 << 20}
	slotScreenshot = imageSlot{"screenshot", 1280, 720, 2048, 1152, wideRatioMin, wideRatioMax, 10 << 20}
	slotAvatar     = imageSlot{"avatar", 256, 256, 512, 512, 0.95, 1.05, 2 << 20}
)

func (s imageSlot) article() string {
	if s.name == "avatar" {
		return "an avatar"
	}
	return "a " + s.name
}

func (s imageSlot) shape() string {
	if s.name == "avatar" {
		return "square"
	}
	return "16:9"
}

func imageByteText(n int64) string {
	if n > 0 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return sizeText(n)
}

func slotForKind(kind string) imageSlot {
	switch kind {
	case "cover":
		return slotCover
	case "thumbnail":
		return slotThumbnail
	case "avatar":
		return slotAvatar
	default:
		return slotScreenshot
	}
}

var (
	allowedOS       = []string{"windows", "macos", "linux", "android", "ios", "web", "any"}
	allowedArch     = []string{"x86_64", "x86", "arm64", "arm32", "arm", "universal", "wasm32", "wasm"}
	channelRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	engineVersionRe = regexp.MustCompile(`^\d+(\.\d+){0,3}(-[a-z0-9.]+)?$`)
	uidRe           = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// externalIDRe is the opaque commit or release version an app reports in
	// telemetry. ASCII only; Go's $ is end of text, so a trailing newline fails.
	externalIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
)

const externalIDHelp = "1-64 ASCII letters, digits, '.', '_', '+' or '-', starting with a letter or digit"

// validateExternalID checks an external_id exactly as given: it is not
// trimmed or case-folded, because the app reports the same bytes in telemetry.
// Empty means unset.
func validateExternalID(name, v string) error {
	if v == "" || externalIDRe.MatchString(v) {
		return nil
	}
	return usageErrorf("%s %q must be %s", name, v, externalIDHelp)
}

var (
	osHelp      = strings.Join(allowedOS, ", ")
	archHelp    = strings.Join(allowedArch, ", ")
	channelHelp = "1-32 lowercase letters, digits, - or _ (stable, alpha, beta, or dev; a custom name is for managers)"
)

// normalizePlatform applies the same aliases as the services (darwin -> macos, amd64 -> x86_64, ...).
func normalizePlatform(osName, arch, channel string) (string, string, string) {
	osName = strings.ToLower(strings.TrimSpace(osName))
	arch = strings.ToLower(strings.TrimSpace(arch))
	channel = strings.ToLower(strings.TrimSpace(channel))
	switch osName {
	case "win", "win32", "win64":
		osName = "windows"
	case "darwin", "osx", "mac":
		osName = "macos"
	}
	switch arch {
	case "amd64", "x64":
		arch = "x86_64"
	case "aarch64":
		arch = "arm64"
	}
	return osName, arch, channel
}

// validatePlatform normalizes and checks one os/arch/channel triple.
func validatePlatform(osName, arch, channel string) (PlatformSpec, error) {
	osName, arch, channel = normalizePlatform(osName, arch, channel)
	if channel == "" {
		channel = "stable"
	}
	if !slices.Contains(allowedOS, osName) {
		return PlatformSpec{}, usageErrorf("os %q is not supported; use one of %s", osName, osHelp)
	}
	if !slices.Contains(allowedArch, arch) {
		return PlatformSpec{}, usageErrorf("arch %q is not supported; use one of %s", arch, archHelp)
	}
	if !channelRe.MatchString(channel) {
		return PlatformSpec{}, usageErrorf("channel %q is invalid; it must be %s", channel, channelHelp)
	}
	return PlatformSpec{OS: osName, Arch: arch, Channel: channel}, nil
}

// requireWebPack checks the three fields a web zip must send to the upload service
// against the embedded engines.json, before any zip or API call. An unknown version of a
// known engine and variant passes, because the service has the current list.
func requireWebPack(osName, engine, version, variant string) error {
	if osName != "web" {
		return nil
	}
	engine = strings.TrimSpace(engine)
	version = strings.TrimSpace(version)
	variant = strings.TrimSpace(variant)
	if engine == "" || version == "" || variant == "" {
		return usageErrorf("a web build needs web_engine (%s), web_version, and web_variant from the published catalog", webEngineList())
	}
	if !enginePublished(engine, version, variant) {
		// This program's copy of the list ends with its own release. The upload
		// service asks the player for the current one, so a newer version is its call.
		if engineHasVariant(engine, variant) {
			logf("This chauffeur does not know %s %s. The upload service checks it.\n", engine, version)
			return nil
		}
		return usageErrorf("this engine version is not published for the web player: %s/%s/%s", engine, version, variant)
	}
	return nil
}

// validateWebPackFields checks web_pack and export_targets the same way the upload service does.
// A download build sends neither. A web build with both empty is a browser pack and no export targets.
func validateWebPackFields(osName, pack, exports string) error {
	pack = strings.ToLower(strings.TrimSpace(pack))
	exports = strings.TrimSpace(exports)
	if osName != "web" {
		if pack != "" || exports != "" {
			return usageErrorf("web_pack and export_targets are only for os web")
		}
		return nil
	}
	if pack == "" {
		pack = "browser"
	}
	switch pack {
	case "browser", "tiktok", "douyin", "wechat":
	default:
		return usageErrorf("web_pack must be browser, tiktok, douyin, or wechat")
	}
	allowed := map[string]bool{
		"playables": true, "devvit": true, "itch": true, "newgrounds": true,
		"yandex": true, "crazygames": true, "poki": true, "meta": true, "gamedistribution": true,
	}
	for _, part := range strings.FieldsFunc(exports, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "" {
			continue
		}
		if !allowed[part] {
			return usageErrorf("unknown export target %s", part)
		}
		if pack != "browser" {
			return usageErrorf("a mini-game pack cannot use export targets")
		}
	}
	return nil
}

// validateFilter checks optional os/arch/channel filters (empty is allowed).
func validateFilter(osName, arch, channel string) (string, string, string, error) {
	osName, arch, channel = normalizePlatform(osName, arch, channel)
	if osName != "" && !slices.Contains(allowedOS, osName) {
		return "", "", "", usageErrorf("os must be one of %s", osHelp)
	}
	if arch != "" && !slices.Contains(allowedArch, arch) {
		return "", "", "", usageErrorf("arch must be one of %s", archHelp)
	}
	if channel != "" && !channelRe.MatchString(channel) {
		return "", "", "", usageErrorf("channel must be %s", channelHelp)
	}
	return osName, arch, channel, nil
}

func validateEngineVersion(v string) (string, error) {
	v = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(v)), "v")
	if v == "" {
		return "", nil
	}
	if len(v) > 32 || !engineVersionRe.MatchString(v) {
		return "", usageErrorf("engine_version %q must look like 4.3, 4.3.1 or 4.3.0-beta.2", v)
	}
	return v, nil
}

func validateDemoURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(raw) > maxDemoURLLen {
		return usageErrorf("video/demo_url must be an http or https URL of at most %d characters", maxDemoURLLen)
	}
	return nil
}

// validateBuildFields applies the /tool/upload/build limits.
func validateBuildFields(a *BuildAsset) error {
	switch {
	case len(a.Version) > maxVersionLen:
		return usageErrorf("version must be at most %d characters", maxVersionLen)
	case len(a.Title) > maxTitleLen:
		return usageErrorf("title must be at most %d characters", maxTitleLen)
	case len(a.Description) > maxDescriptionLen:
		return usageErrorf("description must be at most %d characters", maxDescriptionLen)
	case len(a.Changelog) > maxChangelogItems:
		return usageErrorf("changelog can have at most %d entries", maxChangelogItems)
	}
	if err := validateExternalID("external_id", a.ExternalID); err != nil {
		return err
	}
	return validateDemoURL(a.Video)
}

func validUID(s string) bool { return uidRe.MatchString(strings.TrimSpace(s)) }

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
