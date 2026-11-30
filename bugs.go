package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

func init() {
	bugsCmd.Flags().String("status", "", "Only this status: open, fixed, unidentified, or closed")
	bugsCmd.Flags().Int("page", 0, "One page only. 0 follows next_page until the list ends")
	shotCmd.Flags().String("out", "", "File to write")
	logCmd.Flags().String("out", "", "File to write")
	pullCmd.Flags().String("dir", ".", "Directory for the screenshot and the log")
	pullCmd.Flags().Bool("with-crash", false, "Also save the crash report linked to this bug report (dump, log, stack trace)")
	addDownloadFlags(pullCmd)
	_ = shotCmd.MarkFlagRequired("out")
	_ = logCmd.MarkFlagRequired("out")
	bugsCmd.AddCommand(shotCmd, logCmd, pullCmd)
	rootCmd.AddCommand(bugsCmd)
}

var bugsCmd = &cobra.Command{
	Use:   "bugs",
	Short: "List bug reports for the deploy key's game",
	Long: `List bug reports filed for the game this deploy key belongs to.

The key can read tickets, screenshots, and logs. It cannot change status.
Screenshots and logs are saved with the screenshot, log, and pull commands.`,
	Example: "  chauffeur bugs\n  chauffeur bugs --status open\n  chauffeur bugs pull bug_11111111-1111-4111-8111-111111111111 --dir ./bugs",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		status, _ := cmd.Flags().GetString("status")
		page, _ := cmd.Flags().GetInt("page")
		bugs, err := listBugTickets(c, status, page)
		if err != nil {
			return err
		}
		if jsonOutput {
			return emit(map[string]any{"ok": true, "bugs": bugs})
		}
		if len(bugs) == 0 {
			logln("No bug reports.")
			return nil
		}
		for _, row := range bugs {
			crash := ""
			if id := str(row["crash_id"]); id != "" {
				crash = "  crash=" + id
			}
			logf("%s  %s  %s%s\n", termSafe(str(row["uid"])), termSafe(str(row["status"])), termSafe(str(row["message"])), termSafe(crash))
		}
		return nil
	},
}

var shotCmd = &cobra.Command{
	Use:   "screenshot BUG_UID",
	Short: "Download a bug report's screenshot",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		out, _ := cmd.Flags().GetString("out")
		uid, err := canonicalBugUID(args[0])
		if err != nil {
			return err
		}
		return saveBugScreenshot(c, uid, out)
	},
}

var logCmd = &cobra.Command{
	Use:   "log BUG_UID",
	Short: "Download a bug report's full log",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		out, _ := cmd.Flags().GetString("out")
		uid, err := canonicalBugUID(args[0])
		if err != nil {
			return err
		}
		body, err := readBugLog(c, uid)
		if err != nil {
			return err
		}
		return writePrivateFile(out, body)
	},
}

var pullCmd = &cobra.Command{
	Use:   "pull BUG_UID",
	Short: "Save a bug report's screenshot and log",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		dir, _ := cmd.Flags().GetString("dir")
		withCrash, _ := cmd.Flags().GetBool("with-crash")
		maxSize, err := maxSizeFlag(cmd)
		if err != nil {
			return err
		}
		if err := pullBugFiles(c, dir, args[0]); err != nil {
			return err
		}
		if !withCrash {
			return nil
		}
		quiet, _ := cmd.Flags().GetBool("quiet")
		return pullBugCrash(c, dir, args[0], crashPullOpts{Dir: dir, MaxBytes: maxSize, Quiet: quiet})
	},
}

