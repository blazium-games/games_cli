package main

import (
	crand "crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// scanPollInterval is the wait between upload scan polls. Tests shrink it.
var scanPollInterval = 2 * time.Second

// backoff is the wait before retry attempt n (1-based). Tests replace it.
var backoff = func(n int) time.Duration {
	d := time.Second << (n - 1)
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

// The uploader scopes this pair to the key's project and the upload's app,
// OS, architecture and channel. The live tuple is unique (database script 120).
type testBuildTarget struct{ Version, Kind string }

// buildFileUpload is one build zip bound for games_upload.
type buildFileUpload struct {
	Path          string
	Size          int64
	Checksum      string
	BuildID       string
	Existing      *testBuildTarget
	Platform      PlatformSpec
	App           string
	WebEngine     string
	WebVersion    string
	WebVariant    string
	WebPack       string
	ExportTargets string
	// Offer is the designation sent with the file; nil sends none, so the publisher's saved choice stays.
	Offer *fileOffer
}

// fileOffer is what the website's build row calls "Demo", "For sale", price and designations.
type fileOffer struct {
	Designations   string
	ForSale        bool
	PriceCents     int64
	Demo           bool
	EmbedSupported bool
}

// offerFrom returns the offer an addfiles spec asks for, or nil when it sets none of it.
func offerFrom(a *FilesAsset) *fileOffer {
	if a == nil || (!a.Demo && !a.ForSale && a.PriceCents == 0 && a.Designations == "" && !a.EmbedSupported) {
		return nil
	}
	return &fileOffer{Designations: a.Designations, ForSale: a.ForSale, PriceCents: a.PriceCents, Demo: a.Demo, EmbedSupported: a.EmbedSupported}
}

func (o fileOffer) fields() []formField {
	flag := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	return []formField{
		{"designations", o.Designations},
		{"for_sale", flag(o.ForSale)},
		{"price_cents", strconv.FormatInt(o.PriceCents, 10)},
		{"is_demo", flag(o.Demo)},
		{"embed_supported", flag(o.EmbedSupported)},
	}
}

func (u buildFileUpload) fields() []formField {
	out := make([]formField, 0, 8)
	if target := u.Existing; target != nil {
		title := target.Version + " " + u.Platform.OS + "/" + u.Platform.Arch
		out = append(out, formField{"build", title}, formField{"build_type", target.Kind}, formField{"version", target.Version})
	} else {
		out = append(out, formField{"build_id", u.BuildID})
	}
	out = append(out, formField{"os", u.Platform.OS}, formField{"arch", u.Platform.Arch}, formField{"channel", u.Platform.Channel}, formField{"checksum", u.Checksum})
	if u.App != "" {
		out = append(out, formField{"app", u.App})
	}
	if u.Platform.OS == "web" {
		pack := u.WebPack
		if pack == "" {
			pack = "browser"
		}
		out = append(out,
			formField{"web_engine", u.WebEngine},
			formField{"web_version", u.WebVersion},
			formField{"web_variant", u.WebVariant},
			formField{"web_pack", pack},
			formField{"export_targets", u.ExportTargets},
		)
	}
	if u.Offer != nil {
		out = append(out, u.Offer.fields()...)
	}
	return out
}

// uploadBuildFile sends one zip: a single streamed request up to 64 MB,
// otherwise a chunked session. It returns the completed upload's data.
func uploadBuildFile(c *Client, u buildFileUpload) (map[string]any, error) {
	if u.Existing != nil && u.BuildID != "" {
		return nil, usageErrorf("choose one upload target")
	}
	if u.Size <= 0 || u.Size > maxBuildFileBytes {
		return nil, usageErrorf("%s is %s; build files must be between 1 byte and 5 GB", u.Path, sizeText(u.Size))
	}
	var data map[string]any
	var err error
	if u.Size <= singleShotMaxBytes {
		key := idempotencyKey(u.Checksum, u.BuildID)
		if target := u.Existing; target != nil {
			// The build UID is resolved server-side. Scope retries to the full target.
			identity := fmt.Sprintf("%q", []string{u.Checksum, u.App, target.Version, target.Kind, u.Platform.OS, u.Platform.Arch, u.Platform.Channel})
			key = fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
		}
		var nonce [16]byte
		crand.Read(nonce[:])
		attempt := fmt.Sprintf("%x", nonce)
		headers := map[string]string{"Idempotency-Key": key, "X-Upload-Attempt": attempt}
		checkReceipt := false
		data, err = waitForScanQueue(func() (map[string]any, error) {
			return withRetry("upload", func() (map[string]any, error) {
				if checkReceipt {
					receipt, lookupErr := c.GetJSON(c.filesURL("/tool/upload/receipts/" + attempt))
					if lookupErr == nil {
						logln("  file already received. Checking scan results.")
						return receipt.Data, nil
					}
					var ae *apiError
					if !errors.As(lookupErr, &ae) || ae.Status != http.StatusNotFound {
						return nil, lookupErr
					}
				}
				resp, _, err := c.PostMultipart(c.filesURL("/tool/upload/files"), u.fields(),
					[]formFile{{Field: "file", Path: u.Path, Length: -1}}, headers)
				checkReceipt = shouldRetry(err) && !scanQueueBusy(err)
				if err != nil {
					return nil, err
				}
				return resp.Data, nil
			})
		})
	} else {
		data, err = uploadInChunks(c, u)
	}
	if err != nil {
		if shouldRetry(err) {
			if u.Size > singleShotMaxBytes {
				logln("Upload interrupted. Check the build files first. If the file is missing, rerun addfiles with the same files and settings to resume while the upload is still available.")
			} else {
				logln("Upload interrupted. Check the build files first. If the file is missing, rerun addfiles to send the file again.")
			}
		}
		return nil, err
	}
	return waitForClean(c, data)
}

// waitForClean polls until the scan finishes. Only clean is success.
// pending and scanning stay in progress. infected, error, and any other
// status fail immediately, including on the first response. A 404 while
// polling means the file was removed after processing failed (4099).
func waitForClean(c *Client, data map[string]any) (map[string]any, error) {
	if done, err := classifyUpload(data); err != nil || done != nil {
		return done, err
	}
	uid, _ := data["file_uid"].(string)
	if uid == "" {
		return nil, &apiError{Status: 200, Message: "the upload service did not return a file_uid"}
	}
	deadline := time.Now().Add(35 * time.Minute)
	for {
		if time.Now().After(deadline) {
			return nil, &apiError{Status: 504, Message: "the upload was still being scanned when chauffeur stopped waiting"}
		}
		time.Sleep(scanPollInterval)
		resp, err := c.GetJSON(c.filesURL("/tool/upload/files/" + url.PathEscape(uid)))
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
				return nil, &apiError{Status: http.StatusConflict, Code: 4099, Message: "the upload was removed after processing failed"}
			}
			if shouldRetry(err) {
				continue
			}
			return nil, err
		}
		data = resp.Data
		if done, err := classifyUpload(data); err != nil || done != nil {
			return done, err
		}
	}
}

