package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// liveServer answers like the events route: newest first, with a next cursor
// when there are more. each may change the list before an answer.
func liveServer(t *testing.T, each func(turn int, events []int) ([]int, int)) (map[string]string, *[]url.Values) {
	t.Helper()
	asked := &[]url.Values{}
	turn := 0
	var events []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/private/games/g1/events" || r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer dev-login" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		q := r.URL.Query()
		*asked = append(*asked, q)
		w.Header().Set("Content-Type", "application/json")
		if q.Get("before") == "" {
			turn++
			status := 0
			if events, status = each(turn, events); status != 0 {
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"success":false,"error":{"code":1,"message":"refused %d"}}`, status)
				return
			}
		}
		rows, next := []map[string]any{}, ""
		for i := len(events) - 1; i >= 0; i-- {
			id := fmt.Sprintf("%06d", events[i])
			if before := q.Get("before"); before != "" && id >= before {
				continue
			}
			if len(rows) == livePageSize {
				next = rows[len(rows)-1]["id"].(string)
				break
			}
			rows = append(rows, map[string]any{"id": id, "received_at": "2026-12-24T12:00:00.5Z", "event": "e" + id, "origin": "player", "build_id": "b", "version": "1.2", "platform": "linux", "payload": "{}"})
		}
		data := map[string]any{"events": rows}
		if next != "" {
			data["next"] = next
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
	}))
	t.Cleanup(srv.Close)
	return map[string]string{"BLAZIUM_BEARER_TOKEN": "dev-login", "BLAZIUM_GAME_UID": "g1", "BLAZIUM_API_URL": srv.URL + "/api/v1"}, asked
}

func upTo(events []int, last int) []int {
	for len(events) < last {
		events = append(events, len(events)+1)
	}
	return events
}

// follow runs live for some turns and returns what it printed.
func follow(t *testing.T, env map[string]string, show, turns int) (string, error) {
	t.Helper()
	var out strings.Builder
	oldOut, oldErr := stdout, stderr
	stdout, stderr = &out, &out
	defer func() { stdout, stderr = oldOut, oldErr }()
	c := NewBearerClient(env["BLAZIUM_API_URL"], env["BLAZIUM_BEARER_TOKEN"], "g1")
	err := liveEvents(context.Background(), c, "g1", &liveFlags{show: show}, func(_ context.Context, d time.Duration) bool {
		if d != livePoll {
			t.Errorf("waited %s", d)
		}
		turns--
		return turns > 0
	})
	return out.String(), err
}

func names(out string) (all []string) {
	for _, word := range strings.Fields(out) {
		if len(word) == 7 && word[0] == 'e' && word[1] == '0' {
			all = append(all, word)
		}
	}
	return all
}

func TestAnalyticsLivePrintsEachEventOnce(t *testing.T) {
	env, _ := liveServer(t, func(turn int, events []int) ([]int, int) {
		switch turn {
		case 1:
			return upTo(events, 20), 0
		case 3:
			return events, http.StatusServiceUnavailable
		case 4:
			return upTo(events, 140), 0 // more than one page
		}
		return events, 0
	})
	out, err := follow(t, env, 3, 5)
	if err != nil {
		t.Fatal(err)
	}
	got := names(out)
	if len(got) != 123 {
		t.Fatalf("%d lines:\n%s", len(got), out)
	}
	for i, name := range got {
		if want := fmt.Sprintf("e%06d", 18+i); name != want {
			t.Fatalf("line %d is %s, not %s", i, name, want)
		}
	}
	if !strings.Contains(out, "2026-12-24 12:00:00  e000018  player  1.2 linux\n") || !strings.Contains(out, "Trying again") || strings.Contains(out, "left out") {
		t.Error(out)
	}
}

func TestAnalyticsLiveSaysWhenEventsAreLeftOut(t *testing.T) {
	env, asked := liveServer(t, func(turn int, events []int) ([]int, int) { return upTo(events, 1+(turn-1)*400), 0 })
	out, err := follow(t, env, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(names(out)); n != liveCatchUp*livePageSize || !strings.Contains(out, "Some are left out") {
		t.Errorf("%d lines in\n%s", n, out)
	}
	if len(*asked) != 1+liveCatchUp {
		t.Errorf("asked %d times", len(*asked))
	}
}

func TestAnalyticsLiveStartsWithASilentGame(t *testing.T) {
	env, _ := liveServer(t, func(turn int, events []int) ([]int, int) { return upTo(events, (turn-1)*2), 0 })
	out, err := follow(t, env, 10, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(out), " "); got != "e000001 e000002 e000003 e000004" {
		t.Error(got)
	}
}

func TestAnalyticsLiveOnce(t *testing.T) {
	env, asked := liveServer(t, func(_ int, events []int) ([]int, int) { return upTo(events, 4), 0 })
	out, err := runCLI(t, env, "analytics", "live", "--once", "--show", "2", "--event", "level_end", "--origin", "players", "--sent-via", "app", "--json")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var last map[string]any
	if len(lines) != 2 || json.Unmarshal([]byte(lines[1]), &last) != nil || last["id"] != "000004" {
		t.Errorf("printed\n%s", out)
	}
	if got := (*asked)[0].Encode(); got != "event=level_end&limit=50&origin=players&sent_via=app" {
		t.Error(got)
	}
}

func TestAnalyticsLiveStopsWhenRefused(t *testing.T) {
	env, _ := liveServer(t, func(int, []int) ([]int, int) { return nil, http.StatusForbidden })
	_, err := runCLI(t, env, "analytics", "live")
	if err == nil || !strings.Contains(err.Error(), "mcp:analytics.read") {
		t.Error(err)
	}
	env["BLAZIUM_BEARER_TOKEN"] = ""
	if _, err = runCLI(t, env, "analytics", "live"); err == nil || !strings.Contains(err.Error(), "Nothing was sent") {
		t.Error(err)
	}
}

func TestLiveLineIsSafeOnATerminal(t *testing.T) {
	line := liveLine(map[string]any{"event": "a\x1b[31m\nb", "origin": "developer", "own_run": true, "schema_problem": "level is missing", "payload": `{"x":1}`, "received_at": "2026-12-24T12:00:00Z"})
	if strings.ContainsAny(line, "\x1b\n") {
		t.Errorf("%q", line)
	}
	for _, part := range []string{"developer (yours)", "no build", "does not fit: level is missing", `{"x":1}`} {
		if !strings.Contains(line, part) {
			t.Errorf("no %q in %s", part, line)
		}
	}
}
