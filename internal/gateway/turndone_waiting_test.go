package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// waitingFollowed has turns watched for the agent stopping on its user: each
// said on the channel returned. The done alert stays as the test set it.
func waitingFollowed(t *testing.T) chan TurnWait {
	t.Helper()
	asks := make(chan TurnWait, 8)
	oldSay, oldOn := TurnWaiting, turnWaitOn
	TurnWaiting = func(w TurnWait) { asks <- w }
	turnWaitOn = func() bool { return true }
	t.Cleanup(func() { TurnWaiting, turnWaitOn = oldSay, oldOn })
	return asks
}

// noWait fails when a turn is said stopped on its user within a while.
func noWait(t *testing.T, asks chan TurnWait, why string) {
	t.Helper()
	select {
	case w := <-asks:
		t.Fatalf("%s: a turn was said stopped on its user: %+v", why, w)
	case <-time.After(4 * turnQuiet):
	}
}

func gotWait(t *testing.T, asks chan TurnWait) TurnWait {
	t.Helper()
	select {
	case w := <-asks:
		return w
	case <-time.After(10 * time.Second):
		t.Fatal("the turn was never said stopped on its user")
	}
	return TurnWait{}
}

// askBlock is an Anthropic tool_use block starting, as Anthropic's stream
// sends one and as magpie's own writer does (a map's keys in order).
const askBlock = `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"%s","input":{}}}`

// A turn stopped on its user is told to the app, once for each ask: Claude
// Code's reply calls AskUserQuestion, then nothing comes. The agent, its
// session and its folder are told. An answer sends the turn on, and the
// turn's end is said as before, its length running over the wait. A plan
// to approve (ExitPlanMode) is told as one.
func TestTurnWaitingSaidWhenTheAgentAsks(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	var tool atomic.Value // the tool the next reply calls, "" for none
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		ev := []string{"event: message_start", `data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m1","content":[],"stop_reason":null,"usage":{"input_tokens":9,"output_tokens":1}}}`}
		if name, _ := tool.Load().(string); name != "" {
			ev = append(ev, "event: content_block_start", "data: "+strings.Replace(askBlock, "%s", name, 1),
				"event: content_block_delta", `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
				"event: content_block_stop", `data: {"type":"content_block_stop","index":0}`,
				"event: message_delta", `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}}`)
		} else {
			ev = append(ev, "event: content_block_start", `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				"event: content_block_delta", `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`,
				"event: content_block_stop", `data: {"type":"content_block_stop","index":0}`,
				"event: message_delta", `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}}`)
		}
		io.WriteString(w, sse(ev...)+"event: message_stop\n"+`data: {"type":"message_stop"}`+"\n\n")
	}))
	defer srv.Close()
	if err := provider.Save(provider.Provider{ID: "plan", Name: "Plan", Anthropic: srv.URL, Models: []string{"m1"}, Key: "k"}); err != nil {
		t.Fatal(err)
	}
	s := New()
	// tools: as Claude Code's own turns offer them; a helper's request
	// (2.1.263: "tools":[] beside the first turn's) names none
	send := func(calls, tools string) {
		t.Helper()
		tool.Store(calls)
		body := `{"model":"plan/m1","stream":true,"max_tokens":100,"system":"You are Claude Code.\n - Primary working directory: /Users/u/work/magpie\n","messages":[{"role":"user","content":"hi"}]`
		if tools != "" {
			body += `,"tools":[{"name":"Bash","description":"run","input_schema":{"type":"object"}}]`
		}
		req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body+"}"))
		req.Header.Set("anthropic-version", "2023-06-01")
		req.Header.Set("Authorization", "Bearer "+TokenFor("claude"))
		req.Header.Set("X-Claude-Code-Session-Id", "cc-s1")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	lead := func(calls string) { send(calls, "tools") }
	helper := func() { send("", "") } // a title, a check on the prompt
	ends, _ := turnsFollowed(t, time.Nanosecond)
	asks := waitingFollowed(t)

	lead("AskUserQuestion")
	w := gotWait(t, asks)
	if w.Agent != "claude" || w.Session != "cc-s1" || w.Folder != "/Users/u/work/magpie" || w.Plan {
		t.Fatalf("ask %+v", w)
	}
	noWait(t, asks, "said once for the ask")
	noEnd(t, ends, "an ask is no turn's end")
	// the user answers: the turn goes on and ends as before
	lead("")
	e := gotEnd(t, ends)
	if e.Session != "cc-s1" {
		t.Fatalf("end %+v", e)
	}
	noWait(t, asks, "nothing waits once answered")

	lead("ExitPlanMode")
	if w := gotWait(t, asks); !w.Plan || w.Agent != "claude" {
		t.Fatalf("plan %+v", w)
	}
	lead("")

	// a tool the user has nothing to do with stops nobody; a helper's
	// request in the same session while the lead runs that tool ends
	// no turn, and nor does the helper's reply
	lead("Bash")
	noWait(t, asks, "after a tool call")
	helper()
	noEnd(t, ends, "a helper's reply while the lead runs a tool")
	lead("")

	// the lead goes on before the ask is noticed (the ask was answered or
	// refused for it at once): nothing is said. A helper's request in the
	// while, on the same session, changes nothing: the ask is still said,
	// and the helper's reply no end.
	old := turnQuiet
	turnQuiet = 300 * time.Millisecond
	lead("AskUserQuestion")
	helper()
	if w := gotWait(t, asks); w.Plan || w.Agent != "claude" {
		t.Fatalf("ask beside a helper: %+v", w)
	}
	noEnd(t, ends, "the helper's reply beside an ask")
	lead("AskUserQuestion")
	lead("")
	noWait(t, asks, "the lead went on at once")
	turnQuiet = old
}

