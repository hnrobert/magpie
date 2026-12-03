package gateway

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// turnHeld is a request the stand-in holds: it says so on arrived, and answers
// once release is closed.
type turnHeld struct {
	arrived, release chan struct{}
}

// beside sends ask, a subagent's request that the stand-in holds, and then
// lead's, the request its lead sends beside it; both answered once ask is
// released. A request that never reaches the stand-in is returned as it
// failed.
func beside(t *testing.T, hold *atomic.Pointer[turnHeld], ask, lead func() error) error {
	t.Helper()
	h := &turnHeld{arrived: make(chan struct{}), release: make(chan struct{})}
	hold.Store(h)
	answered := make(chan error, 1)
	go func() { answered <- ask() }()
	select {
	case <-h.arrived:
	case err := <-answered:
		return err
	}
	err := lead()
	close(h.release)
	if askErr := <-answered; err == nil {
		err = askErr
	}
	return err
}

// turnChatReply is a Chat stream that calls a tool when call, and one that only
// speaks otherwise, as TestTurnDoneSaidAtTheTurnsEnd's.
func turnChatReply(w http.ResponseWriter, call bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	if call {
		io.WriteString(w, `data: {"id":"c1","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"Bash","arguments":"{\"command\":\"ls\"}"}}]}}]}`+"\n\n")
		io.WriteString(w, `data: {"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n")
	} else {
		io.WriteString(w, `data: {"id":"c2","choices":[{"index":0,"delta":{"role":"assistant","content":"done"}}]}`+"\n\n")
		io.WriteString(w, `data: {"id":"c2","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
	}
	io.WriteString(w, "data: [DONE]\n\n")
}

// A subagent is no turn of its own, and its last reply is no end of its
// lead's. One the lead waits on, running the tool that is the subagent,
// ends nothing. One the lead set going in the background keeps the lead's
// turn from being done while it is at work, in flight or running a tool,
// and the turn is said done once its last reply is in. Through the
// gateway, Chat relayed as OpenCode sends it and Anthropic translated to
// Chat as Claude Code sends it, with the headers of TestPluginToldTheSession:
// Claude Code's subagent on its lead's session by x-claude-code-agent-id,
// OpenCode 1's on a session of its own with x-opencode-parent-session-id,
// OpenCode 2's on its lead's session.
func TestTurnDoneSubagentIsItsLeads(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	var tool atomic.Bool              // whether the next reply calls a tool
	var hold atomic.Pointer[turnHeld] // the next request, held until released
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := tool.Load() // as it arrives: what its sender asked, not a later one
		if h := hold.Swap(nil); h != nil {
			close(h.arrived)
			<-h.release
		}
		turnChatReply(w, call)
	}))
	defer srv.Close()
	if err := provider.Save(provider.Provider{ID: "plan", Name: "Plan", Chat: srv.URL + "/v1", Models: []string{"m1"}, Key: "k"}); err != nil {
		t.Fatal(err)
	}
	s := New()
	send := func(path, body string, headers map[string]string, calls bool) error {
		tool.Store(calls)
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			return fmt.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return nil
	}
	chat := `{"model":"plan/m1","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	messages := `{"model":"plan/m1","stream":true,"max_tokens":100,"system":"You are Claude Code.\n - Primary working directory: /Users/u/work/magpie\n","messages":[{"role":"user","content":"hi"}]}`
	for _, c := range []struct {
		name, path, body, session string
		lead, sub                 map[string]string
	}{
		{"claude code", "/v1/messages", messages, "cc-s1",
			map[string]string{"anthropic-version": "2023-06-01", "X-Claude-Code-Session-Id": "cc-s1"},
			map[string]string{"anthropic-version": "2023-06-01", "X-Claude-Code-Session-Id": "cc-s1", "X-Claude-Code-Agent-Id": "agent-7"}},
		{"opencode 1", "/v1/chat/completions", chat, "ses_root",
			map[string]string{"User-Agent": "opencode/1.19.6 ai-sdk/provider-utils/4.0.23 runtime/bun/1.4.4",
				"x-opencode-session-id": "ses_root", "x-session-affinity": "ses_root", "x-session-id": "ses_root"},
			map[string]string{"User-Agent": "opencode/1.19.6 ai-sdk/provider-utils/4.0.23 runtime/bun/1.4.4",
				"x-opencode-session-id": "ses_child", "x-opencode-parent-session-id": "ses_root", "x-parent-session-id": "ses_root",
				"x-session-affinity": "ses_child", "x-session-id": "ses_child"}},
		{"opencode 2", "/v1/chat/completions", chat, "ses_root",
			map[string]string{"User-Agent": "opencode/latest/2.3.2/cli",
				"x-opencode-session": "ses_root", "x-opencode-session-id": "ses_root", "x-session-affinity": "ses_root", "x-session-id": "ses_root"},
			map[string]string{"User-Agent": "opencode/latest/2.3.2/cli",
				"x-opencode-session": "ses_root", "x-opencode-session-id": "ses_child", "x-opencode-parent-session-id": "ses_root",
				"x-parent-session-id": "ses_root", "x-session-affinity": "ses_root", "x-session-id": "ses_root"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ends, _ := turnsFollowed(t, time.Nanosecond)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}

			// the lead waits on the subagent: the tool its reply called
			must(send(c.path, c.body, c.lead, true))
			must(send(c.path, c.body, c.sub, false)) // the subagent's last reply
			noEnd(t, ends, "after a subagent's last reply, its lead still waiting")
			must(send(c.path, c.body, c.lead, false))
			if e := gotEnd(t, ends); e.Session != c.session {
				t.Fatalf("end %+v, want session %s", e, c.session)
			}
			noEnd(t, ends, "said once")

			// the lead sets the subagent going in the background: its first
			// request is still in flight as the lead's last reply ends, and
			// then asks it to run a tool
			must(send(c.path, c.body, c.lead, true))
			must(beside(t, &hold, func() error { return send(c.path, c.body, c.sub, true) },
				func() error { return send(c.path, c.body, c.lead, false) }))
			noEnd(t, ends, "a subagent at work behind its lead's last reply")
			must(send(c.path, c.body, c.sub, false))
			if e := gotEnd(t, ends); e.Session != c.session {
				t.Fatalf("end %+v, want session %s", e, c.session)
			}
			noEnd(t, ends, "said once")
		})
	}
}

// The same for Codex signed in with ChatGPT, whose spawned subagents
// (x-openai-subagent: collab_spawn) work on a thread of their own under
// the root's session, as TestPluginToldTheSession has their headers.
func TestTurnDoneCodexSubagentIsItsLeads(t *testing.T) {
	setup(t, provider.Chat, &fake{t: t})
	var tool atomic.Bool
	var hold atomic.Pointer[turnHeld]
	chatgpt(t, func(w http.ResponseWriter, r *http.Request) {
		call := tool.Load()
		if h := hold.Swap(nil); h != nil {
			close(h.arrived)
			<-h.release
		}
		w.Header()["Content-Type"] = nil // as the ChatGPT backend sends it
		item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}`
		if call {
			item = `{"type":"function_call","name":"shell","call_id":"c1","arguments":"{}"}`
		}
		io.WriteString(w, sse(
			`data: {"type":"response.created","response":{"id":"r1"}}`,
			`data: {"type":"response.output_item.done","item":`+item+`}`,
			`data: {"type":"response.completed","response":{"id":"r1","status":"completed","usage":{"input_tokens":9,"output_tokens":2}}}`))
	})
	ends, _ := turnsFollowed(t, time.Nanosecond)
	s := New()
	post := func(headers map[string]string, calls bool) error {
		tool.Store(calls)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", CodexPath+"/responses", strings.NewReader(`{"model":"gpt-5.5","stream":true,"input":[
		  {"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/home/u/proj</cwd>\n</environment_context>"}]}]}`))
		req.Header.Set("Authorization", "Bearer chatgpt-token")
		req.Header.Set("chatgpt-account-id", "acct-1")
		req.Header.Set("session-id", "codex-root")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			return fmt.Errorf("%d %s", rec.Code, rec.Body)
		}
		return nil
	}
	lead := map[string]string{"thread-id": "codex-root", "x-codex-window-id": "codex-root:0"}
	sub := map[string]string{"thread-id": "codex-child-1", "x-codex-parent-thread-id": "codex-root",
		"x-openai-subagent": "collab_spawn", "x-codex-window-id": "codex-child-1:0",
		"x-codex-turn-metadata": `{"session_id":"codex-root","thread_id":"codex-child-1"}`}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must(post(lead, true)) // its reply spawns a subagent
	must(post(sub, false)) // the subagent's last reply
	noEnd(t, ends, "after a subagent's last reply")
	must(post(lead, false))
	if e := gotEnd(t, ends); e.Session != "codex-root" {
		t.Fatalf("end %+v", e)
	}
	noEnd(t, ends, "said once")

	// the subagent's first request is still in flight as the lead's last
	// reply ends, and then asks it to run a tool
	must(post(lead, true))
	must(beside(t, &hold, func() error { return post(sub, true) }, func() error { return post(lead, false) }))
	noEnd(t, ends, "a subagent at work behind its lead's last reply")
	must(post(sub, false))
	if e := gotEnd(t, ends); e.Session != "codex-root" {
		t.Fatalf("end %+v", e)
	}
	noEnd(t, ends, "said once")
}

// A subagent stopped in a tool's run is told from one at work by its
// lead's next request only: Claude Code wakes the lead with a task
// notification naming it. That request lets the subagent go at once, and
// the turn is done with the lead's reply to it, not subStale later. The
// bytes are Claude Code 2.1.263's, as a real run sent them.
func TestTurnDoneToldOfASubagentByItsLead(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	var tool atomic.Bool // whether the next reply calls a tool
	var hold atomic.Pointer[turnHeld]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := tool.Load()
		if h := hold.Swap(nil); h != nil {
			close(h.arrived)
			<-h.release
		}
		turnChatReply(w, call)
	}))
	defer srv.Close()
	if err := provider.Save(provider.Provider{ID: "plan", Name: "Plan", Chat: srv.URL + "/v1", Models: []string{"m1"}, Key: "k"}); err != nil {
		t.Fatal(err)
	}
	s := New()
	send := func(body string, headers map[string]string, calls bool) error {
		tool.Store(calls)
		req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			return fmt.Errorf("%d %s", rec.Code, rec.Body)
		}
		return nil
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	lead := map[string]string{"anthropic-version": "2023-06-01", "X-Claude-Code-Session-Id": "cc-s1"}
	sub := map[string]string{"anthropic-version": "2023-06-01", "X-Claude-Code-Session-Id": "cc-s1", "X-Claude-Code-Agent-Id": "ae57d6f0ad096d445"}
	first := `{"model":"plan/m1","stream":true,"max_tokens":100,"system":"You are Claude Code.\n - Primary working directory: /Users/u/work/magpie\n","messages":[{"role":"user","content":"hi"}]}`
	// the lead woken: the result of its Agent call, then the notification
	woken := `{"model":"plan/m1","stream":true,"max_tokens":100,"system":"You are Claude Code.\n - Primary working directory: /Users/u/work/magpie\n","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"toolu_a","name":"Agent","input":{"prompt":"read the README"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":"Async agent launched successfully."},{"type":"text","text":"<task-notification>\n<task-id>ae57d6f0ad096d445</task-id>\n<tool-use-id>toolu_a</tool-use-id>\n<output-file>/private/tmp/claude-501/-private-var-folders-hg-sc5pr5ts1ys2hg6xb9qtj9x80000gn-T-TestLiveClaudeCodeTurnDone2525892785-003-project/77ea9d1d-3cbe-47eb-9dcd-08abb491a840/tasks/ae57d6f0ad096d445.output</output-file>\n<status>failed</status>\n<summary>Agent \"Long subagent\" failed: Agent terminated early due to an API error: API Error: 400 Live: the scripted model refuses this request (HTTP 400, invalid_request_error) (error type unknown, HTTP 400, model sent to the API: live/claude-live)</summary>\n<note>A task-notification fires each time this agent stops with no live background children of its own. The user can send it another message and resume it, so the same task-id may notify more than once.</note>\n</task-notification>"}]}]}`

	ends, _ := turnsFollowed(t, time.Nanosecond)
	must(send(first, lead, true))
	must(beside(t, &hold, func() error { return send(first, sub, true) }, func() error { return send(first, lead, false) }))
	noEnd(t, ends, "a subagent stopped in a tool's run, as nothing has told yet")
	must(send(woken, lead, false))
	if e := gotEnd(t, ends); e.Session != "cc-s1" {
		t.Fatalf("end %+v", e)
	}
	noEnd(t, ends, "said once")
}
