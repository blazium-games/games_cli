package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
)

type classPullFile struct {
	UID      string `json:"uid"`
	Filename string `json:"filename"`
	Checksum string `json:"checksum"`
	OS       string `json:"os"`
	State    string `json:"state"`
}

type classPullProject struct {
	Project string          `json:"project"`
	Team    string          `json:"team"`
	Version string          `json:"version"`
	Receipt string          `json:"receipt"`
	Late    bool            `json:"late"`
	Files   []classPullFile `json:"files"`
}

// classPullResult is one line of the reply for each team.
type classPullResult struct {
	Project string     `json:"project"`
	Team    string     `json:"team"`
	Version string     `json:"version"`
	Receipt string     `json:"receipt,omitempty"`
	Late    bool       `json:"late"`
	Dir     string     `json:"dir,omitempty"`
	Status  string     `json:"status"` // saved, none, partial
	Files   []pullItem `json:"files"`
}

func newClassPullCommand(transport http.RoundTripper) *cobra.Command {
	cmd := &cobra.Command{
		Use: "pull <uid>", Short: "Download the newest or handed-in build of every team",
		Long: `Save the newest build of every team of a class. With --milestone, save the build
that each team handed in for it. Each team gets its own folder. Files are checked
against their sha256, and a file that is already there is kept.

Web builds play in the browser and are not downloaded. A file that is still being
scanned, or failed its scan, is skipped. The command then exits 2. Written hand-ins
stay on the website. We record which files you download.

` + classAccessHelp,
		Example: "  chauffeur class pull class_blue --dir ./class\n  chauffeur class pull class_blue --milestone 12 --dir ./first-build --json",
	}
	cmd.Flags().String("milestone", "", "Milestone ID from chauffeur class status")
	buildPullFlags(cmd)
	cmd.SetUsageTemplate(`Usage:
  {{.UseLine}}

Flags:
{{.LocalNonPersistentFlags.FlagUsages}}      --json                Print one JSON object
`)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) != 1 || !classIdentifier.MatchString(args[0]) {
			return usageErrorf("Use chauffeur class pull <uid> with one ID from chauffeur class list")
		}
		query := ""
		if cmd.Flags().Changed("milestone") {
			raw, _ := cmd.Flags().GetString("milestone")
			n, err := strconv.ParseUint(raw, 10, 32)
			if err != nil || n == 0 || strconv.FormatUint(n, 10) != raw {
				return usageErrorf("Use --milestone with one ID from chauffeur class status")
			}
			query = "?milestone=" + raw
		}
		dir, _ := cmd.Flags().GetString("dir")
		force, _ := cmd.Flags().GetBool("force")
		quiet, _ := cmd.Flags().GetBool("quiet")
		maxSize, err := maxSizeFlag(cmd)
		if err != nil {
			return err
		}
		base := "/private/classes/" + args[0] + "/builds"
		var view struct {
			Class     string             `json:"class"`
			Milestone string             `json:"milestone"`
			Projects  []classPullProject `json:"projects"`
		}
		if err := readClass(cmd, transport, base+query, &view); err != nil {
			return err
		}
		if view.Class != args[0] || view.Projects == nil || (query == "") != (view.Milestone == "") {
			return invalidClassResponse()
		}
		seen := map[string]bool{}
		for _, p := range view.Projects {
			if !classIdentifier.MatchString(p.Project) || seen[p.Project] || p.Files == nil {
				return invalidClassResponse()
			}
			seen[p.Project] = true
			for _, f := range p.Files {
				if !classIdentifier.MatchString(f.UID) {
					return invalidClassResponse()
				}
			}
		}
		// The download links point at storage. This client carries no account session.
		storage := NewClient(defaultAPIURL, "", "")
		if transport != nil {
			storage.httpClient.Transport = transport
		}
		results, failed, saved := make([]classPullResult, 0, len(view.Projects)), 0, 0
		for _, p := range view.Projects {
			res := classPullResult{Project: p.Project, Team: classLabel(p.Team), Version: termSafe(p.Version), Receipt: termSafe(p.Receipt), Late: p.Late, Status: "none", Files: []pullItem{}}
			for _, f := range p.Files {
				it := pullItem{ID: f.UID, Name: termSafe(f.Filename), Status: "failed"}
				switch f.State {
				case "ready":
					res.Dir = classPullDir(dir, p)
					err := makeClassDir(dir, res.Dir)
					if err == nil {
						err = saveBuildFile(storage, res.Dir, buildFileRow{UID: f.UID, Filename: f.Filename, Checksum: f.Checksum, Downloadable: true}, force, quiet, maxSize, &it,
							func() (map[string]any, error) {
								var link map[string]any
								err := callClass(cmd, transport, http.MethodPost, base+"/"+url.PathEscape(f.UID)+query, &link)
								return link, err
							})
					}
					if err != nil {
						it.Status, it.Error = "failed", err.Error()
						failed++
					} else {
						saved++
					}
				case "browser":
					it.Status, it.Error = "skipped", "plays in the browser"
				case "scanning":
					it.Error = "still being scanned"
					failed++
				default:
					it.Error = "failed its virus scan"
					failed++
				}
				res.Files = append(res.Files, it)
				if it.Status == "failed" {
					res.Status = "partial"
				} else if it.Status != "skipped" && res.Status == "none" {
					res.Status = "saved"
				}
			}
			results = append(results, res)
			if !jsonOutput {
				printClassPull(res, view.Milestone != "")
			}
		}
		if jsonOutput {
			if err := emit(map[string]any{"ok": failed == 0, "class_uid": args[0], "milestone": view.Milestone, "dir": dir, "teams": results, "failed": failed}); err != nil {
				return err
			}
		} else {
			logf("%d files in %s, %d failed\n", saved, dir, failed)
		}
		if failed > 0 {
			return &partialError{msg: fmt.Sprintf("%d files could not be pulled", failed)}
		}
		return nil
	}
	return cmd
}

