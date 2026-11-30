package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Crash dumps, symbols and build files can be gigabytes, so they are streamed
// to <dest>.part, resumed with a Range request after an interruption, checked,
// and only then renamed to <dest>. Nothing here is held in memory.

// defaultMaxDownload is the largest single file a pull writes unless --max-size raises it.
const defaultMaxDownload int64 = 2 << 30

// diskMargin is left free on the volume on top of the file being written.
const diskMargin int64 = 16 << 20

// maxDownloadAttempts bounds one file: resumes after a network error or a 5xx,
// and one fresh link after the old one was refused.
const maxDownloadAttempts = 5

var (
	// retryDelay is the pause before resuming; tests set it to zero.
	retryDelay = func(attempt int) time.Duration { return time.Duration(attempt) * 2 * time.Second }
	// progressEvery is how often a long download reports; tests shrink it.
	progressEvery = 3 * time.Second

	sha256HexRe = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
)

// integrityError is a download that finished but is not the file the service listed.
type integrityError struct{ msg string }

func (e *integrityError) Error() string { return e.msg }

type largeOpts struct {
	MaxBytes int64                  // refuse more than this; 0 uses defaultMaxDownload
	Size     int64                  // size from the listing, 0 when unknown
	Checksum string                 // sha256 hex, optionally "sha256:" prefixed; other forms are not checked
	Label    string                 // shown in progress lines
	Quiet    bool                   // no progress lines
	Refetch  func() (string, error) // asks the service for a new link when the old one is refused
}

type largeResult struct {
	Bytes    int64
	Resumed  bool
	Verified bool
}

func normalizeSum(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "sha256:"))
	if sha256HexRe.MatchString(s) {
		return s
	}
	return ""
}

// downloadRange is GET rawURL, from offset when it is above zero. The deploy
// key goes only to the API host, never to a storage or CDN host.
func (c *Client) downloadRange(rawURL string, offset int64) (*http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, usageErrorf("invalid download URL")
	}
	if u.Scheme != "https" && !loopbackHost(u.Hostname()) {
		return nil, usageErrorf("download URL must use https")
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, usageErrorf("invalid download URL")
	}
	if api, _ := url.Parse(c.baseURL); api != nil && strings.EqualFold(u.Host, api.Host) {
		req.Header.Set("X-Access-Token", c.accessToken)
		req.Header.Set("X-Secret-Key", c.secretKey)
	}
	req.Header.Set("User-Agent", "chauffeur/"+version)
	req.Header.Set("Accept-Encoding", "identity")
	if offset > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, &networkError{err: scrubError(err, c.secretKey, c.accessToken)}
	}
	return resp, nil
}

// contentRangeStart reads the first byte of "bytes START-END/TOTAL".
func contentRangeStart(h string) (int64, bool) {
	h = strings.TrimSpace(h)
	if !strings.HasPrefix(h, "bytes ") {
		return 0, false
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(h, "bytes "), "-")
	n, err := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
	return n, err == nil && n >= 0
}

type progressReader struct {
	r     io.Reader
	label string
	base  int64
	total int64
	n     int64
	last  time.Time
	quiet bool
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if !p.quiet && time.Since(p.last) >= progressEvery {
		p.last = time.Now()
		p.report()
	}
	return n, err
}

func (p *progressReader) report() {
	done := p.base + p.n
	if p.total > 0 {
		fmt.Fprintf(stderr, "  %s: %s of %s (%d%%)\n", termSafe(p.label), sizeText(done), sizeText(p.total), done*100/p.total)
		return
	}
	fmt.Fprintf(stderr, "  %s: %s\n", termSafe(p.label), sizeText(done))
}

