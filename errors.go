package main

import (
	"errors"
	"fmt"
)

// Exit codes: 0 success, 1 usage or validation error, 2 API error, 3 network
// error (uploads retry first).
const (
	exitOK      = 0
	exitUsage   = 1
	exitAPI     = 2
	exitNetwork = 3
)

type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usageErrorf(format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...)}
}

// apiError is a response the service rejected, parsed from the
// {success, data, error{code, message}} envelope.
type apiError struct {
	Status  int
	Code    int
	Message string
	Data    map[string]any
	// Beside is the data next to the error, where the analytics routes say what
	// a name can be.
	Beside            map[string]any
	RetryAfterSeconds int
}

func (e *apiError) hint() string {
	if e.Status == 429 && e.RetryAfterSeconds > 0 {
		wait := fmt.Sprintf("Wait %d seconds before trying again.", e.RetryAfterSeconds)
		if e.RetryAfterSeconds == 1 {
			wait = "Wait one second before trying again."
		}
		if e.RetryAfterSeconds == 60 {
			wait = "Wait a minute before trying again."
		}
		if e.Code == gitRepositoryBusy {
			return "Let active Git or LFS transfers finish. " + wait
		}
		return wait
	}
	return codeHint(e.Status, e.Code)
}

func (e *apiError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", e.Status)
	}
	if e.Code != 0 {
		msg = fmt.Sprintf("API error [%d]: %s", e.Code, msg)
	} else {
		msg = "API error: " + msg
	}
	if h := e.hint(); h != "" {
		msg += "\n  hint: " + h
	}
	return msg
}

// retryable reports whether trying again may succeed: rate limits and server errors.
func (e *apiError) retryable() bool {
	return e.Status == 429 || e.Status >= 500
}

// partialError is a pull that finished some files and failed others. It exits 2.
type partialError struct{ msg string }

func (e *partialError) Error() string { return e.msg }

type networkError struct{ err error }

func (e *networkError) Error() string { return "network error: " + e.err.Error() }
func (e *networkError) Unwrap() error { return e.err }

var codeHints = map[int]string{
	4025: "the deploy key was rejected. Check BLAZIUM_ACCESS_TOKEN and BLAZIUM_SECRET_KEY. The access token is on the Deploy keys tab. The secret cannot be shown again, so a missing token is not fixed by creating a new key.",
	4026: "a build field is missing or too long: version (32), title (255), description (10000), changelog (100 entries), demo_url (http/https, 255), engine_version (like 4.3).",
	4037: "the upload body could not be read; the file field must come after the form fields.",
	4038: "the build could not be identified; pass the build_id printed by chauffeur build.",
	4039: "the build was not found for this deploy key's game.",
	4512: "the listing is locked by moderation.",
	4041: "os, arch, channel, checksum or filename is invalid, the web engine is not published, the pack names a host that is not allowed, or a page reads the play session. os: " + osHelp + "; arch: " + archHelp + "; build files must be .zip. A web build needs web_engine (" + webEngineList() + "), web_version, and web_variant from the published catalog.",
	4042: "the build request body is not valid JSON.",
	4043: "the file is too large (5 GB per build file, 512 MB per symbol file).",
	4044: "the chunk does not continue the upload session; chauffeur resumes from the server's position.",
	4045: "the upload session expired or was not found; run the command again.",
	4046: "the checksum does not match the uploaded bytes; the file may have changed during upload.",
	4049: "symbol files must be Breakpad .sym files with a MODULE header, or a .zip of them.",
	4068: "this project's plan does not include that. Upgrade on the project's Plan page, or remove what the message names from designations, export_targets or web_pack.",
	4096: "the game owner must verify their email on blazium.games before uploading.",
	4097: "the project owner is suspended and cannot upload.",
	5031: "the web player service did not answer; retry the upload.",
	4150: "the media request is invalid; kind must be cover, thumbnail or gallery.",
	4151: "the image does not match its slot. Thumbnail 960x540 to 1920x1080 (5 MB, 16:9), cover 1024x576 to 2048x1152 (8 MB, 16:9), screenshot 1280x720 to 2048x1152 (10 MB, 16:9), avatar 256x256 to 512x512 (2 MB, square). PNG, JPEG, GIF or WebP.",
	4035: "web builds are hosted by Blazium and cannot be downloaded; download a native build instead.",
	4099: "the file is still being virus scanned; try again in a minute.",
	4220: "the file was rejected by the virus scan and cannot be downloaded.",
	4152: "the gallery is full (20 images); delete one with chauffeur media delete first.",
	4153: "a public listing needs a cover and thumbnail; replace it instead of deleting.",
	4154: "the order must list every gallery image uid exactly once (see chauffeur media list).",
	4166: "a filter is invalid. os: " + osHelp + "; arch: " + archHelp + ".",
	4300: "the Scripted API request is invalid; check the scope, channel, key and name.",
	4308: "the game is over its plan's Scripted API storage limit, so data is read-only. Delete data or upgrade the plan.",
	4313: "the Scripted API data store is unavailable; try again shortly.",
	4317: "that channel is not one of this game's release channels.",
	4322: "the Scripted API service is unavailable; try again shortly.",
	4290: "rate limited; wait a while and try again.",
	4292: "this account already has uploads waiting for a virus scan; try again when one finishes.",
	5032: "the virus scan queue is full; try again in a few minutes.",
	4291: "The account that owns this project has no free upload slots. Try again after another upload finishes or expires.",
	// MCP events feed (JSON-RPC style codes).
	-32601: "MCP events are not turned on yet.",
	-32024: "a deploy key reads bug.created, build.scanned and crash.created for its own game only.",
	-32025: "polled too often; wait a minute and try again.",
}

func codeHint(status, code int) string {
	if code == 4039 {
		switch status {
		case 403:
			return "the project owner is suspended."
		case 404:
			return "the build was not found for this deploy key's game."
		}
	}
	return codeHints[code]
}

func exitCode(err error) int {
	if err == nil {
		return exitOK
	}
	var ue *usageError
	var sue *structuredUsageError
	var ae *apiError
	var ne *networkError
	var ie *integrityError
	var pe *partialError
	switch {
	case errors.As(err, &ae), errors.As(err, &ie), errors.As(err, &pe):
		return exitAPI
	case errors.As(err, &ne):
		return exitNetwork
	case errors.As(err, &ue), errors.As(err, &sue):
		return exitUsage
	}
	return exitUsage
}
