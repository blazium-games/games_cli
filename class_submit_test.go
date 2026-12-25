package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const sampleReceipt = "10000000-0000-4000-8000-000000000006"

var sampleRevision = strings.Repeat("1a", 32)

func handinArgs(extra ...string) []string {
	return append([]string{"submit", "class_blue", "--project", "game_garden", "--milestone", "6", "--build", "build_first"}, extra...)
}

// Test the exact outbound request against an independent wire shape.
type submissionFixture struct {
	t              *testing.T
	status, calls  int
	reply, confirm string
	acceptLate     bool
}

func (f *submissionFixture) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls++
	if f.calls != 1 || req.Method != "POST" || req.URL.String() != defaultAPIURL+"/private/classes/class_blue/build-handins" ||
		req.Body == nil || req.GetBody != nil || req.Header.Get("Authorization") != "Bearer "+classFixtureUser ||
		req.Header.Get("Content-Type") != "application/json" || req.Header.Get("Cookie") != "" || req.Header.Get("X-Access-Token") != "" ||
		req.Header.Get("X-Secret-Key") != "" || req.Header.Get("X-Game-UID") != "" {
		f.t.Fatal("unexpected hand-in request or retry")
	}
	raw, err := io.ReadAll(req.Body)
	req.Body.Close()
	var input map[string]any
	if err != nil || json.Unmarshal(raw, &input) != nil || len(input) != 5 || input["project"] != "game_garden" ||
		input["build"] != "build_first" || input["milestone"] != float64(6) || input["confirm"] != f.confirm || input["accept_late"] != f.acceptLate {
		f.t.Fatal("unexpected hand-in selection")
	}
	if f.status == 0 {
		return nil, errors.New("hidden-value " + classFixtureUser)
	}
	h := http.Header{}
	if f.status == 307 || f.status == 302 {
		h.Set("Location", defaultAPIURL+"/private/classes/class_blue/build-handins")
	}
	return &http.Response{StatusCode: f.status, Header: h, Body: io.NopCloser(strings.NewReader(f.reply)), Request: req}, nil
}

func buildReviewFixture() map[string]any {
	return map[string]any{
		"class_uid": "class_blue", "project": "game_garden", "milestone": 6, "build": "build_first",
		"version": "1.0.0", "channel": "dev", "os": "windows", "arch": "x86_64",
		"files":    []any{map[string]string{"uid": "file_first", "filename": "hidden-value@example.invalid.zip", "checksum": strings.Repeat("b2", 32)}},
		"deadline": "2026-05-11T00:00:00Z", "late": false, "allow_late": true, "revision": sampleRevision, "replacing": false,
	}
}

func buildReceiptFixture() map[string]any {
	return map[string]any{"receipt": sampleReceipt, "submitted_at": "2026-05-10T18:15:09Z", "pending": false, "late": false}
}

func TestClassSubmitReviewAndExplicitConfirmation(t *testing.T) {
	for _, late := range []bool{false, true} {
		review, receipt := buildReviewFixture(), buildReceiptFixture()
		review["late"], receipt["late"], review["replacing"] = late, late, late
		if late {
			receipt["submitted_at"] = "2026-05-11T12:00:00Z"
		} else {
			review["deadline"] = nil
		}
		for _, asJSON := range []bool{false, true} {
			args := handinArgs()
			if asJSON {
				args = append(args, "--json")
			}
			first := &submissionFixture{t: t, status: 200, reply: classFixtureJSON(review)}
			text, code := runClassFixture(t, first, nil, args...)
			if code != exitOK || first.calls != 1 || !strings.Contains(text, sampleRevision) || strings.Contains(text, sampleReceipt) ||
				!strings.Contains(text, handinNotice) || !strings.Contains(text, strings.Repeat("b2", 32)) {
				t.Fatal("missing review evidence")
			}
			if asJSON {
				var result map[string]any
				if json.Unmarshal([]byte(text), &result) != nil || result["ok"] != true || result["submitted"] != false ||
					result["project"] != "game_garden" || result["late"] != late || result["replacing"] != late || result["receipt"] != nil {
					t.Fatal("unexpected review JSON")
				}
			} else if !strings.Contains(text, "Nothing was submitted") || strings.Contains(text, "--accept-late") != late ||
				strings.Contains(text, "existing hand-in") != late || strings.Contains(text, "No deadline.") == late {
				t.Fatal("missing review instructions")
			}
			args = append(args, "--confirm", sampleRevision)
			if late {
				args = append(args, "--accept-late")
			}
			second := &submissionFixture{t: t, status: 200, reply: classFixtureJSON(receipt), confirm: sampleRevision, acceptLate: late}
			text, code = runClassFixture(t, second, nil, args...)
			if code != exitOK || second.calls != 1 || !strings.Contains(text, sampleReceipt) || strings.Contains(text, sampleRevision) {
				t.Fatal("expected one private receipt")
			}
			if asJSON {
				var result map[string]any
				if json.Unmarshal([]byte(text), &result) != nil || result["ok"] != true || result["submitted"] != true || result["late"] != late ||
					result["pending"] != false || result["receipt"] != sampleReceipt {
					t.Fatal("invalid receipt JSON")
				}
			} else if !strings.Contains(text, "Hand-in recorded") || strings.Contains(text, "Late") != late {
				t.Fatal("missing timing guidance")
			}
		}
	}
}

