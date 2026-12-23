package main

import (
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

var submitCmd = &cobra.Command{
	Use:     "submit --game PROJECT --class CLASS --milestone NUMBER [--build-id ID]",
	Short:   "Hand in a version of your class project",
	Long:    "Submit the exact uploaded build, page and optional notes using your personal upload login. A pending scan does not change the recorded submission time. This does not replace your university's submission system unless your course says so.",
	Example: "  chauffeur submit --game north --class class-id --milestone 2 --build-id build-id --note-file work.txt",
	Args:    cobra.NoArgs,
	RunE:    runSubmit,
}

func init() {
	f := submitCmd.Flags()
	f.String("class", "", "Class ID shown on the Hand-ins page")
	f.Uint("milestone", 0, "Milestone number shown on the Hand-ins page")
	f.String("build-id", "", "Exact build_id from the upload")
	f.String("note-file", "", "UTF-8 written note, up to 5,000 characters")
	f.String("authorship", "", "Personal declaration for this hand-in (human, human_agent or agent_heavy)")
	f.StringSlice("ai-uses", nil, "Comma-separated uses (art, audio, code, text, voice, runtime)")
	f.String("ai-note-file", "", "UTF-8 description of AI use, up to 500 characters")
}

func handinText(path string, limit int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", usageErrorf("cannot open the note file")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, int64(4*limit+1)))
	if err != nil || !utf8.Valid(raw) || utf8.RuneCount(raw) > limit || strings.ContainsRune(string(raw), 0) {
		return "", usageErrorf("provide UTF-8 plain text with at most %d characters", limit)
	}
	return strings.TrimSpace(string(raw)), nil
}

func submissionFields(cmd *cobra.Command) (map[string]any, error) {
	f := cmd.Flags()
	class, _ := f.GetString("class")
	milestone, _ := f.GetUint("milestone")
	build, _ := f.GetString("build-id")
	if strings.TrimSpace(class) == "" || len(class) > 64 || milestone == 0 || len(build) > 64 {
		return nil, usageErrorf("provide --class and --milestone from the project's Hand-ins page")
	}
	body := map[string]any{"class": class, "milestone": milestone, "build_id": build}
	if f.Changed("authorship") {
		body["authorship"], _ = f.GetString("authorship")
	}
	if f.Changed("ai-uses") {
		body["ai_uses"], _ = f.GetStringSlice("ai-uses")
	}
	for _, field := range []struct {
		flag, key string
		max       int
	}{{"note-file", "note", 5000}, {"ai-note-file", "ai_use_note", 500}} {
		if f.Changed(field.flag) {
			path, _ := f.GetString(field.flag)
			text, err := handinText(path, field.max)
			if err != nil {
				return nil, err
			}
			body[field.key] = text
		}
	}
	return body, nil
}

func submitHandin(c *Client, body map[string]any) (map[string]any, error) {
	if c == nil || c.bearerToken != "" || !strings.HasPrefix(c.accessToken, "upl_") || c.secretKey == "" {
		return nil, usageErrorf("run chauffeur login --game PROJECT and use your personal upload login")
	}
	res, err := c.PostJSON("/tool/submit", body)
	if err != nil {
		return nil, err
	}
	id, _ := res.Data["handin"].(string)
	at, _ := res.Data["submitted_at"].(string)
	if id == "" || at == "" {
		return nil, usageErrorf("missing submission receipt. Check Hand-ins before trying again")
	}
	return map[string]any{"ok": true, "handin": id, "submitted_at": at, "late": res.Data["late"], "build_id": res.Data["build_id"]}, nil
}

func runSubmit(cmd *cobra.Command, args []string) error {
	if _, err := loginGameFlag(cmd); err != nil {
		return err
	}
	body, err := submissionFields(cmd)
	if err != nil {
		return err
	}
	client, err := uploadClient(cmd)
	if err != nil {
		return err
	}
	result, err := submitHandin(client, body)
	if err != nil {
		return err
	}
	if jsonOutput {
		return emit(result)
	}
	logf("Hand-in %v recorded at %v (late: %v). Check the Hand-ins page for scan results.\n", result["handin"], result["submitted_at"], result["late"])
	return nil
}
