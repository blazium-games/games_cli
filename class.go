package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

func init() { rootCmd.AddCommand(newClassCommand(nil)) }

const classAccessHelp = "Use an existing teacher account session in BLAZIUM_USER_TOKEN. Omit project credentials, game flags and custom service URLs."

var classIdentifier = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

// This command group has no login, credential store or project client.
func newClassCommand(transport http.RoundTripper) *cobra.Command {
	group := &cobra.Command{Use: "class", Short: "View class progress, download builds or hand in a student build", Long: "Teachers can list classes, view project counts and download builds. Students can review a build and confirm a hand-in. Use your own account session in BLAZIUM_USER_TOKEN."}
	// Cobra otherwise prints help and exits successfully for an unknown
	// subcommand. Automation must never mistake that for a hand-in.
	group.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 && !jsonOutput {
			return cmd.Help()
		}
		return usageErrorf("Choose a class command with chauffeur class --help")
	}
	// Other global flags select projects, credentials or destinations. They
	// do not apply to these commands, so keep them out of classroom help.
	group.SetUsageTemplate(`Usage:
  {{if .HasAvailableSubCommands}}{{.CommandPath}} [command]{{else}}{{.UseLine}}{{end}}{{if .HasAvailableSubCommands}}

Available commands:{{range .Commands}}{{if .IsAvailableCommand}}
  {{rpad .Name .NamePadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasExample}}

Examples:
{{.Example}}{{end}}

Flags:
  -h, --help   Print command help
      --json   Print one JSON object
`)
	group.SetFlagErrorFunc(func(*cobra.Command, error) error {
		return usageErrorf("Check the class options with chauffeur class --help")
	})
	group.AddCommand(newClassSubmit(transport), &cobra.Command{
		Use: "list", Short: "List the active classes you teach", Long: "Show each eligible class ID, name and role. " + classAccessHelp,
		Example: "  chauffeur class list\n  chauffeur class list --json",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 0 {
				return usageErrorf("Use chauffeur class list without arguments")
			}
			var data struct {
				Teacher bool           `json:"teacher"`
				Classes []classListing `json:"classes"`
			}
			if err := readClass(cmd, transport, "/private/classes", &data); err != nil {
				return err
			}
			if !data.Teacher || data.Classes == nil {
				return invalidClassResponse()
			}
			seen := map[string]bool{}
			for i, c := range data.Classes {
				if !classIdentifier.MatchString(c.UID) || seen[c.UID] || (c.Role != "lead" && c.Role != "teacher") ||
					strings.TrimSpace(c.Name) == "" || utf8.RuneCountInString(c.Name) > 160 {
					return invalidClassResponse()
				}
				seen[c.UID] = true
				// Classroom labels are free text. Suppress contact addresses and unsafe labels in both formats.
				if strings.ContainsAny(c.Name, "@＠") || termSafe(c.Name) != c.Name || strings.Contains(c.Name, "://") {
					data.Classes[i].Name = "[name hidden]"
				}
			}
			if jsonOutput {
				return emit(map[string]any{"ok": true, "classes": data.Classes})
			}
			if len(data.Classes) == 0 {
				logln("No active classes assigned.")
				return nil
			}
			logln("Your active classes")
			for _, c := range data.Classes {
				logf("%s  [%s]  %s\n", c.UID, c.Role, termSafe(c.Name))
			}
			return nil
		},
	}, &cobra.Command{
		Use: "status <uid>", Short: "Count submitted, late and missing projects for each milestone",
		Long:    "Use the ID from chauffeur class list. Counts cover linked projects. Late submissions are included in submitted. An upload alone does not count. " + classAccessHelp,
		Example: "  chauffeur class status class_blue\n  chauffeur class status class_blue --json",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 || !classIdentifier.MatchString(args[0]) {
				return usageErrorf("Use chauffeur class status <uid> with one ID from chauffeur class list")
			}
			var board classBoard
			if err := readClass(cmd, transport, "/private/schools/project-board?class="+args[0], &board); err != nil {
				return err
			}
			counts, err := board.counts()
			if err != nil {
				return err
			}
			if jsonOutput {
				return emit(map[string]any{"ok": true, "class_uid": args[0], "projects": len(board.Projects), "milestones": counts})
			}
			logf("Class %s   |   Linked projects %d\n", args[0], len(board.Projects))
			if len(counts) == 0 {
				logln("No milestones scheduled.")
				return nil
			}
			logln("Milestone    Due          Submitted    Late    Missing")
			for _, row := range counts {
				due := row.DueDate
				if due == "" {
					due = "No date"
				}
				logf("%-12s %-10s %11d %7d %10d\n", row.UID, due, row.Submitted, row.Late, row.Missing)
			}
			logln("Submitted includes late hand-ins. Uploads alone do not count.")
			return nil
		},
	}, newClassPullCommand(transport))
	return group
}

type classListing struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
	Role string `json:"role"`
}

func invalidClassResponse() error {
	return &apiError{Status: http.StatusBadGateway, Message: "The class summary was incomplete. Please try again."}
}