func TestClassSubmitNoSendOnUsageOrAuthErrors(t *testing.T) {
	f := &submissionFixture{t: t}
	cases := [][]string{
		handinArgs()[:7], handinArgs("--game", "hidden-value"), handinArgs("--url", "https://example.invalid"),
		handinArgs("--secret-stdin"), handinArgs("--project", "wrong"), handinArgs("--build", "other"),
		handinArgs("--milestone", "7"), handinArgs("--accept-late"), handinArgs("--confirm", ""),
		handinArgs("--confirm", strings.ToUpper(sampleRevision)), handinArgs("--confirm", sampleRevision, "--confirm", sampleRevision),
		handinArgs("--confirm", sampleRevision, "--accept-late=false"), handinArgs("--confirm", sampleRevision, "--accept-late", "--accept-late"),
	}
	for _, field := range []int{1, 3, 5, 7} {
		args := handinArgs()
		args[field] = "../hidden-value"
		cases = append(cases, args)
	}
	for _, value := range []string{"0", "01", "-1", "1.0", "9007199254740992", "9223372036854775808"} {
		args := handinArgs()
		args[5] = value
		cases = append(cases, args)
	}
	for i, args := range cases {
		if _, code := runClassFixture(t, f, nil, append(args, "--json")...); code != exitUsage || f.calls != 0 {
			t.Fatal("bad selection contacted the service", i)
		}
	}
	for _, env := range []map[string]string{
		{"BLAZIUM_USER_TOKEN": ""}, {"BLAZIUM_USER_TOKEN": "upl_hidden-value"}, {"BLAZIUM_ACCESS_TOKEN": "hidden-value"},
		{"BLAZIUM_SECRET_KEY": "hidden-value"}, {"BLAZIUM_BEARER_TOKEN": "hidden-value"}, {"BLAZIUM_GAME_UID": "hidden-value"},
		{"BLAZIUM_API_URL": "https://example.invalid"}, {"BLAZIUM_UPLOAD_URL": "https://example.invalid"},
	} {
		out, code := runClassFixture(t, f, env, handinArgs("--confirm", sampleRevision)...)
		if code != exitUsage || f.calls != 0 || !strings.Contains(out, "student") || strings.Contains(out, "teacher") {
			t.Fatal("unsafe session selection")
		}
	}
}

