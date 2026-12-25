package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Client wraps HTTP client with authentication
type Client struct {
	baseURL     string
	uploadURL   string
	accessToken string
	secretKey   string
	bearerToken string
	gameUID     string
	httpClient  *http.Client
}

// NewClient creates a new authenticated HTTP client
func NewClient(baseURL, accessToken, secretKey string) *Client {
	return &Client{
		baseURL:     strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		accessToken: accessToken,
		secretKey:   secretKey,
		httpClient:  newHTTPClient(),
	}
}

// NewBearerClient creates an authenticated HTTP client using a developer Bearer JWT
// (and optional game UID) instead of a per-game deploy key.
func NewBearerClient(baseURL, bearerToken, gameUID string) *Client {
	return &Client{
		baseURL:     strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		bearerToken: strings.TrimSpace(bearerToken),
		gameUID:     strings.TrimSpace(gameUID),
		httpClient:  newHTTPClient(),
	}
}

func (c *Client) applyAuth(req *http.Request) {
	if c.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
		if c.gameUID != "" {
			req.Header.Set("X-Game-UID", c.gameUID)
		}
		return
	}
	req.Header.Set("X-Access-Token", c.accessToken)
	req.Header.Set("X-Secret-Key", c.secretKey)
}

// credentialHeaders are dropped when a redirect leaves the original host.
var credentialHeaders = []string{"X-Access-Token", "X-Secret-Key", "Authorization", "PAYMENT-SIGNATURE"}

// newHTTPClient bounds every phase of a request. The overall timeout is long
// because single-shot build uploads can be large.
func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Hour,
		Transport: &http.Transport{
			Proxy:                 proxyForRequest,
			DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   30 * time.Second,
			ResponseHeaderTimeout: 10 * time.Minute,
			ExpectContinueTimeout: 1 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
		CheckRedirect: checkRedirect,
	}
}

// proxyForRequest keeps every host loopbackHost accepts off the proxy. The
// standard bypass only matches lowercase "localhost", so a loopback API URL
// spelled any other way would hand the deploy key to the proxy.
func proxyForRequest(req *http.Request) (*url.URL, error) {
	if loopbackHost(req.URL.Hostname()) {
		return nil, nil
	}
	return http.ProxyFromEnvironment(req)
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 redirects")
	}
	first := via[0].URL
	if first.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("refusing redirect from https to %s", req.URL.Scheme)
	}
	if req.URL.Scheme == "http" && !loopbackHost(req.URL.Hostname()) {
		return fmt.Errorf("refusing redirect to http://%s", req.URL.Hostname())
	}
	if !strings.EqualFold(req.URL.Host, first.Host) {
		for _, h := range credentialHeaders {
			req.Header.Del(h)
		}
	}
	return nil
}

func (c *Client) SetUploadURL(uploadURL string) {
	c.uploadURL = strings.TrimRight(strings.TrimSpace(uploadURL), "/")
}

// filesURL is an endpoint on the upload service (games_upload).
func (c *Client) filesURL(path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	base := c.uploadURL
	if base == "" {
		base = c.baseURL
	}
	return base + path
}

// buildURL is an endpoint on the API (games_service). Full URLs are used as-is.
func (c *Client) buildURL(endpoint string) string {
	if strings.HasPrefix(endpoint, "http://") || strings.HasPrefix(endpoint, "https://") {
		return endpoint
	}
	return c.baseURL + endpoint
}

// APIResponse represents the standard API response structure
type APIResponse struct {
	Success bool           `json:"success"`
	Data    map[string]any `json:"data,omitempty"`
	Error   *struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data,omitempty"`
	} `json:"error,omitempty"`
	// file is an answer that is not JSON.
	file []byte
}

const maxResponseBytes = 8 << 20

func (c *Client) newRequest(method, target string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequest(method, target, body)
	if err != nil {
		return nil, usageErrorf("invalid URL %s: %v", redactURL(target), err)
	}
	c.applyAuth(req)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "chauffeur/"+version)
	return req, nil
}

