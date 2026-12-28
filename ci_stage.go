package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

func ciDestination(c *Client, game string) error {
	resp, err := c.GetJSON("/tool/info")
	if err != nil {
		return err
	}
	if resp.Data["game_uid"] != game || resp.Data["asset_type"] != "game" {
		return errors.New("the deploy key must belong to the approved Git game")
	}
	return nil
}

func ciMatch(data map[string]any, run ciRun, p PlatformSpec) bool {
	return data["app_id"] == run.Game && data["app"] == "" && data["version"] == run.Version &&
		data["build_type"] == "game" && data["build"] == "Git "+run.Commit &&
		data["channel"] == "dev" && data["os"] == p.OS && data["arch"] == p.Arch &&
		data["stable_playable"] == false && data["for_sale"] == false && validUID(responseBuildID(data))
}

// A crash after the upload but before the local checkpoint must not append
// another file. Reconcile with the exact remote candidate, never by version alone.
func ciExisting(c *Client, run ciRun, p PlatformSpec) (map[string]any, error) {
	q := url.Values{"version": {run.Version}, "channel": {"dev"}, "os": {p.OS}, "arch": {p.Arch}, "app": {""}}
	resp, err := c.GetJSON("/tool/builds?" + q.Encode())
	if err != nil {
		return nil, err
	}
	rows, ok := resp.Data["builds"].([]any)
	if !ok || resp.Data["game_uid"] != run.Game || len(rows) > 1 || int64Of(resp.Data["total"]) != int64(len(rows)) {
		return nil, errors.New("cannot confirm the candidate for this game and target")
	}
	if len(rows) == 0 {
		return nil, nil
	}
	b, _ := rows[0].(map[string]any)
	if !ciMatch(b, run, p) {
		return nil, errors.New("another build already uses this version. Check the dev builds before retrying")
	}
	if _, ok := b["files"].([]any); !ok {
		return nil, errors.New("missing file inventory for the candidate")
	}
	return b, nil
}

func ciStage(c *Client, run ciRun, u buildFileUpload) (buildResult, error) {
	p := u.Platform
	var result buildResult
	if len(run.Version) != 31 || !strings.HasPrefix(run.Version, "ci-") || !ciCommit.MatchString(run.Commit) || p.Channel != "dev" || u.App != "" || u.Existing != nil || u.Offer != nil || u.BuildID != "" {
		return result, errors.New("automatic staging only accepts new main app dev builds")
	}
	b, err := ciExisting(c, run, p)
	if err != nil {
		return result, err
	}
	external := run.Commit + "-" + strings.TrimPrefix(run.Version, "ci-")[:16]
	if b == nil {
		title := fmt.Sprintf("Git %.12s (%s/%s)", run.Commit, p.OS, p.Arch)
		resp, err := c.PostJSON("/tool/upload/build", map[string]any{
			"build": "Git " + run.Commit, "title": title, "description": title, "build_type": "game", "version": run.Version,
			"os": p.OS, "arch": p.Arch, "channel": "dev", "external_id": external,
		})
		if err != nil {
			return result, err
		}
		b = resp.Data
		if !ciMatch(b, run, p) || b["external_id"] != external {
			return result, errors.New("registered build does not match the pipeline")
		}
	}
	u.BuildID = responseBuildID(b)
	files := parseBuildFiles(b)
	var data map[string]any
	switch len(files) {
	case 0:
		data, err = uploadBuildFile(c, u)
	case 1:
		f := files[0]
		if !validUID(f.UID) || f.OS != p.OS || f.Arch != p.Arch || f.Channel != "dev" || !strings.EqualFold(f.Checksum, u.Checksum) {
			return result, errors.New("the existing candidate contains a different artifact")
		}
		logln("Found the same artifact. Checking its scan.")
		resp, getErr := c.GetJSON(c.filesURL("/tool/upload/files/" + f.UID))
		if getErr != nil {
			return result, getErr
		}
		if resp.Data["file_uid"] != f.UID || resp.Data["build_id"] != u.BuildID {
			return result, errors.New("scan receipt does not match the existing artifact")
		}
		data, err = waitForClean(c, resp.Data)
	default:
		return result, errors.New("unexpected additional files on this candidate")
	}
	if err != nil {
		return result, err
	}
	fileID := str(data["file_uid"])
	if data["status"] != "clean" || data["build_id"] != u.BuildID || !validUID(fileID) {
		return result, errors.New("a matching clean scan receipt is required")
	}
	// Verify the final association and the digest even after an upload retry.
	final, err := ciExisting(c, run, p)
	if err != nil {
		return result, err
	}
	stored := parseBuildFiles(final)
	if responseBuildID(final) != u.BuildID || len(stored) != 1 || stored[0].UID != fileID || stored[0].OS != p.OS || stored[0].Arch != p.Arch || stored[0].Channel != "dev" || !strings.EqualFold(stored[0].Checksum, u.Checksum) {
		return result, errors.New("the uploaded file does not match the dev candidate")
	}
	return buildResult{BuildID: u.BuildID, AppID: run.Game, OS: p.OS, Arch: p.Arch, Channel: "dev", ExternalID: external, FileUID: fileID, Checksum: u.Checksum}, nil
}
