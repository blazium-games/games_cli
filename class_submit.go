package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

const (
	studentClassHelp = "Use your existing student account session in BLAZIUM_USER_TOKEN. Omit project credentials, game selectors and custom service URLs."
	handinNotice     = "Assigned staff can review this work. The school keeps each version with no end date, also after you delete your account. To have one deleted, ask your school. Handing in locks this build. Use a new build for later uploads. Follow your course rules and keep using your university’s submission system unless instructed otherwise."
	handinUncertain  = "The hand-in result is unknown. Check the submission status with course staff before trying again."
)

var (
	handinDigest          = regexp.MustCompile("^[0-9a-f]{64}$")
	handinReceiptID       = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")
	handinVersion         = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,31}$")
	nativeHandinPlatforms = map[string][]string{
		"windows": {"x86_64", "x86", "arm64"},
		"macos":   {"x86_64", "arm64", "universal"},
		"linux":   {"x86_64", "x86", "arm64", "arm32", "arm"},
		"android": {"arm64", "arm32", "x86_64", "x86"},
		"ios":     {"arm64"},
	}
)

type handinRequest struct {
	Project    string `json:"project"`
	Milestone  uint64 `json:"milestone"`
	Build      string `json:"build"`
	Confirm    string `json:"confirm"`
	AcceptLate bool   `json:"accept_late"`
}

// A missing flag value can consume the next flag literally, such as
// --build --json. Never turn that into a build selection.
func handinSelector(value string) bool {
	return !strings.HasPrefix(value, "-") && classIdentifier.MatchString(value)
}

func newClassSubmit(transport http.RoundTripper) *cobra.Command {
	// Arrays let us reject repeated selectors instead of silently taking the last.
	var projects, milestones, builds, revisions []string
	var late []bool
	cmd := &cobra.Command{
		Use:     "submit <class_uid> --project <uid> --milestone <id> --build <uid>",
		Short:   "Review a build and confirm a student hand-in",
		Long:    "Review one build-only milestone. The first command only shows the exact selection. To hand it in, repeat that command with --confirm and the review revision. Add --accept-late only for a permitted late hand-in.\n\n" + handinNotice + "\n\n" + studentClassHelp,
		Example: "  chauffeur class submit class_blue --project game_garden --milestone 6 --build build_first",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 || len(projects) != 1 || len(builds) != 1 || len(milestones) != 1 ||
				!handinSelector(args[0]) || !handinSelector(projects[0]) || !handinSelector(builds[0]) {
				return usageErrorf("Choose one class, project, milestone and build. Nothing was submitted. See chauffeur class submit --help")
			}
			id, err := strconv.ParseUint(milestones[0], 10, 63)
			if err != nil || id == 0 || id > 1<<53-1 || strconv.FormatUint(id, 10) != milestones[0] {
				return usageErrorf("Choose a positive milestone number. Nothing was submitted.")
			}
			selection := handinRequest{Project: projects[0], Build: builds[0], Milestone: id}
			if len(revisions) > 0 {
				if len(revisions) != 1 || !handinDigest.MatchString(revisions[0]) {
					return usageErrorf("Use one revision from the build review. Nothing was submitted.")
				}
				selection.Confirm = revisions[0]
			}
			if len(late) > 0 {
				if selection.Confirm == "" || len(late) != 1 || !late[0] {
					return usageErrorf("Use --accept-late only with a late review and --confirm. Nothing was submitted.")
				}
				selection.AcceptLate = true
			}
			client, err := classAccountClient(cmd, transport, studentClassHelp)
			if err != nil {
				return err
			}
			return selection.send(cmd, client, args[0])
		},
	}
	cmd.SetUsageTemplate(`Usage:
  {{.UseLine}}

Example:
{{.Example}}

Flags:
      --project uid    Assigned team project
      --milestone id   Positive milestone number
      --build uid      Exact uploaded test build
      --confirm hash   Accept the reviewed selection and retention notice
      --accept-late    Acknowledge a late submission
      --json           Print one JSON object
  -h, --help           Print command help
`)
	cmd.SetFlagErrorFunc(func(*cobra.Command, error) error {
		return usageErrorf("Check the options with chauffeur class submit --help. Nothing was submitted.")
	})
	f := cmd.Flags()
	f.StringArrayVar(&projects, "project", nil, "Assigned team project ID")
	f.StringArrayVar(&milestones, "milestone", nil, "Positive milestone number")
	f.StringArrayVar(&builds, "build", nil, "Exact uploaded test build ID")
	f.StringArrayVar(&revisions, "confirm", nil, "Accept the reviewed selection and retention notice using the review revision")
	f.BoolSliceVar(&late, "accept-late", nil, "Acknowledge a late submission")
	f.Lookup("accept-late").NoOptDefVal = "true"
	return cmd
}

func (s handinRequest) send(cmd *cobra.Command, client *Client, class string) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return usageErrorf("Invalid hand-in selection. Nothing was submitted.")
	}
	endpoint := defaultAPIURL + "/private/classes/" + class + "/build-handins"
	req, err := client.newRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return usageErrorf("Invalid hand-in request. Nothing was submitted.")
	}
	req.Header.Set("Content-Type", "application/json")
	// Confirmation is never replayable. Do not repeat after a lost response.
	req.GetBody = nil
	resp, err := client.httpClient.Do(req.WithContext(cmd.Context()))
	if err != nil {
		return s.failure(0)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return s.failure(resp.StatusCode)
	}
	const max = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return s.failure(0)
	}
	var success bool
	var data json.RawMessage
	if len(body) > max || !utf8.Valid(body) || !handinFields(body, map[string]any{"success": &success, "data": &data}) || !success {
		return s.failure(502)
	}
	if s.Confirm == "" {
		return s.review(class, data)
	}
	return s.receipt(data)
}