// Claude Code's helper in its conversation's session is told by its
// offering no tools; any other request offers theirs.
func TestClaudeHelper(t *testing.T) {
	for _, c := range []struct {
		agent, body string
		helper      bool
	}{
		{"claude", `{"model":"m","tools":[{"name":"Bash"}],"messages":[]}`, false},
		{"claude", `{"model":"m","max_tokens":32000,"tools":[],"messages":[]}`, true},                  // 2.1.263's, beside the first turn's request
		{"claude", `{"model":"m","max_tokens":512,"messages":[]}`, true},                               // a title's
		{"claude", `{"model":"m","messages":[{"role":"user","content":"say \"tools\":[{}\""}]}`, true}, // a string's mention is no list
		{"codex", `{"model":"m","input":[]}`, false},
		{"other", `{"model":"m","messages":[]}`, false},
	} {
		if got := claudeHelper(c.agent, []byte(c.body)); got != c.helper {
			t.Errorf("%s %s: helper %v, want %v", c.agent, c.body, got, c.helper)
		}
	}
}

// Only an agent the gateway knows the ask tools of is told stopped on its
// user: a tool of another agent's named the same is its own tool. With the
// alert off nothing is watched, and with the done alert off too the turn is
// still watched for the ask alone.
func TestTurnWaitingForTheAgentsThatAsk(t *testing.T) {
	ends, _ := turnsFollowed(t, 0) // the done alert off: 0 says none
	var ts turns
	scan := func(reply string) *toolScan {
		var s toolScan
		s.add([]byte(reply))
		return &s
	}
	opencode := &Route{turn: true, Agent: "opencode", Session: "o1", tools: scan("data: " + strings.Replace(askBlock, "%s", "AskUserQuestion", 1))}
	ts.begin(opencode, time.Now())
	ts.end(opencode, false, time.Now())
	if len(ts.m) != 0 {
		t.Fatalf("followed with nothing asked for: %+v", ts.m)
	}
	asks := waitingFollowed(t)
	ts.begin(opencode, time.Now())
	ts.end(opencode, false, time.Now())
	noWait(t, asks, "another agent's tool of that name")

	codex := &Route{turn: true, Agent: "codex", Session: "c1", dirOf: func() string { return "/home/u/proj" }, tools: scan(`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"request_user_input","arguments":""}}`)}
	ts.begin(codex, time.Now())
	ts.end(codex, false, time.Now())
	if w := gotWait(t, asks); w.Agent != "codex" || w.Plan || w.Folder != "/home/u/proj" {
		t.Fatalf("ask %+v", w)
	}
	noEnd(t, ends, "the done alert is off")
}