// classifyUpload accepts clean, keeps pending and scanning in progress, and
// rejects every other status. A nil result with a nil error means keep polling.
func classifyUpload(data map[string]any) (map[string]any, error) {
	status, _ := data["status"].(string)
	switch status {
	case "clean":
		if note, _ := data["error"].(string); note != "" {
			logf("Warning: %s\n", note)
		}
		return data, nil
	case "pending", "scanning":
		return nil, nil
	case "error", "infected":
		msg, _ := data["error"].(string)
		if msg == "" {
			msg = "the upload did not pass processing"
		}
		if status == "infected" {
			msg = infectedMessage(data, msg)
		}
		return nil, &apiError{Status: http.StatusConflict, Message: msg}
	default:
		if status == "" {
			status = "missing"
		}
		return nil, &apiError{Status: http.StatusConflict, Message: "unexpected upload status " + status}
	}
}

// infectedMessage names each file the virus scan flagged, with its signature
// and SHA256, from the virus_details the service returns. A staff member can
// approve a false positive by that SHA256. Without details it keeps msg.
func infectedMessage(data map[string]any, msg string) string {
	list, _ := data["virus_details"].([]any)
	var b strings.Builder
	for _, item := range list {
		d, ok := item.(map[string]any)
		if !ok {
			continue
		}
		path, _ := d["file_path"].(string)
		virus, _ := d["virus_name"].(string)
		sha, _ := d["file_sha256"].(string)
		fmt.Fprintf(&b, "\n  file: %s\n  signature: %s", path, virus)
		if sha != "" {
			fmt.Fprintf(&b, "\n  sha256: %s", sha)
		}
	}
	if b.Len() == 0 {
		return msg
	}
	return "the virus scan flagged this upload:" + b.String() +
		"\nIf this is a false positive, send the sha256 and signature to Blazium staff for approval."
}