// do sends req and parses the {success, data, error} envelope. Failures come
// back as *apiError (the service answered) or *networkError (it didn't).
func (c *Client) do(req *http.Request) (*APIResponse, http.Header, error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, &networkError{err: scrubError(err, c.secretKey, c.accessToken, c.bearerToken)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, resp.Header, &networkError{err: fmt.Errorf("reading the response: %w", err)}
	}
	if len(raw) > maxResponseBytes {
		return nil, resp.Header, &apiError{Status: resp.StatusCode, Message: "response is larger than 8 MB"}
	}
	if kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); kind == "text/csv" && req.Header.Get("Accept") == kind && resp.StatusCode == http.StatusOK {
		return &APIResponse{Success: true, file: raw}, resp.Header, nil
	}
	var apiResp APIResponse
	if err := json.Unmarshal(raw, &apiResp); err != nil {
		msg := http.StatusText(resp.StatusCode)
		if resp.StatusCode < 400 {
			msg = "the server answered with something other than JSON"
		}
		return nil, resp.Header, &apiError{Status: resp.StatusCode, Message: msg}
	}
	if !apiResp.Success || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		ae := &apiError{Status: resp.StatusCode}
		if apiResp.Error != nil {
			ae.Code, ae.Message, ae.Data = apiResp.Error.Code, apiResp.Error.Message, apiResp.Error.Data
			ae.Beside = apiResp.Data
		} else if ev, ok := apiResp.Data["event_error"].(map[string]any); ok {
			// The event feed reports JSON-RPC style errors inside data.
			code, _ := ev["code"].(float64)
			ae.Code = int(code)
			ae.Message, _ = ev["message"].(string)
			ae.Data, _ = ev["data"].(map[string]any)
			if reason, _ := ae.Data["reason"].(string); reason != "" {
				ae.Message += ": " + reason
			}
		}
		return nil, resp.Header, ae
	}
	return &apiResp, resp.Header, nil
}

