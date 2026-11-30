package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// eventNames are the events a deploy key can read, for its own game.
var eventNames = []string{"bug.created", "build.scanned", "crash.created"}

const (
	eventPageMax     = 100
	eventMinPoll     = 10 * time.Second
	eventReplayLimit = 30 * 24 * time.Hour
)

func init() {
	for _, c := range []*cobra.Command{eventsListCmd, eventsTailCmd} {
		c.Flags().String("event", "bug.created", "Event: "+strings.Join(eventNames, " or "))
		c.Flags().String("game", "", "Game uid (optional; a deploy key reads only its own game)")
	}
	eventsListCmd.Flags().Duration("since", 24*time.Hour, "How far back to read (at most 720h)")
	eventsListCmd.Flags().Int("limit", 50, "Most events to print")
	eventsTailCmd.Flags().String("cursor", "", "Resume after this cursor (printed by list and tail) instead of starting now")
	eventsCmd.AddCommand(eventsListCmd, eventsTailCmd)
	rootCmd.AddCommand(eventsCmd)
}

var eventsCmd = &cobra.Command{
	Use:   "events",
	Short: "Read bug report, build scan and crash events for the deploy key's game",
	Long: `Read the MCP events feed for the game this deploy key belongs to.

A deploy key can read bug.created (a player filed a bug report),
build.scanned (a virus scan finished on a build file) and crash.created (a
crash report arrived). Events carry ids and triage fields only; read the
ticket with chauffeur bugs, or the crash with chauffeur crashes. Agents with an MCP
key use events/poll, events/stream or a webhook for every event type.`,
	Args: cobra.NoArgs,
}

var eventsListCmd = &cobra.Command{
	Use:     "list",
	Short:   "Print recent events",
	Example: "  chauffeur events list\n  chauffeur events list --event build.scanned --since 2h\n  chauffeur events list --event crash.created --since 24h",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		name, game, err := eventFlags(cmd)
		if err != nil {
			return err
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		since, _ := cmd.Flags().GetDuration("since")
		limit, _ := cmd.Flags().GetInt("limit")
		if since <= 0 || since > eventReplayLimit {
			return usageErrorf("--since must be between 1s and 720h")
		}
		if limit < 1 || limit > 1000 {
			return usageErrorf("--limit must be between 1 and 1000")
		}
		events, cursor, err := listEvents(c, name, game, since, limit)
		if err != nil {
			return err
		}
		if jsonOutput {
			return emit(map[string]any{"ok": true, "events": events, "cursor": cursor})
		}
		if len(events) == 0 {
			logln("No " + name + " events.")
		}
		for _, ev := range events {
			logln(eventLine(ev))
		}
		if cursor != "" {
			logf("Resume with: chauffeur events tail --event %s --cursor %s\n", name, cursor)
		}
		return nil
	},
}

var eventsTailCmd = &cobra.Command{
	Use:   "tail",
	Short: "Print new events as they arrive",
	Long: `Poll the events feed and print each new event until interrupted.

The feed is polled at the interval the server asks for (at least 10 seconds).
With --json each event is one JSON line on stdout. Pass --cursor to resume
after an event printed earlier.`,
	Example: "  chauffeur events tail\n  chauffeur events tail --event crash.created --json",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		name, game, err := eventFlags(cmd)
		if err != nil {
			return err
		}
		c, err := deployClient(cmd)
		if err != nil {
			return err
		}
		cursor, _ := cmd.Flags().GetString("cursor")
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if !jsonOutput {
			logf("Waiting for %s events. Press Ctrl+C to stop.\n", name)
		}
		return tailEvents(ctx, c, name, game, strings.TrimSpace(cursor), sleepCtx)
	},
}

func eventFlags(cmd *cobra.Command) (name, game string, err error) {
	name, _ = cmd.Flags().GetString("event")
	game, _ = cmd.Flags().GetString("game")
	name = strings.ToLower(strings.TrimSpace(name))
	game = strings.TrimSpace(game)
	known := false
	for _, n := range eventNames {
		known = known || n == name
	}
	if !known {
		return "", "", usageErrorf("--event must be %s", strings.Join(eventNames, " or "))
	}
	if game != "" && !validUID(game) {
		return "", "", usageErrorf("--game must be a game uid")
	}
	return name, game, nil
}