func idempotencyKey(checksum, buildID string) string {
	return checksum + ":" + buildID
}

// scanQueueWait is how long an upload waits for a place in the virus scan
// queue, and scanQueuePause is the wait between tries. Tests shrink both.
var (
	scanQueueWait  = 45 * time.Minute
	scanQueuePause = 20 * time.Second
)

// scanQueueBusy is an upload refused because the scan queue is full, for this
// account (4292) or for everyone (5032). Builds for several systems uploaded at
// the same time meet it; it clears by itself when a scan ends.
func scanQueueBusy(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ((ae.Status == http.StatusTooManyRequests && ae.Code == 4292) ||
		(ae.Status == http.StatusServiceUnavailable && ae.Code == 5032))
}

// waitForScanQueue runs upload again while the scan queue has no place for it.
func waitForScanQueue(upload func() (map[string]any, error)) (map[string]any, error) {
	deadline := time.Now().Add(scanQueueWait)
	for told := false; ; {
		data, err := upload()
		if err == nil || !scanQueueBusy(err) || time.Now().Add(scanQueuePause).After(deadline) {
			return data, err
		}
		if !told {
			logf("  other uploads are being scanned; waiting for a place (up to %s)\n", scanQueueWait)
			told = true
		}
		time.Sleep(scanQueuePause)
	}
}

// Sessions share a limit across projects owned by the same account. Wait for
// admission before sending file bytes, separately from a full scanner queue.
func uploadSlotsFull(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests && ae.Code == 4291
}

// Use a long enough floor to avoid consuming the hourly attempts on a busy
// project. Spread clients out when an entire class starts together.
func uploadSlotDelay(value string, now time.Time) time.Duration {
	const minimum = 90 * time.Second
	wait := minimum
	if seconds, err := strconv.ParseUint(strings.TrimSpace(value), 10, 32); err == nil {
		wait = max(wait, time.Duration(seconds)*time.Second)
	} else if date, err := http.ParseTime(value); err == nil {
		wait = max(wait, date.Sub(now))
	}
	return wait + rand.N(15*time.Second)
}

var nextSlotDelay = uploadSlotDelay

func requestUploadSlot(c *Client, form url.Values) (map[string]any, error) {
	var deadline time.Time
	for {
		var headers http.Header
		data, err := withRetry("opening the upload session", func() (map[string]any, error) {
			resp, h, err := c.PostForm(c.filesURL("/tool/upload/sessions"), form)
			headers = h
			if err != nil {
				return nil, err
			}
			return resp.Data, nil
		})
		if !uploadSlotsFull(err) {
			return data, err
		}
		now := time.Now()
		delay := nextSlotDelay(headers.Get("Retry-After"), now)
		first := deadline.IsZero()
		if first {
			deadline = now.Add(scanQueueWait)
		}
		if now.Add(delay).After(deadline) {
			return nil, err
		}
		if first {
			logf("  This account has no free upload slots. Waiting up to %.0f minutes for another upload to finish. Press Ctrl+C to cancel.\n", scanQueueWait.Minutes())
		}
		time.Sleep(delay)
	}
}