func TestClassSubmitValidatesWholeReview(t *testing.T) {
	reject := func(data map[string]any) {
		t.Helper()
		f := &submissionFixture{t: t, status: 200, reply: classFixtureJSON(data)}
		out, code := runClassFixture(t, f, nil, handinArgs("--json")...)
		if code != exitAPI || f.calls != 1 || strings.Contains(out, sampleRevision) || strings.Contains(out, sampleReceipt) {
			t.Fatal("invalid selection enabled confirmation")
		}
	}
	for key := range buildReviewFixture() {
		r := buildReviewFixture()
		delete(r, key)
		reject(r)
	}
	for key, v := range map[string]any{
		"class_uid": "other", "project": "other", "build": "other", "milestone": 8, "version": "invalid version",
		"channel": "stable", "arch": "wasm32", "os": "web", "revision": "invalid", "deadline": "invalid",
		"allow_late": nil, "late": nil, "replacing": nil, "members": "hidden-value", "files": []any{},
	} {
		r := buildReviewFixture()
		r[key] = v
		reject(r)
	}
	r := buildReviewFixture()
	r["late"] = true
	r["allow_late"] = false
	reject(r)
	r["allow_late"] = true
	r["deadline"] = nil
	reject(r)
	for key, v := range map[string]string{"uid": "a/b", "filename": "hidden-value\n", "checksum": "short"} {
		r := buildReviewFixture()
		r["files"].([]any)[0].(map[string]string)[key] = v
		reject(r)
	}
	r = buildReviewFixture()
	files := r["files"].([]any)
	r["files"] = append(files, files[0])
	reject(r)
	files = nil
	for i := 0; i <= 1000; i++ {
		files = append(files, map[string]string{"uid": fmt.Sprintf("file_%d", i), "filename": fmt.Sprintf("file_%d.zip", i), "checksum": strings.Repeat("b", 64)})
	}
	r["files"] = files
	reject(r)
	r["files"] = files[:1000]
	other := files[1].(map[string]string)
	other["filename"] = "file_0.zip"
	reject(r)
	other["filename"] = "file_1.zip"
	other["uid"] = "file_0"
	reject(r)
	other["uid"] = "file_1"
	f := &submissionFixture{t: t, status: 200, reply: classFixtureJSON(r)}
	if _, code := runClassFixture(t, f, nil, handinArgs("--json")...); code != exitOK {
		t.Fatal("valid maximum rejected")
	}
	reject(buildReceiptFixture())
}

func TestClassSubmitNeverInventsReceipt(t *testing.T) {
	reject := func(body string) {
		t.Helper()
		f := &submissionFixture{t: t, confirm: sampleRevision, status: 200, reply: body}
		out, code := runClassFixture(t, f, nil, handinArgs("--confirm", sampleRevision, "--json")...)
		if code != exitAPI || f.calls != 1 || strings.Contains(out, sampleReceipt) || !strings.Contains(out, handinUncertain) {
			t.Fatal("receipt accepted or ambiguous result misreported")
		}
	}
	for key := range buildReceiptFixture() {
		receipt := buildReceiptFixture()
		delete(receipt, key)
		reject(classFixtureJSON(receipt))
	}
	for key, v := range map[string]any{"receipt": "bad", "submitted_at": "unreadable", "pending": true, "late": true, "extra": "hidden-value"} {
		receipt := buildReceiptFixture()
		receipt[key] = v
		reject(classFixtureJSON(receipt))
	}
	body := classFixtureJSON(buildReceiptFixture())
	for _, bad := range []string{body + "{}", strings.Replace(body, `"success":true`, `"success":false,"success":true`, 1),
		strings.Replace(body, `"pending":false`, `"pending":true,"pending":false`, 1),
		strings.Replace(body, `"late":false`, `"late":null`, 1), strings.Replace(body, `"late"`, `"Late"`, 1),
		classFixtureJSON(buildReviewFixture()), strings.Repeat(" ", 1<<20) + body} {
		reject(bad)
	}
}

func TestClassSubmitStaleOrAmbiguousDoesNotRetry(t *testing.T) {
	for _, status := range []int{0, 302, 307, 400, 401, 403, 404, 409, 500, 503} {
		f := &submissionFixture{t: t, status: status, confirm: sampleRevision, reply: classFixtureJSON(map[string]any{"message": "hidden-value", "receipt": sampleReceipt})}
		out, code := runClassFixture(t, f, nil, handinArgs("--confirm", sampleRevision, "--json")...)
		want := exitAPI
		if status == 0 {
			want = exitNetwork
		}
		if f.calls != 1 || code != want || strings.Contains(out, sampleReceipt) || strings.Contains(out, sampleRevision) {
			t.Fatal("unexpected post or receipt", status)
		}
		if (status == 0 || status >= 500 || status == 302 || status == 307) && !strings.Contains(out, handinUncertain) {
			t.Fatal("ambiguous submission needs recovery guidance")
		}
		if status == 404 && !strings.Contains(out, "Nothing was submitted. Hand-ins are not open yet") {
			t.Fatal("a closed hand-in must say that nothing was submitted")
		}
		if status == 409 && !strings.Contains(out, "Review the build again") {
			t.Fatal("missing stale guidance")
		}
	}
}
