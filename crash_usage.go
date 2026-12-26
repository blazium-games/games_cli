package main

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

var crashUsageCmd = &cobra.Command{
	Example: "  chauffeur crashes usage\n  chauffeur crashes usage --json",
	Use:     "usage",
	Short:   "Check daily crash and file limits and see why reports were refused",
	Long:    "Read daily allowances by sender and the last 30 days of stored and refused reports. The JSON result also includes daily counts.\n\n" + crashAuthNote,
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		resp, err := c.GetJSON("/tool/crash-usage")
		if err != nil {
			return friendlyCrashError(err)
		}
		limits, ok := resp.Data["limits"].([]any)
		if !ok || len(limits) == 0 {
			return fmt.Errorf("the service did not return crash limits")
		}
		if jsonOutput {
			resp.Data["ok"] = true
			return emit(resp.Data)
		}
		logf("Last 30 days: %s reports stored, %s refused.\n", str(resp.Data["stored"]), str(resp.Data["refused"]))
		for _, row := range limits {
			m, ok := row.(map[string]any)
			if !ok {
				continue
			}
			logf("%s %s: %s of %s used, %s left", str(m["sender"]), str(m["what"]), str(m["used"]), str(m["limit"]), str(m["left"]))
			if at := str(m["room_at"]); at != "" {
				logf(" (room at %s)", at)
			}
			logln()
		}
		reasons, _ := resp.Data["reasons"].([]any)
		for _, row := range reasons {
			m, ok := row.(map[string]any)
			if !ok {
				continue
			}
			logf("%s × %s: %s %s\n", str(m["count"]), str(m["reason"]), str(m["message"]), str(m["fix"]))
		}
		return nil
	},
}

func crashGroupPath(cmd *cobra.Command) (string, error) {
	q := url.Values{}
	sortBy, _ := cmd.Flags().GetString("sort")
	switch sortBy {
	case "last_seen":
	case "first_seen", "count", "installs":
		q.Set("sort", sortBy)
	default:
		return "", usageErrorf("--sort must be last_seen, first_seen, count or installs")
	}
	status, _ := cmd.Flags().GetString("status")
	switch status {
	case "":
	case "open", "regressed", "fixed", "ignored":
		q.Set("status", status)
	default:
		return "", usageErrorf("--status must be open, regressed, fixed or ignored")
	}
	page, _ := cmd.Flags().GetInt("page")
	if page < 1 || page > 9999 {
		return "", usageErrorf("--page must be between 1 and 9999")
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	for flag, name := range map[string]string{"search": "q", "build-id": "build_id"} {
		if value, _ := cmd.Flags().GetString(flag); strings.TrimSpace(value) != "" {
			q.Set(name, strings.TrimSpace(value))
		}
	}
	if len(q) == 0 {
		return "/tool/crash-groups", nil
	}
	return "/tool/crash-groups?" + q.Encode(), nil
}

func init() {
	crashesCmd.AddCommand(crashUsageCmd)
	crashGroupsCmd.Flags().String("sort", "last_seen", "Order by last_seen, first_seen, count or installs")
	crashGroupsCmd.Flags().String("status", "", "Only open, regressed, fixed or ignored problems")
	crashGroupsCmd.Flags().String("search", "", "Only groups with this text in the title or the top lines of the stack")
	crashGroupsCmd.Flags().String("build-id", "", "Only groups with reports of this build")
	crashGroupsCmd.Flags().Int("page", 1, "Page of results, starting at 1")
}