// withRetry retries network errors, rate limits and server errors with backoff.
func withRetry(what string, call func() (map[string]any, error)) (map[string]any, error) {
	var lastErr error
	for attempt := 1; attempt <= maxChunkTries; attempt++ {
		data, err := call()
		if err == nil {
			return data, nil
		}
		lastErr = err
		if !shouldRetry(err) || scanQueueBusy(err) || uploadSlotsFull(err) || attempt == maxChunkTries {
			break
		}
		wait := backoff(attempt)
		logf("  %s failed (%v); retrying in %s (%d/%d)\n", what, firstLine(err), wait, attempt, maxChunkTries-1)
		time.Sleep(wait)
	}
	return nil, lastErr
}

func shouldRetry(err error) bool {
	var ne *networkError
	var ae *apiError
	if errors.As(err, &ne) {
		return true
	}
	return errors.As(err, &ae) && (ae.retryable() || (ae.Status == http.StatusConflict && ae.Code == 4047))
}

func uploadInChunks(c *Client, u buildFileUpload) (map[string]any, error) {
	form := url.Values{}
	for _, f := range u.fields() {
		form.Set(f.Name, f.Value)
	}
	// The local temporary name changes whenever addfiles recreates the zip.
	// A stable display name lets the service match the same build and checksum.
	filename := filepath.Base(u.Path)
	if strings.HasPrefix(filename, "chauffeur-upload-") && strings.HasSuffix(filename, ".zip") {
		filename = "chauffeur-upload.zip"
	}
	form.Set("filename", filename)
	form.Set("resume", "1")
	var resumeSupported bool
	form.Set("total_size", strconv.FormatInt(u.Size, 10))
	open := func() (string, int64, error) {
		opened, err := requestUploadSlot(c, form)
		if err != nil {
			return "", 0, err
		}
		resumeSupported, _ = opened["resume_supported"].(bool)
		id, _ := opened["session_id"].(string)
		if id == "" {
			return "", 0, &apiError{Status: 200, Message: "the upload service did not return a session_id"}
		}
		off := int64(0)
		if cur, exists := opened["current_size"]; exists {
			n, ok := offsetOf(cur)
			if !ok || n > u.Size {
				return "", 0, &apiError{Status: http.StatusBadGateway, Message: fmt.Sprintf("the upload service reported an offset outside the %d byte file", u.Size)}
			}
			off = n
		}
		if off > 0 {
			logf("  resuming at byte %d of %d. Completed parts are already stored.\n", off, u.Size)
		} else {
			logf("  uploading %s in %s chunks\n", sizeText(u.Size), sizeText(chunkBytes))
		}
		return id, off, nil
	}
	sessionID, offset, err := open()
	if err != nil {
		return nil, err
	}

	tries, reopened, stalled := 0, 0, 0
	var queueDeadline time.Time
	waiting := false
	for offset < u.Size {
		length := min(chunkBytes, u.Size-offset)
		resp, _, err := c.PostMultipart(c.filesURL("/tool/upload/files"), nil,
			[]formFile{{Field: "file", Path: u.Path, Name: filename, Offset: offset, Length: length}},
			map[string]string{
				"X-Upload-Session-ID": sessionID,
				"Content-Range":       fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, u.Size),
			})
		if err != nil {
			var ae *apiError
			// The last chunk needs a place in the scan queue. Send it again once
			// one is free; a service that closed the session answers 4045 below.
			if scanQueueBusy(err) {
				if !waiting {
					waiting = true
					queueDeadline = time.Now().Add(scanQueueWait)
					logf("  other uploads are being scanned; waiting for a place (up to %s)\n", scanQueueWait)
				}
				if time.Now().Add(scanQueuePause).After(queueDeadline) {
					return nil, err
				}
				time.Sleep(scanQueuePause)
				continue
			}
			tries++
			isAPI := errors.As(err, &ae)
			// 4045: the session expired or the server lost it. Start over in a new one.
			if isAPI && ae.Code == 4045 && reopened < maxSessionReopens {
				reopened++
				logf("  the upload session is gone; opening a new one (%d/%d)\n", reopened, maxSessionReopens)
				if sessionID, offset, err = open(); err != nil {
					return nil, err
				}
				tries, stalled = 0, 0
				continue
			}
			// 4044 with current_size: the server has a different amount of the file
			// than we thought (a lost acknowledgement or a failed write). Resume there.
			if isAPI && ae.Code == 4044 && (ae.Status == 400 || ae.Status == 409) && ae.Data != nil && tries < maxChunkTries {
				if cur, ok := ae.Data["current_size"]; ok {
					next, oerr := applyServerOffset(offset, u.Size, cur, &stalled)
					if oerr != nil {
						return nil, oerr
					}
					offset = next
					logf("  resuming at byte %d\n", offset)
					continue
				}
			}
			if !shouldRetry(err) || tries >= maxChunkTries {
				return nil, err
			}
			wait := backoff(tries)
			logf("  chunk at byte %d failed (%v); retrying in %s (%d/%d)\n", offset, firstLine(err), wait, tries, maxChunkTries-1)
			time.Sleep(wait)
			// The service may have stored the data before the reply was lost.
			// Ask for the committed offset before sending another body.
			if resumeSupported {
				form.Set("resume_session", sessionID)
				nextID, next, checkErr := open()
				form.Del("resume_session")
				if checkErr != nil {
					if errors.As(checkErr, &ae) && (ae.Code == 4045 || ae.Code == 4047) {
						return nil, &apiError{Status: http.StatusBadGateway, Message: "Could not confirm the last part. Check the build files before running addfiles again."}
					}
					return nil, checkErr
				}
				if nextID != sessionID {
					return nil, &apiError{Status: http.StatusBadGateway, Message: "The upload changed while checking progress. Check the build files before retrying."}
				}
				if next > offset {
					tries, stalled = 0, 0
				}
				sessionID, offset = nextID, next
			}
			continue
		}
		tries = 0
		if _, done := resp.Data["file_uid"]; done {
			logf("  uploaded %s (100%%)\n", sizeText(u.Size))
			return resp.Data, nil
		}
		if cur, ok := resp.Data["current_size"]; ok {
			next, oerr := applyServerOffset(offset, u.Size, cur, &stalled)
			if oerr != nil {
				return nil, oerr
			}
			offset = next
		} else {
			offset += length
			stalled = 0
		}
		logf("  uploaded %s of %s (%.0f%%)\n", sizeText(offset), sizeText(u.Size), float64(offset)*100/float64(u.Size))
	}
	return nil, &apiError{Status: 200, Message: "the upload finished without a file_uid"}
}