func printClassPull(res classPullResult, handedIn bool) {
	name := res.Team
	if name == "" {
		name = res.Project
	}
	if len(res.Files) == 0 {
		reason := "no build yet"
		if handedIn {
			reason = "nothing handed in"
		}
		logf("%s  %s\n", name, reason)
		return
	}
	late := ""
	if res.Late {
		late = "  late"
	}
	logf("%s  %s%s\n", name, res.Version, late)
	for _, f := range res.Files {
		logf("  %s  %s  %s\n", f.Name, f.Status, f.Error)
	}
}

// classLabel hides a team name that holds a contact address or unsafe text.
func classLabel(name string) string {
	if strings.ContainsAny(name, "@＠") || termSafe(name) != name || strings.Contains(name, "://") {
		return "[name hidden]"
	}
	return name
}

// classPullDir is <dir>/<team>-<project>/<version>. The project ID keeps teams
// with the same name apart, and the version keeps an older download.
func classPullDir(dir string, p classPullProject) string {
	name := p.Project
	if team := folderName(p.Team); team != "" && classLabel(p.Team) == p.Team {
		name = team + "-" + p.Project
	}
	version := folderName(p.Version)
	if version == "" {
		version = "build"
	}
	return filepath.Join(dir, name, "v-"+version)
}

// folderName keeps letters, digits and dots of a free text label.
func folderName(label string) string {
	var b strings.Builder
	for _, r := range label {
		if b.Len() >= 40 {
			break
		}
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) || r == '.' && b.Len() > 0 {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-.")
}

// makeClassDir creates the folders below dir and refuses a link in place of one.
func makeClassDir(dir, target string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	rel, err := filepath.Rel(dir, target)
	if err != nil {
		return err
	}
	at := dir
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		at = filepath.Join(at, part)
		if err := os.Mkdir(at, 0o700); err != nil && !os.IsExist(err) {
			return err
		}
		if st, err := os.Lstat(at); err != nil || !st.IsDir() {
			return fmt.Errorf("refusing to write below %s: it is not a plain folder", at)
		}
	}
	return nil
}
