package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEventsListAndTail(t *testing.T) {
	var bodies []map[string]any
	polls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Secret-Key") != testSecret {
			t.Errorf("API call missing the deploy key on %s", r.URL.Path)
		}
		if r.URL.Path != "/api/v1/tool/events/poll" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		bodies = append(bodies, in)
		polls++
		w.Header().Set("Content-Type", "application/json")
		ev := func(id, cur string) map[string]any {
			return map[string]any{"eventId": id, "name": "bug.created", "timestamp": "2026-11-29T10:00:00Z", "cursor": cur,
				"data": map[string]any{"bug_uid": id, "os": "linux\x1b[31m"}}
		}
		data := map[string]any{"events": []any{}, "cursor": "c-quiet", "hasMore": false, "nextPollMs": 10000}
		switch {
		case in["name"] == "build.scanned":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"event_error": map[string]any{"code": -32601, "message": "Method not found"}}})
			return
		case in["cursor"] == nil:
			data["events"], data["cursor"], data["hasMore"] = []any{ev("bug_1", "c1")}, "c1", true
		case in["cursor"] == "c1":
			data["events"], data["cursor"] = []any{ev("bug_2", "c2")}, "c2"
		case in["cursor"] == "c2" && polls == 4:
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": map[string]any{"code": 5030, "message": "busy"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
	}))
	defer api.Close()
	c := NewClient(api.URL+"/api/v1", "tok", testSecret)

	events, cursor, err := listEvents(c, "bug.created", "", 2*time.Hour, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || cursor != "c2" {
		t.Fatalf("list = %d events, cursor %q", len(events), cursor)
	}
	if bodies[0]["sinceMs"] != float64((2*time.Hour).Milliseconds()) || bodies[0]["cursor"] != nil || bodies[1]["cursor"] != "c1" || bodies[1]["sinceMs"] != nil {
		t.Fatalf("list requests = %v", bodies)
	}
	if line := eventLine(events[0]); !strings.Contains(line, "bug_uid=bug_1") || strings.Contains(line, "\x1b") || !strings.Contains(line, "cursor=c1") {
		t.Fatalf("line = %q", line)
	}

	_, _, err = listEvents(c, "build.scanned", "", time.Hour, 10)
	if err == nil || !strings.Contains(err.Error(), "-32601") || !strings.Contains(err.Error(), "not turned on") {
		t.Fatalf("events off = %v", err)
	}

	out, restore := capture(t)
	defer restore()
	var waits []time.Duration
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sleep := func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return len(waits) < 3
	}
	polls = 2
	bodies = nil
	if err := tailEvents(ctx, c, "bug.created", "", "c1", sleep); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "bug_2") || !strings.Contains(out.String(), "retrying") {
		t.Fatalf("tail output = %q", out.String())
	}
	if len(waits) != 3 || waits[0] != 10*time.Second || waits[1] != eventMinPoll {
		t.Fatalf("waits = %v", waits)
	}
	if bodies[0]["cursor"] != "c1" || bodies[1]["cursor"] != "c2" || bodies[2]["cursor"] != "c2" {
		t.Fatalf("tail cursors = %v", bodies)
	}
}

func TestEventFlags(t *testing.T) {
	for _, bad := range [][]string{{"--event", "sale.completed"}, {"--game", "../x"}} {
		cmd := *eventsListCmd
		cmd.ResetFlags()
		cmd.Flags().String("event", "bug.created", "")
		cmd.Flags().String("game", "", "")
		if err := cmd.Flags().Parse(bad); err != nil {
			t.Fatal(err)
		}
		if _, _, err := eventFlags(&cmd); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
}

func TestEventFlagsAcceptCrashCreated(t *testing.T) {
	cmd := *eventsListCmd
	cmd.ResetFlags()
	cmd.Flags().String("event", "bug.created", "")
	cmd.Flags().String("game", "", "")
	if err := cmd.Flags().Parse([]string{"--event", "crash.created"}); err != nil {
		t.Fatal(err)
	}
	name, _, err := eventFlags(&cmd)
	if err != nil || name != "crash.created" {
		t.Fatalf("crash.created: %q %v", name, err)
	}
}