type eventPage struct {
	events     []map[string]any
	cursor     string
	hasMore    bool
	truncated  bool
	nextPollMs int
}

func pollEventPage(c *Client, name, game, cursor string, since time.Duration, max int) (eventPage, error) {
	body := map[string]any{"name": name, "maxEvents": max}
	if game != "" {
		body["arguments"] = map[string]any{"game_uid": game}
	}
	if cursor != "" {
		body["cursor"] = cursor
	} else if since > 0 {
		body["sinceMs"] = since.Milliseconds()
	}
	resp, err := c.PostJSON("/tool/events/poll", body)
	if err != nil {
		return eventPage{}, err
	}
	p := eventPage{cursor: str(resp.Data["cursor"])}
	p.hasMore, _ = resp.Data["hasMore"].(bool)
	p.truncated, _ = resp.Data["truncated"].(bool)
	if ms, ok := resp.Data["nextPollMs"].(float64); ok {
		p.nextPollMs = int(ms)
	}
	rows, _ := resp.Data["events"].([]any)
	for _, row := range rows {
		if m, ok := row.(map[string]any); ok {
			p.events = append(p.events, m)
		}
	}
	return p, nil
}

// listEvents reads up to limit events from since ago, following hasMore.
func listEvents(c *Client, name, game string, since time.Duration, limit int) ([]map[string]any, string, error) {
	var all []map[string]any
	cursor := ""
	for len(all) < limit {
		page, err := pollEventPage(c, name, game, cursor, since, min(eventPageMax, limit-len(all)))
		if err != nil {
			return nil, "", err
		}
		all = append(all, page.events...)
		if page.cursor == "" || page.cursor == cursor {
			break
		}
		cursor = page.cursor
		if !page.hasMore {
			break
		}
	}
	return all, cursor, nil
}

// tailEvents polls until ctx ends. Rate limits, server errors and network errors wait and retry.
func tailEvents(ctx context.Context, c *Client, name, game, cursor string, sleep func(context.Context, time.Duration) bool) error {
	for {
		page, err := pollEventPage(c, name, game, cursor, 0, eventPageMax)
		wait := eventMinPoll
		if err != nil {
			if !retryableEventErr(err) {
				return err
			}
			logf("Feed unavailable (%v); retrying.\n", err)
		} else {
			if page.truncated && cursor != "" {
				logln("Some events were too old to replay and were skipped.")
			}
			for _, ev := range page.events {
				if err := printTailEvent(ev); err != nil {
					return err
				}
			}
			if page.cursor != "" {
				cursor = page.cursor
			}
			if page.hasMore {
				wait = 0
			} else if d := time.Duration(page.nextPollMs) * time.Millisecond; d > wait {
				wait = d
			}
		}
		if ctx.Err() != nil || !sleep(ctx, wait) {
			return nil
		}
	}
}

func retryableEventErr(err error) bool {
	var ae *apiError
	var ne *networkError
	return errors.As(err, &ne) || (errors.As(err, &ae) && ae.retryable())
}

func printTailEvent(ev map[string]any) error {
	if !jsonOutput {
		logln(eventLine(ev))
		return nil
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = io.WriteString(stdout, termText(string(raw))+"\n")
	return err
}

// eventLine is one event on one line: time, name, id, the payload fields, and its cursor.
func eventLine(ev map[string]any) string {
	parts := []string{termSafe(str(ev["timestamp"])), termSafe(str(ev["name"])), termSafe(str(ev["eventId"]))}
	data, _ := ev["data"].(map[string]any)
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, termSafe(k)+"="+termSafe(str(data[k])))
	}
	if cur := str(ev["cursor"]); cur != "" {
		parts = append(parts, "cursor="+termSafe(cur))
	}
	return strings.Join(parts, "  ")
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
