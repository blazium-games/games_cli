package main

import (
	"errors"
	"net/url"
	"os"
	"strings"
)

// ProcessFiles handles the addfiles spec workflow: create a platform build,
// zip and upload its files, then upload symbols if the spec names them.
func ProcessFiles(client *Client, config *ParsedConfig, followSymlinks bool) error {
	return processFiles(client, config, followSymlinks, false)
}

func processFiles(client *Client, config *ParsedConfig, followSymlinks, existing bool) error {
	if config.FilesAsset == nil {
		return usageErrorf("files asset is missing")
	}
	asset := config.FilesAsset
	if err := validateFilesAsset(asset); err != nil {
		return err
	}
	platform := PlatformSpec{OS: asset.OS, Arch: asset.Arch, Channel: asset.Channel}
	// This prefix selects the workflow only. The uploader authorizes the actual key.
	personal := strings.HasPrefix(client.accessToken, "upl_")
	if personal && !existing {
		return usageErrorf("personal keys require --existing-test-build and an existing dev or beta build created by the project owner")
	}
	if existing {
		if !personal || client.bearerToken != "" {
			return usageErrorf("--existing-test-build requires a personal upload key")
		}
		if asset.Channel != "dev" && asset.Channel != "beta" {
			return usageErrorf("--existing-test-build requires the dev or beta channel")
		}
		if asset.OS == "web" || asset.WebEngine != "" || asset.WebVersion != "" || asset.WebVariant != "" ||
			asset.Symbols != "" || asset.ExternalID != "" || asset.EngineVersion != "" || (asset.App != nil && asset.App.Name != "") || offerFrom(asset) != nil {
			return usageErrorf("--existing-test-build accepts native files only. Omit symbols, store settings and build metadata")
		}
		if asset.Type == "" || asset.Version == "" || strings.TrimSpace(asset.Type) != asset.Type || strings.TrimSpace(asset.Version) != asset.Version {
			return usageErrorf("--existing-test-build requires an exact type and version without surrounding spaces")
		}
	}

	filePaths := make([]string, 0, len(asset.Files))
	for _, fileEntry := range asset.Files {
		filePaths = append(filePaths, fileEntry.File)
	}
	logln("Validating files...")
	if err := ValidateFiles(filePaths); err != nil {
		return usageErrorf("%v", err)
	}
	logf("All %d files validated\n", len(filePaths))
	if text := debugLeftoverWarning(filePaths); text != "" {
		logln(text)
	}
	if err := requireWebPack(platform.OS, asset.WebEngine, asset.WebVersion, asset.WebVariant); err != nil {
		return err
	}
	if err := validateWebPackFields(platform.OS, asset.WebPack, asset.ExportTargets); err != nil {
		return err
	}
	allow, hostsUnreadable := client.pageHosts(asset)
	if err := scanWebPack(asset.WebEngine, filePaths, followSymlinks, allow, hostsUnreadable); err != nil {
		return err
	}
	var symbols *symbolUpload
	if asset.Symbols != "" {
		var err error
		if symbols, err = prepareSymbols(asset.Symbols); err != nil {
			return err
		}
		defer symbols.cleanup()
	}

	tempZip, err := createUploadTemp()
	if err != nil {
		return err
	}
	defer os.Remove(tempZip)
	logln("Creating zip file...")
	if err := createZip(tempZip, filePaths, followSymlinks); err != nil {
		return usageErrorf("failed to create zip: %v", err)
	}
	st, err := os.Stat(tempZip)
	if err != nil {
		return err
	}
	if st.Size() > maxBuildFileBytes {
		return usageErrorf("the zipped files are %s; a build file can be at most 5 GB", sizeText(st.Size()))
	}
	logln("Calculating checksum...")
	checksum, err := CalculateSHA256(tempZip)
	if err != nil {
		return err
	}
	logf("Checksum: %s (%s)\n", checksum, sizeText(st.Size()))

	if existing {
		return uploadExistingTestBuild(client, asset, buildFileUpload{
			Path: tempZip, Size: st.Size(), Checksum: checksum, Platform: platform, App: asset.App.id(),
		})
	}

	created := findBuild(client, asset.Type, asset.Version, asset.App.id(), platform) == nil
	buildData, err := platformBuild(client, asset, platform)
	if err != nil {
		return err
	}
	buildID := responseBuildID(buildData)
	printBuildIDs(buildData, platform)
	appID, _ := buildData["app_id"].(string)

	logln("Uploading file...")
	data, err := uploadBuildFile(client, buildFileUpload{
		Path: tempZip, Size: st.Size(), Checksum: checksum, BuildID: buildID, Platform: platform, App: asset.App.id(),
		WebEngine: asset.WebEngine, WebVersion: asset.WebVersion, WebVariant: asset.WebVariant,
		WebPack: asset.WebPack, ExportTargets: asset.ExportTargets, Offer: offerFrom(asset),
	})
	if err != nil {
		// A transient failure can leave resumable parts or a completed file
		// whose acknowledgement never reached us. Keep its build ID stable.
		if created && !shouldRetry(err) {
			if _, delErr := client.Delete("/tool/builds/" + url.PathEscape(buildID)); delErr != nil {
				logf("Warning: the empty build %s was left in place: %v\n", buildID, delErr)
			}
		}
		return err
	}
	fileUID, _ := data["file_uid"].(string)
	status, _ := data["status"].(string)
	logf("File uploaded. File UID: %s, status: %s\n", fileUID, status)

	result := buildResult{BuildID: buildID, AppID: appID, App: asset.App.id(), OS: platform.OS, Arch: platform.Arch,
		Channel: platform.Channel, FileUID: fileUID, Checksum: checksum}
	// A reused build keeps its own external_id; only a new one carries the value given here.
	if created {
		result.ExternalID = resultExternalID(buildData, asset.ExternalID)
	} else {
		result.ExternalID = resultExternalID(buildData, "")
	}
	if symbols != nil {
		sym, err := sendSymbols(client, buildID, symbols)
		if err != nil {
			return err
		}
		result.Symbols = int64Of(sym["count"])
		logf("Uploaded %d symbol file(s).\n", result.Symbols)
	}

	logln("Upload completed successfully")
	if created {
		logf("Created a new build record for %s/%s (%s). If chauffeur build registered this version with other os, arch or channel values, that earlier record has no files: remove it with delete_build on MCP or the website.\n", platform.OS, platform.Arch, platform.Channel)
	}
	if platform.Channel == "stable" {
		logln("This build is on the stable channel and stays private until promote_build (or the website) points the stable channel at it.")
	}
	if jsonOutput {
		return emit(map[string]any{"ok": true, "builds": []buildResult{result}})
	}
	return nil
}