func (s handinRequest) failure(status int) error {
	msg := "Could not review this build. Check the selection and try again."
	if s.Confirm != "" {
		msg = handinUncertain
	}
	switch status {
	case 0:
		return &networkError{err: errors.New(msg)}
	case 400, 409, 422:
		msg = "Check your selection and deadline. Review the build again without --confirm or --accept-late."
	case 401, 403:
		msg = "Check your student account session and current class assignment."
	case 429:
		msg = "Too many hand-in requests. Wait before reviewing the build again."
	case 404, 405:
		msg = "Nothing was submitted. Hand-ins are not open yet, or one of the selected IDs is not yours. Follow your course instructions."
	}
	return &apiError{Status: status, Message: msg}
}

// Mandatory, case-sensitive, non-repeated fields. A missing or null boolean
// cannot establish whether a submission is late, pending or already recorded.
func handinFields(raw []byte, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		dest := fields[name]
		if err != nil || !ok || dest == nil {
			return false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil || name != "deadline" && string(value) == "null" || json.Unmarshal(value, dest) != nil {
			return false
		}
		delete(fields, name)
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') || len(fields) != 0 {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

type handinFile struct {
	UID      string `json:"uid"`
	Checksum string `json:"checksum"`
}

func (s handinRequest) review(class string, raw []byte) error {
	var echo handinRequest
	var uid, version, channel, platform, arch, revision string
	var files []json.RawMessage
	var deadline *time.Time
	var late, allowLate, replacing bool
	if !handinFields(raw, map[string]any{
		"class_uid": &uid, "project": &echo.Project, "milestone": &echo.Milestone, "build": &echo.Build,
		"version": &version, "channel": &channel, "os": &platform, "arch": &arch, "files": &files,
		"deadline": &deadline, "late": &late, "allow_late": &allowLate, "revision": &revision, "replacing": &replacing,
	}) || uid != class || echo != s || !handinVersion.MatchString(version) || (channel != "dev" && channel != "beta") ||
		!slices.Contains(nativeHandinPlatforms[platform], arch) || !handinDigest.MatchString(revision) ||
		len(files) == 0 || len(files) > 1000 || deadline != nil && deadline.IsZero() || late && deadline == nil {
		return s.failure(502)
	}
	if late && !allowLate {
		return &apiError{Status: 409, Message: "This milestone is closed. Ask your teacher about an extension."}
	}
	// File names are free text. Identify the exact contents by ID and digest.
	seen := map[string]bool{}
	names := map[string]bool{}
	verified := make([]handinFile, len(files))
	for i, entry := range files {
		f := &verified[i]
		var name string
		if !handinFields(entry, map[string]any{"uid": &f.UID, "filename": &name, "checksum": &f.Checksum}) ||
			!classIdentifier.MatchString(f.UID) || seen[f.UID] || !handinDigest.MatchString(f.Checksum) ||
			names[name] || name == "" || name == "." || strings.Contains(name, "..") || strings.TrimSpace(name) != name ||
			strings.ContainsAny(name, "/%?#\\") || termSafe(name) != name {
			return s.failure(502)
		}
		seen[f.UID], names[name] = true, true
	}
	if jsonOutput {
		return emit(map[string]any{"ok": true, "submitted": false, "class_uid": uid, "project": s.Project,
			"milestone": s.Milestone, "build": s.Build, "version": version, "channel": channel, "os": platform,
			"arch": arch, "files": verified, "deadline": deadline, "late": late, "allow_late": allowLate,
			"revision": revision, "replacing": replacing, "notice": handinNotice})
	}
	logln("Review only. Nothing was submitted.")
	logf("Class %s   |   Project %s   |   Milestone %d\n", class, s.Project, s.Milestone)
	logf("Build %s   |   %s   |   %s   |   %s / %s\n", s.Build, version, channel, platform, arch)
	if deadline == nil {
		logln("No deadline.")
	} else {
		logf("Deadline (UTC)  %s\n", deadline.UTC().Format(time.RFC3339Nano))
	}
	if replacing {
		logln("This will be a new version of an existing hand-in.")
	}
	for _, f := range verified {
		logf("File %s\n  SHA-256  %s\n", f.UID, f.Checksum)
	}
	logln(handinNotice)
	suffix := ""
	if late {
		logln("This hand-in will be marked late.")
		suffix = " --accept-late"
	}
	logln("To accept, repeat the same selection with these options")
	logf("--confirm %s%s\n", revision, suffix)
	return nil
}

func (s handinRequest) receipt(raw []byte) error {
	var receipt string
	var at time.Time
	var late, pending bool
	if !handinFields(raw, map[string]any{"receipt": &receipt, "submitted_at": &at, "late": &late, "pending": &pending}) ||
		!handinReceiptID.MatchString(receipt) || at.IsZero() || late != s.AcceptLate || pending {
		return s.failure(502)
	}
	if jsonOutput {
		return emit(map[string]any{"ok": true, "submitted": true, "receipt": receipt, "submitted_at": at, "late": late, "pending": false})
	}
	timing := "On time"
	if late {
		timing = "Late"
	}
	logf("Hand-in recorded   |   %s   |   %s\n", at.UTC().Format(time.RFC3339Nano), timing)
	logf("Keep this receipt private   %s\n", receipt)
	return nil
}