// Only send the current user's token to the built-in API. Never follow a redirect
// or surface an upstream body, which can contain administrative or student data.
func classAccountClient(cmd *cobra.Command, transport http.RoundTripper, guidance string) (*Client, error) {
	for _, flag := range []string{"access", "secret", "secret-stdin", "game", "url", "upload"} {
		if f := cmd.Flags().Lookup(flag); f != nil && f.Changed {
			return nil, usageErrorf("%s", guidance)
		}
	}
	for _, key := range []string{"BLAZIUM_ACCESS_TOKEN", "BLAZIUM_SECRET_KEY", "BLAZIUM_BEARER_TOKEN", "BLAZIUM_GAME_UID"} {
		if os.Getenv(key) != "" {
			return nil, usageErrorf("%s", guidance)
		}
	}
	if base := os.Getenv("BLAZIUM_API_URL"); base != "" && base != defaultAPIURL {
		return nil, usageErrorf("%s", guidance)
	}
	if base := os.Getenv("BLAZIUM_UPLOAD_URL"); base != "" && base != defaultUploadURL {
		return nil, usageErrorf("%s", guidance)
	}
	token := strings.TrimSpace(os.Getenv("BLAZIUM_USER_TOKEN"))
	if token == "" || strings.HasPrefix(token, "upl_") || len(token) > 16384 || strings.ContainsAny(token, " \r\n\t") || termSafe(token) != token {
		return nil, usageErrorf("%s", guidance)
	}
	client := NewBearerClient(defaultAPIURL, token, "")
	client.httpClient.Timeout = 30 * time.Second
	client.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if transport != nil {
		client.httpClient.Transport = transport
	}
	return client, nil
}

func readClass(cmd *cobra.Command, transport http.RoundTripper, path string, target any) error {
	return callClass(cmd, transport, http.MethodGet, path, target)
}

func callClass(cmd *cobra.Command, transport http.RoundTripper, method, path string, target any) error {
	client, err := classAccountClient(cmd, transport, classAccessHelp)
	if err != nil {
		return err
	}
	req, err := client.newRequest(method, defaultAPIURL+path, nil)
	if err != nil {
		return usageErrorf("Invalid class request")
	}
	resp, err := client.httpClient.Do(req.WithContext(cmd.Context()))
	if err != nil {
		return classNetworkError()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg := "Class information is unavailable. Please try again."
		switch resp.StatusCode {
		case 401:
			msg = "Use a current teacher account session in BLAZIUM_USER_TOKEN."
		case 403:
			msg = "A verified teacher account with class access is required."
		case 404, 405:
			msg = "This class is unavailable. Check the class ID and your assignment."
			if path == "/private/classes" {
				msg = "Class listing is unavailable on this server. Check your classes on Blazium Games."
			}
		case 409:
			msg = "This file is still being scanned. Try again later."
		case 422:
			msg = "This file failed its virus scan."
		case 429:
			msg = "Too many requests. Wait before checking the class again."
		}
		return &apiError{Status: resp.StatusCode, Message: msg}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return classNetworkError()
	}
	var reply struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if len(raw) > maxResponseBytes || !utf8.Valid(raw) || json.Unmarshal(raw, &reply) != nil ||
		!reply.Success || json.Unmarshal(reply.Data, target) != nil {
		return invalidClassResponse()
	}
	return nil
}

func classNetworkError() error {
	return &networkError{err: errors.New("could not read class information, please try again")}
}

// Only fields needed for counting enter the projection. Do not print the board.
type classBoard struct {
	Milestones []struct {
		UID     string  `json:"uid"`
		DueDate *string `json:"due_date"`
	} `json:"milestones"`
	Projects []struct {
		UID         string `json:"uid"`
		Submissions []struct {
			Milestone   string    `json:"milestone"`
			Receipt     string    `json:"receipt"`
			SubmittedAt time.Time `json:"submitted_at"`
			Late        *bool     `json:"late"`
		} `json:"submissions"`
	} `json:"projects"`
}

type classCount struct {
	UID       string `json:"uid"`
	DueDate   string `json:"due_date"`
	Submitted int    `json:"submitted"`
	Late      int    `json:"late"`
	Missing   int    `json:"missing"`
}

// The board returns at most one current receipt per project and milestone.
// Validate the entire snapshot before emitting even the first row.
func (b classBoard) counts() ([]classCount, error) {
	if b.Milestones == nil || b.Projects == nil {
		return nil, invalidClassResponse()
	}
	rows := make([]classCount, len(b.Milestones))
	byID := map[string]*classCount{}
	for i, m := range b.Milestones {
		n, err := strconv.ParseUint(m.UID, 10, 64)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != m.UID || byID[m.UID] != nil || m.DueDate == nil {
			return nil, invalidClassResponse()
		}
		if *m.DueDate != "" {
			if _, err := time.Parse(time.DateOnly, *m.DueDate); err != nil {
				return nil, invalidClassResponse()
			}
		}
		rows[i] = classCount{UID: m.UID, DueDate: *m.DueDate, Missing: len(b.Projects)}
		byID[m.UID] = &rows[i]
	}
	projects := map[string]bool{}
	receipts := map[string]bool{}
	for _, p := range b.Projects {
		if !classIdentifier.MatchString(p.UID) || projects[p.UID] || p.Submissions == nil {
			return nil, invalidClassResponse()
		}
		projects[p.UID] = true
		seen := map[string]bool{}
		for _, s := range p.Submissions {
			row := byID[s.Milestone]
			if row == nil || seen[s.Milestone] || !classIdentifier.MatchString(s.Receipt) || receipts[s.Receipt] ||
				s.Late == nil || s.SubmittedAt.IsZero() {
				return nil, invalidClassResponse()
			}
			seen[s.Milestone] = true
			receipts[s.Receipt] = true
			row.Submitted++
			row.Missing--
			if *s.Late {
				row.Late++
			}
		}
	}
	return rows, nil
}