// An ask that failed is no stop on the user: the agent asks again or gives
// up, and is told so itself.
func TestTurnWaitingNotWhenTheAskFailed(t *testing.T) {
	asks := waitingFollowed(t)
	turnsFollowed(t, 0)
	var ts turns
	failed := &Route{turn: true, Agent: "claude", Session: "s", Status: 502, tools: &toolScan{saw: true, ask: 1}}
	ts.begin(failed, time.Now())
	ts.end(failed, false, time.Now())
	noWait(t, asks, "the ask's reply failed")
}

// With the alert off a turn's end is watched as before, and no stop on the
// user is said, whatever the reply called.
func TestTurnWaitingOffSaysNothing(t *testing.T) {
	ends, _ := turnsFollowed(t, time.Nanosecond)
	asks := make(chan TurnWait, 8)
	oldSay, oldOn := TurnWaiting, turnWaitOn
	TurnWaiting = func(w TurnWait) { asks <- w }
	turnWaitOn = func() bool { return false }
	t.Cleanup(func() { TurnWaiting, turnWaitOn = oldSay, oldOn })
	var ts turns
	ask := &Route{turn: true, Agent: "claude", Session: "s", tools: &toolScan{saw: true, ask: 1}}
	ts.begin(ask, time.Now())
	ts.end(ask, false, time.Now())
	noWait(t, asks, "the alert is off")
	noEnd(t, ends, "an ask is no turn's end")
	final := &Route{turn: true, Agent: "claude", Session: "s", tools: &toolScan{}}
	ts.begin(final, time.Now())
	ts.end(final, true, time.Now())
	gotEnd(t, ends)
}

// The tool a reply asks its user with is read from the reply in each wire
// format the gateway sends an agent, split anywhere, and never from a
// string that only mentions one.
func TestToolScanAsk(t *testing.T) {
	for _, c := range []struct {
		name, body string
		ask        int // 1 + askNames' place, 0 for none
	}{
		{"anthropic's stream", "event: content_block_start\ndata: " + strings.Replace(askBlock, "%s", "AskUserQuestion", 1), 1},
		{"magpie's writer", `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","input":{},"name":"ExitPlanMode"}}`, 2},
		{"responses", `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"request_user_input","arguments":"{}"}}`, 3},
		{"codex's async ask returns at once", `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"request_user_input_async","arguments":""}}`, 0},
		{"a tool of the user's own", "event: content_block_start\ndata: " + strings.Replace(askBlock, "%s", "Bash", 1), 0},
		{"escaped in text", `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"call \"name\":\"AskUserQuestion\" yourself"}}`, 0},
	} {
		for _, at := range []int{0, 1, 17, len(c.body) / 2, len(c.body) - 3} {
			var s toolScan
			at = min(max(at, 0), len(c.body))
			s.add([]byte(c.body[:at]))
			s.add([]byte(c.body[at:]))
			if s.ask != c.ask || c.ask > 0 && !s.called() {
				t.Errorf("%s split at %d: ask %d, want %d", c.name, at, s.ask, c.ask)
			}
		}
	}
	// the ask comes after another tool call in the same reply
	var s toolScan
	s.add([]byte("event: content_block_start\ndata: " + strings.Replace(askBlock, "%s", "Bash", 1)))
	if s.ask != 0 {
		t.Fatalf("Bash read as an ask: %d", s.ask)
	}
	s.add([]byte("\n\nevent: content_block_start\ndata: " + strings.Replace(askBlock, "%s", "ExitPlanMode", 1)))
	if s.ask != 2 {
		t.Fatalf("the ask after another tool call: %d", s.ask)
	}
	var none *toolScan
	if none.asked() != 0 {
		t.Fatal("a nil scan saw an ask")
	}
}