// checkDownloadTarget refuses a destination that is a symlink or a directory.
func checkDownloadTarget(path string) error {
	st, err := os.Lstat(path)
	switch {
	case err != nil && os.IsNotExist(err):
		return nil
	case err != nil:
		return err
	case st.Mode()&os.ModeSymlink != 0:
		return usageErrorf("refusing to write through symlink %s", path)
	case st.IsDir():
		return usageErrorf("%s is a directory", path)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// DownloadLarge streams rawURL to dest through dest+".part". An interrupted
// download is resumed from the part file, a refused link is replaced once with
// o.Refetch, and the finished file is checked against o.Size and o.Checksum
// before it replaces dest.
func (c *Client) DownloadLarge(rawURL, dest string, o largeOpts) (largeResult, error) {
	var res largeResult
	max := o.MaxBytes
	if max <= 0 {
		max = defaultMaxDownload
	}
	if o.Size > max {
		return res, usageErrorf("%s is %s, over the --max-size limit of %s", termSafe(o.Label), sizeText(o.Size), sizeText(max))
	}
	if err := checkDownloadTarget(dest); err != nil {
		return res, err
	}
	part := dest + ".part"
	if err := checkDownloadTarget(part); err != nil {
		return res, err
	}
	refetched := false
	var lastErr error
	for attempt := 1; attempt <= maxDownloadAttempts; attempt++ {
		if attempt > 1 {
			time.Sleep(retryDelay(attempt - 1))
		}
		var offset int64
		if st, err := os.Lstat(part); err == nil {
			offset = st.Size()
		}
		if o.Size > 0 && offset > o.Size {
			os.Remove(part)
			offset = 0
		}
		if offset > max {
			os.Remove(part)
			offset = 0
		}
		if o.Size > 0 && offset == o.Size {
			lastErr = nil
			break
		}
		done, err := c.fetchInto(rawURL, part, offset, max, o, &res)
		if err == nil && done {
			lastErr = nil
			break
		}
		lastErr = err
		var ae *apiError
		switch {
		case errors.As(err, &ae) && ae.Status == http.StatusForbidden && o.Refetch != nil && !refetched:
			refetched = true
			next, rerr := o.Refetch()
			if rerr != nil {
				return res, rerr
			}
			rawURL = next
		case errors.As(err, &ae) && !ae.retryable() && ae.Status != http.StatusRequestedRangeNotSatisfiable:
			return res, err
		case err != nil && !isTransient(err):
			return res, err
		}
	}
	if lastErr != nil {
		return res, lastErr
	}
	st, err := os.Lstat(part)
	if err != nil {
		return res, err
	}
	if o.Size > 0 && st.Size() != o.Size {
		os.Remove(part)
		return res, &integrityError{fmt.Sprintf("%s is %d bytes but the service lists %d; the partial file was removed, run the command again", termSafe(o.Label), st.Size(), o.Size)}
	}
	if want := normalizeSum(o.Checksum); want != "" {
		got, err := fileSHA256(part)
		if err != nil {
			return res, err
		}
		if got != want {
			os.Remove(part)
			return res, &integrityError{fmt.Sprintf("%s does not match its sha256 checksum; the file was removed, run the command again", termSafe(o.Label))}
		}
		res.Verified = true
	}
	if err := checkDownloadTarget(dest); err != nil {
		return res, err
	}
	if err := os.Rename(part, dest); err != nil {
		return res, err
	}
	res.Bytes = st.Size()
	return res, nil
}

// isTransient reports errors worth resuming after: the network dropped, or the service said to retry.
func isTransient(err error) bool {
	var ne *networkError
	if errors.As(err, &ne) {
		return true
	}
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.retryable() || ae.Status == http.StatusRequestedRangeNotSatisfiable
	}
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// fetchInto makes one request and appends its body to part. done is true when
// the body was read to its end.
func (c *Client) fetchInto(rawURL, part string, offset, max int64, o largeOpts, res *largeResult) (bool, error) {
	resp, err := c.downloadRange(rawURL, offset)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		offset = 0
	case http.StatusPartialContent:
		start, ok := contentRangeStart(resp.Header.Get("Content-Range"))
		if !ok || start != offset {
			os.Remove(part)
			return false, &networkError{err: errors.New("the server resumed from the wrong place")}
		}
		res.Resumed = offset > 0
	case http.StatusRequestedRangeNotSatisfiable:
		os.Remove(part)
		return false, &apiError{Status: resp.StatusCode, Message: "the partial file no longer matches; starting again"}
	default:
		msg := "download failed: " + resp.Status
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
			msg = "the download link was refused or has expired (" + resp.Status + ")"
		}
		return false, &apiError{Status: resp.StatusCode, Message: msg}
	}
	total := o.Size
	if resp.ContentLength >= 0 {
		total = offset + resp.ContentLength
	}
	if total > max {
		return false, usageErrorf("%s is %s, over the --max-size limit of %s", termSafe(o.Label), sizeText(total), sizeText(max))
	}
	dir := filepath.Dir(part)
	if free, ok := freeDiskBytes(dir); ok && total > 0 && total-offset+diskMargin > free {
		return false, usageErrorf("not enough free space in %s: %s needed, %s free", dir, sizeText(total-offset+diskMargin), sizeText(free))
	}
	f, err := openNoFollow(part, 0o600)
	if err != nil {
		return false, err
	}
	if offset == 0 {
		err = f.Truncate(0)
	} else {
		_, err = f.Seek(offset, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return false, err
	}
	pr := &progressReader{r: io.LimitReader(resp.Body, max-offset+1), label: o.Label, base: offset, total: total, last: time.Now(), quiet: o.Quiet || jsonOutput}
	n, copyErr := io.Copy(f, pr)
	syncErr := f.Sync()
	closeErr := f.Close()
	if offset+n > max {
		os.Remove(part)
		return false, usageErrorf("%s is larger than the --max-size limit of %s", termSafe(o.Label), sizeText(max))
	}
	switch {
	case copyErr != nil:
		return false, &networkError{err: scrubError(copyErr, c.secretKey, c.accessToken)}
	case syncErr != nil:
		return false, syncErr
	case closeErr != nil:
		return false, closeErr
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return false, &networkError{err: io.ErrUnexpectedEOF}
	}
	if !o.Quiet && !jsonOutput && n > 0 && total >= 8<<20 {
		pr.report()
	}
	return true, nil
}