// createUploadTemp returns a private zip path that another user cannot guess
// or pre-create as a symlink.
func createUploadTemp() (string, error) {
	f, err := os.CreateTemp("", "chauffeur-upload-*.zip")
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// platformBuild returns the build the files belong to. A build already
// registered for the same version, type and platform (for example by
// chauffeur build) is reused as is: registering it again would replace its
// title, description and changelog.
func platformBuild(client *Client, asset *FilesAsset, p PlatformSpec) (map[string]any, error) {
	if existing := findBuild(client, asset.Type, asset.Version, asset.App.id(), p); existing != nil {
		logf("Using the existing %s build for %s/%s (%s).\n", asset.Version, p.OS, p.Arch, p.Channel)
		if ev, _ := existing["engine_version"].(string); asset.EngineVersion != "" && ev != asset.EngineVersion {
			logf("Warning: engine_version %s differs from the registered build's %q; set it in build.yml and run chauffeur build to change it.\n", asset.EngineVersion, ev)
		}
		if ext, _ := existing["external_id"].(string); asset.ExternalID != "" && ext != asset.ExternalID {
			logf("Warning: external_id %s differs from the registered build's %q and was not sent; set it in build.yml (or chauffeur build --external-id) to change it.\n", asset.ExternalID, ext)
		}
		return existing, nil
	}
	title := asset.Version + " " + p.OS + "/" + p.Arch
	buildReq := map[string]any{
		"build":       title,
		"build_type":  asset.Type,
		"version":     asset.Version,
		"os":          p.OS,
		"arch":        p.Arch,
		"channel":     p.Channel,
		"title":       title,
		"description": title,
	}
	if asset.EngineVersion != "" {
		buildReq["engine_version"] = asset.EngineVersion
	}
	addExternalID(buildReq, asset.ExternalID)
	asset.App.addTo(buildReq)
	logln("Creating platform build...")
	resp, err := client.PostJSON("/tool/upload/build", buildReq)
	if err != nil {
		return nil, err
	}
	if responseBuildID(resp.Data) == "" {
		return nil, &apiError{Status: 200, Message: "the service did not return a build_id"}
	}
	return resp.Data, nil
}

// findBuild looks up a build with exactly this app, version, type and platform.
// Lookup failures fall back to registering the build.
func findBuild(client *Client, typ, version, app string, p PlatformSpec) map[string]any {
	q := url.Values{"version": {version}, "os": {p.OS}, "arch": {p.Arch}, "channel": {p.Channel}, "app": {app}, "page_size": {"100"}}
	resp, err := client.GetJSON("/tool/builds?" + q.Encode())
	if err != nil {
		return nil
	}
	builds, _ := resp.Data["builds"].([]any)
	for _, raw := range builds {
		b, _ := raw.(map[string]any)
		if b == nil || responseBuildID(b) == "" {
			continue
		}
		buildApp, _ := b["app"].(string)
		if b["version"] == version && b["build_type"] == typ && b["os"] == p.OS && b["arch"] == p.Arch && b["channel"] == p.Channel && buildApp == app {
			return b
		}
	}
	return nil
}

// Use the uploader's existing target lookup directly. No project-wide build
// lookup, registration, metadata update or delete is allowed on this path.
func uploadExistingTestBuild(c *Client, a *FilesAsset, upload buildFileUpload) error {
	upload.Existing = &testBuildTarget{Version: a.Version, Kind: a.Type}
	logf("Uploading to the existing %s build for %s/%s (%s).\n", a.Version, a.OS, a.Arch, a.Channel)
	data, err := uploadBuildFile(c, upload)
	if err != nil {
		var api *apiError
		if errors.As(err, &api) && api.Code == 4039 {
			return &apiError{Status: api.Status, Code: api.Code, Message: "No matching test build. Check the version, type, app, OS, architecture and channel. For a class game, open Manage upload devices to prepare a target. Otherwise ask the project owner."}
		}
		return err
	}
	id := responseBuildID(data)
	file, _ := data["file_uid"].(string)
	if id == "" || file == "" {
		return &apiError{Status: 502, Message: "The uploader did not confirm both the existing build and the file. Check the project before retrying."}
	}
	logf("Upload completed. Build %s, file %s.\n", id, file)
	if jsonOutput {
		result := buildResult{BuildID: id, App: upload.App, OS: a.OS, Arch: a.Arch, Channel: a.Channel, FileUID: file, Checksum: upload.Checksum}
		return emit(map[string]any{"ok": true, "builds": []buildResult{result}})
	}
	return nil
}