func (c *Client) sendJSON(method, target string, body any) (*APIResponse, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to encode the request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := c.newRequest(method, target, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, _, err := c.do(req)
	return resp, err
}

// PostForCSV sends JSON and returns the CSV that the service answers with.
// Errors come as JSON, as for every other request.
func (c *Client) PostForCSV(endpoint string, body any) ([]byte, http.Header, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to encode the request: %w", err)
	}
	req, err := c.newRequest(http.MethodPost, c.buildURL(endpoint), bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/csv")
	resp, header, err := c.do(req)
	if err != nil {
		return nil, header, err
	}
	if resp.file == nil {
		return nil, header, &apiError{Status: http.StatusOK, Message: "the service answered with JSON and not with a CSV"}
	}
	return resp.file, header, nil
}

// GetJSON sends a GET to the API.
func (c *Client) GetJSON(endpoint string) (*APIResponse, error) {
	return c.sendJSON(http.MethodGet, c.buildURL(endpoint), nil)
}

// DownloadFile writes rawURL to dest. The deploy key is sent only when the URL
// is on the API host. A redirect to another host drops it.
func (c *Client) DownloadFile(rawURL, dest string) error {
	return c.downloadFile(rawURL, dest, maxDownloadBytes)
}

// downloadFile is DownloadFile for a file that may have at most limit bytes.
func (c *Client) downloadFile(rawURL, dest string, limit int64) error {
	resp, err := c.download(rawURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := openForOverwrite(dest, 0o600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, limit+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n > limit {
		os.Remove(dest)
	}
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n > limit {
		return fmt.Errorf("download is larger than %s", sizeText(limit))
	}
	return nil
}

// DownloadBytes reads rawURL into memory under the same rules as DownloadFile.
func (c *Client) DownloadBytes(rawURL string) ([]byte, error) {
	resp, err := c.download(rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDownloadBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxDownloadBytes {
		return nil, fmt.Errorf("download is larger than 40 MB")
	}
	return body, nil
}

func (c *Client) download(rawURL string) (*http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, usageErrorf("invalid download URL")
	}
	if u.Scheme != "https" && !loopbackHost(u.Hostname()) {
		return nil, usageErrorf("download URL must use https")
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	api, _ := url.Parse(c.baseURL)
	if api != nil && strings.EqualFold(u.Host, api.Host) {
		c.applyAuth(req)
	}
	req.Header.Set("User-Agent", "chauffeur/"+version)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, &networkError{err: scrubError(err, c.secretKey, c.accessToken, c.bearerToken)}
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("download failed: %s", resp.Status)
	}
	return resp, nil
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// PostJSON sends a POST request with JSON body to the API.
func (c *Client) PostJSON(endpoint string, body any) (*APIResponse, error) {
	return c.sendJSON(http.MethodPost, c.buildURL(endpoint), body)
}

// PutJSON sends a PUT request with JSON body to the API.
func (c *Client) PutJSON(endpoint string, body any) (*APIResponse, error) {
	return c.sendJSON(http.MethodPut, c.buildURL(endpoint), body)
}

// Delete sends a DELETE to the API.
func (c *Client) Delete(endpoint string) (*APIResponse, error) {
	return c.sendJSON(http.MethodDelete, c.buildURL(endpoint), nil)
}

// PostForm sends an application/x-www-form-urlencoded POST to target.
func (c *Client) PostForm(target string, fields url.Values) (*APIResponse, http.Header, error) {
	req, err := c.newRequest(http.MethodPost, target, strings.NewReader(fields.Encode()))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return c.do(req)
}

// formField is one ordered multipart text field. The upload service reads
// fields before the file, so order matters.
type formField struct{ Name, Value string }

// formFile is one file part: Length bytes of Path starting at Offset, or the
// whole file when Length < 0. When File is set the part is read from that
// handle, which the caller owns, and Path only names it.
type formFile struct {
	Field  string
	Path   string
	File   *os.File
	Name   string
	Offset int64
	Length int64
}

// multipartBody streams fields and file sections without buffering file
// contents, and knows its exact length so no chunked encoding is needed.
func multipartBody(fields []formField, files []formFile) (io.Reader, int64, string, func(), error) {
	var (
		segs    []io.Reader
		total   int64
		handles []*os.File
		buf     bytes.Buffer
	)
	closeAll := func() {
		for _, f := range handles {
			f.Close()
		}
	}
	flush := func() {
		if buf.Len() == 0 {
			return
		}
		b := append([]byte(nil), buf.Bytes()...)
		segs = append(segs, bytes.NewReader(b))
		total += int64(len(b))
		buf.Reset()
	}
	mw := multipart.NewWriter(&buf)
	for _, f := range fields {
		if err := mw.WriteField(f.Name, f.Value); err != nil {
			return nil, 0, "", closeAll, err
		}
	}
	for _, ff := range files {
		fh := ff.File
		if fh == nil {
			var err error
			fh, err = os.Open(ff.Path)
			if err != nil {
				closeAll()
				return nil, 0, "", func() {}, usageErrorf("cannot open %s: %v", ff.Path, err)
			}
			handles = append(handles, fh)
		}
		length := ff.Length
		if length < 0 {
			st, err := fh.Stat()
			if err != nil {
				closeAll()
				return nil, 0, "", func() {}, err
			}
			length = st.Size() - ff.Offset
		}
		name := ff.Name
		if name == "" {
			name = filepath.Base(ff.Path)
		}
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, ff.Field, name))
		h.Set("Content-Type", "application/octet-stream")
		if _, err := mw.CreatePart(h); err != nil {
			closeAll()
			return nil, 0, "", func() {}, err
		}
		flush()
		segs = append(segs, io.NewSectionReader(fh, ff.Offset, length))
		total += length
	}
	if err := mw.Close(); err != nil {
		closeAll()
		return nil, 0, "", func() {}, err
	}
	flush()
	return io.MultiReader(segs...), total, mw.FormDataContentType(), closeAll, nil
}

// PostMultipart streams fields and files to target.
func (c *Client) PostMultipart(target string, fields []formField, files []formFile, headers map[string]string) (*APIResponse, http.Header, error) {
	body, length, ctype, done, err := multipartBody(fields, files)
	if err != nil {
		return nil, nil, err
	}
	defer done()
	req, err := c.newRequest(http.MethodPost, target, body)
	if err != nil {
		return nil, nil, err
	}
	req.ContentLength = length
	req.Header.Set("Content-Type", ctype)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return c.do(req)
}

// scrubError removes credentials from an error message, in case a proxy or
// transport ever echoes them.
func scrubError(err error, secrets ...string) error {
	msg := err.Error()
	changed := false
	for _, s := range secrets {
		if len(s) >= 4 && strings.Contains(msg, s) {
			msg = strings.ReplaceAll(msg, s, "[redacted]")
			changed = true
		}
	}
	if !changed {
		return err
	}
	return fmt.Errorf("%s", msg)
}

// checkServiceURL refuses to send the deploy key anywhere but https, except to
// a loopback host for local testing.
func checkServiceURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return usageErrorf("service URL %s is not a valid URL", redactURL(raw))
	}
	if u.User != nil {
		return usageErrorf("service URL %s must not contain credentials", redactURL(raw))
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if loopbackHost(u.Hostname()) {
			return nil
		}
	}
	return usageErrorf("service URL %s must use https (http is only allowed for localhost)", redactURL(raw))
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(invalid URL)"
	}
	u.User = nil
	u.RawQuery = ""
	return u.String()
}
