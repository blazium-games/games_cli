package main

// buildResult is one created build_id, reported with --json.
type buildResult struct {
	BuildID    string `json:"build_id"`
	AppID      string `json:"app_id,omitempty"`
	App        string `json:"app,omitempty"`
	OS         string `json:"os,omitempty"`
	Arch       string `json:"arch,omitempty"`
	Channel    string `json:"channel,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
	Symbols    int64  `json:"symbols,omitempty"`
	FileUID    string `json:"file_uid,omitempty"`
	Checksum   string `json:"checksum,omitempty"`
}

// addExternalID sets external_id on a build request only when one was given,
// so builds without one send exactly what they did before.
func addExternalID(req map[string]any, id string) {
	if id != "" {
		req["external_id"] = id
	}
}

// resultExternalID is the external_id the service echoed, or the one sent.
func resultExternalID(data map[string]any, sent string) string {
	if v, _ := data["external_id"].(string); v != "" {
		return v
	}
	return sent
}

// ProcessBuild handles the build spec workflow
func ProcessBuild(client *Client, config *ParsedConfig) error {
	if config.BuildAsset == nil {
		return usageErrorf("build asset is missing")
	}
	asset := config.BuildAsset
	if err := validateBuildAsset(asset); err != nil {
		return err
	}
	platforms := buildPlatforms(asset)
	if asset.Symbols != "" && len(platforms) != 1 {
		return usageErrorf("symbols belong to one build: use a single platform (--os/--arch) with --symbols, or run chauffeur symbols per build_id")
	}
	var symbols *symbolUpload
	if asset.Symbols != "" {
		var err error
		if symbols, err = prepareSymbols(asset.Symbols); err != nil {
			return err
		}
		defer symbols.cleanup()
	}
	for _, img := range buildImages(asset.Media, asset.Images) {
		if err := checkImage(img.path, img.slot); err != nil {
			return err
		}
	}

	display := asset.Title
	if display == "" {
		display = asset.Version
	}
	var results []buildResult
	for _, p := range platforms {
		buildReq := map[string]any{
			"build":       display,
			"build_type":  asset.Type,
			"version":     asset.Version,
			"title":       asset.Title,
			"description": asset.Description,
		}
		if p.OS != "" {
			buildReq["os"] = p.OS
			buildReq["arch"] = p.Arch
			buildReq["channel"] = p.Channel
		}
		if asset.EngineVersion != "" {
			buildReq["engine_version"] = asset.EngineVersion
		}
		addExternalID(buildReq, asset.ExternalID)
		asset.App.addTo(buildReq)
		if asset.Video != "" {
			buildReq["demo_url"] = asset.Video
		}
		if len(asset.Changelog) > 0 {
			items := make([]map[string]string, 0, len(asset.Changelog))
			for _, item := range asset.Changelog {
				items = append(items, map[string]string{"title": item.Title, "description": item.Description})
			}
			buildReq["changelog_items"] = items
		}

		logln("Uploading build information...")
		resp, err := client.PostJSON("/tool/upload/build", buildReq)
		if err != nil {
			return err
		}
		buildUID := responseBuildID(resp.Data)
		if buildUID == "" {
			return &apiError{Status: 200, Message: "the service did not return a build_id"}
		}
		printBuildIDs(resp.Data, p)
		if p.OS != "" {
			// chauffeur build registers metadata only. The build has no files until addfiles runs.
			logf("  No files yet. Attach them with chauffeur addfiles using the same version, os, arch and channel (%s %s/%s %s), or the upload creates a second build and this one stays empty.\n", asset.Version, p.OS, p.Arch, p.Channel)
			if p.Channel == "stable" {
				logln("  A stable build stays private until promote_build (or the website) points the stable channel at it.")
			}
		}
		appID, _ := resp.Data["app_id"].(string)
		results = append(results, buildResult{BuildID: buildUID, AppID: appID, App: asset.App.id(), OS: p.OS, Arch: p.Arch, Channel: p.Channel,
			ExternalID: resultExternalID(resp.Data, asset.ExternalID)})
	}

	if symbols != nil {
		data, err := sendSymbols(client, results[0].BuildID, symbols)
		if err != nil {
			return err
		}
		results[0].Symbols = int64Of(data["count"])
		logf("Uploaded %d symbol file(s).\n", results[0].Symbols)
	}

	var media *mediaState
	if len(asset.Images) > 0 || !asset.Media.empty() {
		m, err := uploadMediaSpec(client, asset.Media, asset.Images)
		if err != nil {
			return err
		}
		media = m
		if media != nil && !jsonOutput {
			printMedia(*media)
		}
	}

	logln("Upload completed successfully")
	if jsonOutput {
		out := map[string]any{"ok": true, "builds": results}
		if media != nil {
			out["media"] = media
		}
		return emit(out)
	}
	return nil
}

type slotImage struct {
	path string
	slot imageSlot
}

// buildImages pairs each image in a build spec with the slot games_service checks
// it against: the cover and thumbnail have their own sizes, and gallery images
// (including the legacy images list) are screenshots.
func buildImages(m *MediaSpec, legacyImages []string) []slotImage {
	var out []slotImage
	if m != nil {
		if m.Cover != "" {
			out = append(out, slotImage{m.Cover, slotCover})
		}
		if m.Thumbnail != "" {
			out = append(out, slotImage{m.Thumbnail, slotThumbnail})
		}
		for _, p := range m.Gallery {
			out = append(out, slotImage{p, slotScreenshot})
		}
	}
	for _, p := range legacyImages {
		out = append(out, slotImage{p, slotScreenshot})
	}
	return out
}
