package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var (
	exportUIDRe            = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)
	analyticsExportPollGap = 2 * time.Second
)

type rawExportOpts struct {
	raw      bool
	format   string
	event    string
	buildID  string
	origin   string
	jobUID   string
	listOnly bool
	wait     bool
	timeout  time.Duration
}

func (o *rawExportOpts) flags(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&o.raw, "raw", false, "Export PII-scrubbed raw analytics events as an async archive job")
	cmd.Flags().StringVar(&o.format, "format", "", "Raw event export format: jsonl.gz or parquet")
	cmd.Flags().StringVar(&o.event, "event", "", "Optional raw export event name filter")
	cmd.Flags().StringVar(&o.buildID, "build", "", "Optional raw export build ID filter")
	cmd.Flags().StringVar(&o.origin, "origin", "", "Optional raw export origin filter (players, all, player, tester, developer, test, server)")
	cmd.Flags().StringVar(&o.jobUID, "job", "", "Check status (or download) an existing raw export job UID")
	cmd.Flags().BoolVar(&o.listOnly, "list", false, "List recent raw export jobs and plan-history warnings")
	cmd.Flags().BoolVar(&o.wait, "wait", false, "Wait until the raw export job finishes")
	cmd.Flags().DurationVar(&o.timeout, "timeout", 10*time.Minute, "Maximum time to wait for raw export completion")
}

func (o *rawExportOpts) active(cmd *cobra.Command, outPath string) bool {
	if o.raw || o.listOnly || o.wait || o.jobUID != "" || o.format != "" || o.event != "" || o.buildID != "" || o.origin != "" {
		return true
	}
	if cmd.Flags().Changed("timeout") {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(outPath))
	return strings.HasSuffix(low, ".jsonl.gz") || strings.HasSuffix(low, ".parquet")
}

func (o *rawExportOpts) run(cmd *cobra.Command, fromDate, toDate, outPath string) error {
	scope := analyticsWriteScope
	if o.listOnly || o.jobUID != "" {
		scope = analyticsReadScope
	}
	client, game, err := accountClient(cmd, "analytics export", scope)
	if err != nil {
		return err
	}
	base := gameSettingsPath(game, "analytics/exports")

	if o.listOnly {
		resp, err := client.GetJSON(base)
		if err != nil {
			return signInHint(err, "analytics export", scope)
		}
		return printAnalyticsExportList(cmd, resp.Data)
	}

	if o.jobUID != "" {
		if !exportUIDRe.MatchString(o.jobUID) {
			return usageErrorf("--job must be a valid export UID")
		}
		return waitAndOutputAnalyticsExport(cmd, client, game, base+"/"+url.PathEscape(o.jobUID), o.wait || outPath != "", outPath, o.timeout)
	}

	format := strings.ToLower(strings.TrimSpace(o.format))
	if format == "" {
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(outPath)), ".parquet") {
			format = "parquet"
		} else {
			format = "jsonl.gz"
		}
	}
	if format != "jsonl.gz" && format != "parquet" {
		return usageErrorf("--format must be jsonl.gz or parquet")
	}

	reqBody := map[string]any{"format": format}
	if v := strings.TrimSpace(fromDate); v != "" {
		reqBody["from"] = v
	}
	if v := strings.TrimSpace(toDate); v != "" {
		reqBody["to"] = v
	}
	if v := strings.TrimSpace(o.event); v != "" {
		reqBody["event"] = v
	}
	if v := strings.TrimSpace(o.buildID); v != "" {
		reqBody["build_id"] = v
	}
	if v := strings.TrimSpace(o.origin); v != "" {
		reqBody["origin"] = v
	}

	resp, err := client.PostJSON(base, reqBody)
	if err != nil {
		return signInHint(err, "analytics export", scope)
	}
	job := resp.Data
	if job == nil {
		return fmt.Errorf("unexpected empty response from server")
	}
	uid, _ := job["uid"].(string)
	if !o.wait && outPath == "" {
		return printAnalyticsExportJob(cmd, job)
	}
	if uid == "" {
		return fmt.Errorf("server did not return an export job UID")
	}
	return waitAndOutputAnalyticsExport(cmd, client, game, base+"/"+url.PathEscape(uid), true, outPath, o.timeout)
}

