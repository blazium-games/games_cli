package main

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	livePageSize = 50
	// livePoll is how often the Live events page of the website asks too.
	livePoll = 5 * time.Second
	// liveCatchUp is how many pages one turn reads to find the last event it
	// knows. A game with more events than that in five seconds loses some lines.
	liveCatchUp = 5
	// liveRemember is how many events live keeps in mind, so that none is printed twice.
	liveRemember = 2000
)

type liveFlags struct {
	event, build, platform, origin, via, session string
	show                                         int
	once                                         bool
}

func (f *liveFlags) query() url.Values {
	q := url.Values{"limit": {strconv.Itoa(livePageSize)}}
	for key, value := range map[string]string{"event": f.event, "build": f.build, "platform": f.platform, "origin": f.origin, "sent_via": f.via, "session": f.session} {
		if value = strings.TrimSpace(value); value != "" {
			q.Set(key, value)
		}
	}
	return q
}

func newAnalyticsLiveCmd() *cobra.Command {
	f := &liveFlags{}
	c := &cobra.Command{
		Use: "live", Args: cobra.NoArgs,
		Short: "Print the events of your game as they arrive",
		Long: `Print the last events that your game sent, and then each new one, until you press
Ctrl+C. It asks every five seconds, like the Live events page of the website.

"yours" in a line means that the event came from the developer or a tester, so it
does not count as a player. "does not fit" gives the reason when an event does not
match its definition. Refused events are not in this list. The Live events page
shows them with the reason.

With --json each event is one JSON line on stdout.

A deploy key cannot do this. Set BLAZIUM_BEARER_TOKEN to a developer login token
or to an API key with the mcp:analytics.read scope, and name the game with --game
or BLAZIUM_GAME_UID.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if f.show < 0 || f.show > livePageSize {
				return usageErrorf("--show is a number from 0 to %d", livePageSize)
			}
			client, game, err := accountClient(cmd, "analytics live", analyticsReadScope)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			return signInHint(liveEvents(ctx, client, game, f, sleepCtx), "analytics live", analyticsReadScope)
		},
	}
	fl := c.Flags()
	fl.StringVar(&f.event, "event", "", "Only this event name")
	fl.StringVar(&f.build, "build", "", "Only this build id")
	fl.StringVar(&f.platform, "platform", "", "Only builds for this platform, such as windows, linux, macos, android, ios or web")
	fl.StringVar(&f.origin, "origin", "", "Who sent it: players, all, player, tester, developer, test or server (default all)")
	fl.StringVar(&f.via, "sent-via", "", "How it came: app, web_player, server_key, ingest_secret, code or account")
	fl.StringVar(&f.session, "session", "", "Only this session id")
	fl.IntVar(&f.show, "show", 10, "Earlier events to print first, 0 to 50")
	fl.BoolVar(&f.once, "once", false, "Print the earlier events and stop")
	return c
}

// liveEvents prints events until ctx ends. A fault of the network or the service
// waits for the next turn.
func liveEvents(ctx context.Context, c *Client, game string, f *liveFlags, sleep func(context.Context, time.Duration) bool) error {
	path := gameSettingsPath(game, "events")
	var known []string
	for started := false; ; {
		fresh, gap, err := newLiveEvents(c, path, f.query(), known, started)
		switch {
		case err != nil && (f.once || !transient(err)):
			return err
		case err != nil:
			logf("The events could not be read (%v). Trying again.\n", err)
		default:
			for _, e := range fresh {
				known = append(known, str(e["id"]))
			}
			known = known[max(0, len(known)-liveRemember):]
			if !started {
				fresh = fresh[max(0, len(fresh)-f.show):]
				if f.once && len(fresh) == 0 && !jsonOutput {
					logln("No events.")
				}
			}
			if gap {
				logln("More events arrived than chauffeur can print. Some are left out. Use --event or --build to see fewer.")
			}
			for _, e := range fresh {
				if err := printLiveEvent(e); err != nil {
					return err
				}
			}
			if f.once {
				return nil
			}
			if !started {
				logln("Waiting for new events. Press Ctrl+C to stop.")
			}
			started = true
		}
		if !sleep(ctx, livePoll) {
			return nil
		}
	}
}

// newLiveEvents returns the events that are not known yet, oldest first. follow
// reads older pages until one has a known event. gap says that it gave up.
func newLiveEvents(c *Client, path string, q url.Values, known []string, follow bool) (fresh []map[string]any, gap bool, err error) {
	for page := 1; ; page++ {
		resp, err := c.GetJSON(path + "?" + q.Encode())
		if err != nil {
			return nil, false, err
		}
		met := false
		rows, _ := resp.Data["events"].([]any)
		for _, row := range rows {
			e, ok := row.(map[string]any)
			if !ok {
				continue
			}
			if slices.Contains(known, str(e["id"])) {
				met = true
				continue
			}
			fresh = append(fresh, e)
		}
		next := str(resp.Data["next"])
		// Without a known event there is nothing to meet: the game was silent when
		// live began, so every page is new.
		if !follow || met || next == "" || page == liveCatchUp {
			slices.Reverse(fresh)
			return fresh, follow && !met && next != "", nil
		}
		q.Set("before", next)
	}
}

func printLiveEvent(e map[string]any) error {
	if !jsonOutput {
		logln(liveLine(e))
		return nil
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = io.WriteString(stdout, termText(string(raw))+"\n")
	return err
}

// liveLine is one event on one line: when it arrived in UTC, its name, who sent
// it, the build and the fields.
func liveLine(e map[string]any) string {
	at := str(e["received_at"])
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		at = t.UTC().Format("2006-01-02 15:04:05")
	}
	from := str(e["origin"])
	if own, _ := e["own_run"].(bool); own {
		from += " (yours)"
	}
	build := str(e["version"])
	if build == "" {
		build = str(e["build_id"])
	}
	if platform := str(e["platform"]); platform != "" {
		build = strings.TrimSpace(build + " " + platform)
	}
	if build == "" {
		build = "no build"
	}
	parts := []string{at, str(e["event"]), from, build}
	if problem := str(e["schema_problem"]); problem != "" {
		parts = append(parts, "does not fit: "+problem)
	}
	if fields := str(e["payload"]); fields != "" && fields != "{}" {
		parts = append(parts, fields)
	}
	for i := range parts {
		parts[i] = termSafe(parts[i])
	}
	return strings.Join(parts, "  ")
}