// offsetOf parses a server byte offset. Negative, fractional, and oversized
// values are rejected so a bad current_size cannot walk the file pointer.
func offsetOf(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n < 0 || n > float64(maxBuildFileBytes) || n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	case int64:
		if n < 0 || n > maxBuildFileBytes {
			return 0, false
		}
		return n, true
	case int:
		if n < 0 || int64(n) > maxBuildFileBytes {
			return 0, false
		}
		return int64(n), true
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		if err != nil || i < 0 || i > maxBuildFileBytes {
			return 0, false
		}
		return i, true
	default:
		return 0, false
	}
}

// applyServerOffset accepts a current_size inside the file. An offset that
// does not move forward is counted, and the upload fails after maxChunkTries
// responses that make no progress.
func applyServerOffset(current, size int64, raw any, stalled *int) (int64, error) {
	next, ok := offsetOf(raw)
	if !ok || next > size {
		return 0, &apiError{Status: http.StatusBadGateway, Message: fmt.Sprintf("the upload service reported an offset outside the %d byte file", size)}
	}
	if next <= current {
		*stalled++
		if *stalled >= maxChunkTries {
			return 0, &apiError{Status: http.StatusBadGateway, Message: "the upload made no progress"}
		}
	} else {
		*stalled = 0
	}
	return next, nil
}

func int64Of(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

func firstLine(err error) string {
	s := err.Error()
	for i, r := range s {
		if r == '\n' {
			return s[:i]
		}
	}
	return s
}