func resolveExportDownloadURL(baseURL, raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://") {
		return raw
	}
	root := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	root = strings.TrimSuffix(root, "/api/v1")
	if strings.HasPrefix(raw, "/") {
		return root + raw
	}
	return root + "/" + raw
}

func waitAndOutputAnalyticsExport(cmd *cobra.Command, client *Client, game, path string, wait bool, outPath string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		resp, err := client.GetJSON(path)
		if err != nil {
			return signInHint(err, "analytics export", "mcp:analytics.read")
		}
		job := resp.Data
		if job == nil {
			return fmt.Errorf("unexpected empty export status response")
		}
		status, _ := job["status"].(string)
		switch status {
		case "done":
			if outPath != "" {
				dl, _ := job["download_url"].(string)
				if dl == "" {
					return fmt.Errorf("export %v finished without a download_url", job["uid"])
				}
				target := resolveExportDownloadURL(client.baseURL, dl)
				// The service names the size, and an export can be far larger than other downloads.
				size, _ := job["byte_size"].(float64)
				if err := client.downloadFile(target, outPath, int64(size)); err != nil {
					return err
				}
				job["saved_to"] = outPath
			}
			return printAnalyticsExportJob(cmd, job)
		case "failed":
			msg, _ := job["error"].(string)
			if msg == "" {
				msg = "export job failed"
			}
			return fmt.Errorf("export %v failed: %s", job["uid"], msg)
		case "expired":
			return fmt.Errorf("export %v has expired", job["uid"])
		}
		if !wait {
			return printAnalyticsExportJob(cmd, job)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for export %v (status: %s)", job["uid"], status)
		}
		time.Sleep(analyticsExportPollGap)
	}
}

func printAnalyticsExportJob(cmd *cobra.Command, job map[string]any) error {
	if jsonOutput {
		return emit(job)
	}
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "Export %s  status=%s  format=%s  rows=%s  bytes=%s\n",
		termText(fmt.Sprint(job["uid"])), termText(fmt.Sprint(job["status"])), termText(fmt.Sprint(job["format"])), num(job["row_count"]), num(job["byte_size"]))
	if saved, ok := job["saved_to"].(string); ok && saved != "" {
		_, _ = fmt.Fprintf(out, "Saved to: %s\n", termText(saved))
	} else if dl, ok := job["download_url"].(string); ok && dl != "" {
		_, _ = fmt.Fprintf(out, "Download URL (expires %s): %s\n", termText(fmt.Sprint(job["download_expires_at"])), termText(dl))
	}
	if warn, ok := job["history_warning"].(map[string]any); ok {
		if soon, _ := warn["expiring_soon"].(bool); soon {
			_, _ = fmt.Fprintf(out, "Warning: %s\n", termText(fmt.Sprint(warn["message"])))
		}
	}
	if limited, _ := job["limited_by_plan"].(bool); limited {
		_, _ = fmt.Fprintf(out, "Note: Dates were clamped to your plan's history (first allowed day: %s).\n", termText(fmt.Sprint(job["first_allowed_day"])))
	}
	return nil
}

func printAnalyticsExportList(cmd *cobra.Command, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	if jsonOutput {
		return emit(data)
	}
	out := cmd.OutOrStdout()
	if warn, ok := data["history_warning"].(map[string]any); ok {
		if soon, _ := warn["expiring_soon"].(bool); soon {
			_, _ = fmt.Fprintf(out, "Warning: %s\n", termText(fmt.Sprint(warn["message"])))
		}
	}
	list, _ := data["exports"].([]any)
	if len(list) == 0 {
		_, _ = fmt.Fprintln(out, "No raw analytics exports yet.")
		return nil
	}
	for _, item := range list {
		j, _ := item.(map[string]any)
		_, _ = fmt.Fprintf(out, "%-38s %-9s %-9s rows=%-8s bytes=%s\n",
			termText(fmt.Sprint(j["uid"])), termText(fmt.Sprint(j["status"])), termText(fmt.Sprint(j["format"])), num(j["row_count"]), num(j["byte_size"]))
	}
	return nil
}