// pullBugCrash saves the crash report a bug report links to, if it has one.
func pullBugCrash(c *Client, dir, rawUID string, o crashPullOpts) error {
	uid, err := canonicalBugUID(rawUID)
	if err != nil {
		return err
	}
	bugs, err := listBugTickets(c, "", 0)
	if err != nil {
		return err
	}
	crashID := ""
	for _, b := range bugs {
		if str(b["uid"]) == uid {
			crashID = str(b["crash_id"])
		}
	}
	if crashID == "" {
		logln("This bug report has no linked crash report.")
		return nil
	}
	id, err := canonicalCrashID(crashID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	items, failed := pullCrashes(c, []string{id}, o)
	if err := writeCrashIndex(dir, items); err != nil {
		return err
	}
	return crashPullResult(dir, items, failed)
}

func canonicalBugUID(uid string) (string, error) {
	uid = strings.TrimSpace(uid)
	rest, ok := strings.CutPrefix(uid, "bug_")
	if !ok || !validUID(rest) {
		return "", usageErrorf("bug uid must look like bug_<uuid>")
	}
	return "bug_" + strings.TrimSpace(rest), nil
}

func fileInDir(dir, name string) (string, error) {
	if name != filepath.Base(name) {
		return "", usageErrorf("refusing to write outside %s", dir)
	}
	dest := filepath.Join(dir, name)
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absDir, absDest)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", usageErrorf("refusing to write outside %s", dir)
	}
	return dest, nil
}

func writePrivateFile(path string, body []byte) error {
	return writeFileNoFollow(path, body, 0o600)
}

func pullBugFiles(c *Client, dir, rawUID string) error {
	uid, err := canonicalBugUID(rawUID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	shot, err := fileInDir(dir, uid+"-screenshot")
	if err != nil {
		return err
	}
	logPath, err := fileInDir(dir, uid+"-log.txt")
	if err != nil {
		return err
	}
	resp, err := c.GetJSON("/tool/bugs/" + url.PathEscape(uid) + "/screenshot")
	if err == nil {
		if link := str(resp.Data["url"]); link != "" {
			if err := c.DownloadFile(link, shot); err != nil {
				return err
			}
		}
	} else if !missingBugFile(err) {
		return err
	}
	body, err := readBugLog(c, uid)
	if missingBugFile(err) || (err == nil && len(body) == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	return writePrivateFile(logPath, body)
}

func listBugTickets(c *Client, status string, onlyPage int) ([]map[string]any, error) {
	page := 1
	if onlyPage > 0 {
		page = onlyPage
	}
	var all []map[string]any
	for {
		q := url.Values{}
		q.Set("page", strconv.Itoa(page))
		if s := strings.ToLower(strings.TrimSpace(status)); s != "" {
			q.Set("status", s)
		}
		resp, err := c.GetJSON("/tool/bugs?" + q.Encode())
		if err != nil {
			return nil, err
		}
		rows, _ := resp.Data["bugs"].([]any)
		for _, row := range rows {
			if m, ok := row.(map[string]any); ok {
				all = append(all, m)
			}
		}
		if onlyPage > 0 {
			return all, nil
		}
		if _, ok := resp.Data["next_page"]; !ok {
			return all, nil
		}
		page++
		if page > 1000 {
			return nil, fmt.Errorf("stopped after 1000 pages of bug reports")
		}
	}
}

func saveBugScreenshot(c *Client, uid, dest string) error {
	uid, err := canonicalBugUID(uid)
	if err != nil {
		return err
	}
	resp, err := c.GetJSON("/tool/bugs/" + url.PathEscape(uid) + "/screenshot")
	if err != nil {
		return err
	}
	link := str(resp.Data["url"])
	if link == "" {
		return fmt.Errorf("screenshot link missing")
	}
	return c.DownloadFile(link, dest)
}

func readBugLog(c *Client, uid string) ([]byte, error) {
	uid, err := canonicalBugUID(uid)
	if err != nil {
		return nil, err
	}
	var buf strings.Builder
	offset := 0
	for {
		q := url.Values{}
		q.Set("offset", strconv.Itoa(offset))
		resp, err := c.GetJSON("/tool/bugs/" + url.PathEscape(uid) + "/log?" + q.Encode())
		if err != nil {
			return nil, err
		}
		buf.WriteString(str(resp.Data["text"]))
		next, ok := resp.Data["next_offset"]
		if !ok {
			return []byte(buf.String()), nil
		}
		n, err := strconv.Atoi(str(next))
		if err != nil || n <= offset {
			return []byte(buf.String()), nil
		}
		offset = n
	}
}

func missingBugFile(err error) bool {
	api, ok := err.(*apiError)
	return ok && (api.Status == 404 || api.Code == 4040)
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatInt(int64(t), 10)
	default:
		if v == nil {
			return ""
		}
		return fmt.Sprint(v)
	}
}
