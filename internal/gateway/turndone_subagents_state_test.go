package gateway

import (
	"slices"
	"testing"
	"time"
)

// subsQuietFor has a subagent between two requests at work for stale after
// a reply that asked it to run a tool, and for retry after one that failed,
// in a test.
func subsQuietFor(t *testing.T, stale, retry time.Duration) {
	t.Helper()
	oldStale, oldRetry := subStale, subRetry
	subStale, subRetry = stale, retry
	t.Cleanup(func() { subStale, subRetry = oldStale, oldRetry })
}

// aLead and aSub are the routes of a turn's lead and of its subagent id in
// a test.
func aLead() *Route { return &Route{turn: true, Agent: "claude", Session: "s"} }

func aSub(id string) *Route { return &Route{Agent: "claude", Session: "s", turnSub: id} }

// A subagent the lead set going outlives the lead's last reply: the turn is
// said done when the last of them is, and its length runs to then. One
// between two requests, running a tool, is still at work, and the lead
// woken meanwhile (a new prompt) goes on beside it.
func TestTurnDoneWaitsForBackgroundSubagents(t *testing.T) {
	ends, _ := turnsFollowed(t, time.Minute)
	subsQuietFor(t, time.Hour, time.Hour)
	var ts turns
	t0 := time.Now().Add(-10 * time.Minute)
	ts.begin(aLead(), t0)
	ts.end(aLead(), false, t0.Add(time.Minute)) // its reply set a subagent going
	ts.begin(aSub("agent-1"), t0.Add(time.Minute))
	ts.begin(aLead(), t0.Add(time.Minute+2*time.Second))
	ts.end(aLead(), true, t0.Add(time.Minute+5*time.Second)) // "started in the background"
	noEnd(t, ends, "a subagent's request still in flight")
	ts.end(aSub("agent-1"), false, t0.Add(3*time.Minute)) // it runs the tool its reply called
	noEnd(t, ends, "a subagent running a tool")
	// the lead is woken while the subagent is still in that tool
	ts.begin(aLead(), t0.Add(4*time.Minute))
	ts.end(aLead(), true, t0.Add(4*time.Minute+30*time.Second))
	noEnd(t, ends, "the subagent still running its tool after the lead went on")
	ts.begin(aSub("agent-1"), t0.Add(5*time.Minute))
	ts.end(aSub("agent-1"), true, t0.Add(6*time.Minute))
	if e := gotEnd(t, ends); e.Took != 6*time.Minute {
		t.Fatalf("end %+v, want the turn to run to the subagent's last reply", e)
	}
	noEnd(t, ends, "said once")
}

// A subagent launched with a slower tool in the same reply is between two
// requests by the time the lead asks again, and is at work as much as one
// in flight: the lead's going on says nothing of it (Claude Code's Agent
// tool returns at once, and its lead asks again while the subagent runs
// its first tool).
func TestTurnDoneSubagentInAToolRunAsTheLeadGoesOn(t *testing.T) {
	ends, _ := turnsFollowed(t, time.Minute)
	subsQuietFor(t, time.Hour, time.Hour)
	var ts turns
	t0 := time.Now().Add(-10 * time.Minute)
	ts.begin(aLead(), t0)
	ts.end(aLead(), false, t0.Add(time.Minute)) // its reply launched the subagent and ran a slower tool
	ts.begin(aSub("agent-1"), t0.Add(time.Minute))
	ts.end(aSub("agent-1"), false, t0.Add(time.Minute+2*time.Second)) // it runs a tool
	ts.begin(aLead(), t0.Add(time.Minute+10*time.Second))             // the slower tool is done
	ts.end(aLead(), true, t0.Add(time.Minute+11*time.Second))
	noEnd(t, ends, "a subagent in a tool's run as its lead went on")
	ts.begin(aSub("agent-1"), t0.Add(5*time.Minute))
	ts.end(aSub("agent-1"), true, t0.Add(6*time.Minute))
	if e := gotEnd(t, ends); e.Took != 6*time.Minute {
		t.Fatalf("end %+v, want the turn to run to the subagent's last reply", e)
	}
	noEnd(t, ends, "said once")
}

// A subagent whose reply failed asks again within seconds or not at all:
// it is given up on subRetry after that, not subStale.
func TestTurnDoneSubagentReplyFailed(t *testing.T) {
	ends, _ := turnsFollowed(t, time.Minute)
	subsQuietFor(t, time.Hour, 16*turnQuiet)
	var ts turns
	t0 := time.Now().Add(-10 * time.Minute)
	ts.begin(aLead(), t0)
	ts.end(aLead(), false, t0.Add(time.Minute))
	failed := aSub("agent-1")
	failed.Status = 502
	ts.begin(failed, t0.Add(time.Minute))
	ts.begin(aLead(), t0.Add(time.Minute+2*time.Second))
	ts.end(aLead(), true, t0.Add(time.Minute+5*time.Second))
	ts.end(failed, false, t0.Add(2*time.Minute))
	noEnd(t, ends, "a subagent's reply failed subRetry ago at most")
	if e := gotEnd(t, ends); e.Took != 2*time.Minute {
		t.Fatalf("end %+v, want the turn said done once the failed subagent is given up on", e)
	}
	noEnd(t, ends, "said once")
}

// A subagent quiet in a tool's run for subStale is given up on: nothing
// else tells one stopped there from one still at work but its lead's next
// request (TestTurnDoneToldOfASubagentByItsLead).
func TestTurnDoneSubagentQuietInAToolRun(t *testing.T) {
	ends, _ := turnsFollowed(t, time.Minute)
	subsQuietFor(t, 16*turnQuiet, time.Hour)
	var ts turns
	t0 := time.Now().Add(-10 * time.Minute)
	ts.begin(aLead(), t0)
	ts.end(aLead(), false, t0.Add(time.Minute))
	ts.begin(aSub("agent-1"), t0.Add(time.Minute))
	ts.end(aSub("agent-1"), false, t0.Add(time.Minute+time.Second)) // it runs a tool
	ts.begin(aLead(), t0.Add(time.Minute+time.Second+100*time.Millisecond))
	ts.end(aLead(), true, t0.Add(time.Minute+time.Second+300*time.Millisecond))
	noEnd(t, ends, "a subagent quiet in a tool's run for less than subStale")
	if e := gotEnd(t, ends); e.Took != time.Minute+time.Second+300*time.Millisecond {
		t.Fatalf("end %+v, want the turn said done once the quiet subagent is given up on", e)
	}
	noEnd(t, ends, "said once")
}

// The lead's next request may say a subagent stopped (a Claude Code task
// notification, taskNoticesIn): it is let go of at once, whatever its last
// reply looked like and however long ago, and the turn's end still waits
// for any other at work.
func TestTurnDoneLetsGoOfANotifiedSubagent(t *testing.T) {
	ends, _ := turnsFollowed(t, time.Minute)
	subsQuietFor(t, time.Hour, time.Hour)
	var ts turns
	t0 := time.Now().Add(-10 * time.Minute)
	ts.begin(aLead(), t0)
	ts.end(aLead(), false, t0.Add(time.Minute))
	ts.begin(aSub("agent-1"), t0.Add(time.Minute))
	ts.end(aSub("agent-1"), false, t0.Add(time.Minute+time.Second)) // stopped in a tool's run
	ts.begin(aSub("agent-2"), t0.Add(time.Minute+time.Second))
	ts.end(aSub("agent-2"), false, t0.Add(time.Minute+2*time.Second))
	woken := aLead()
	woken.noticesOf = func() []string { return []string{"agent-1"} }
	ts.begin(woken, t0.Add(2*time.Minute)) // the lead is woken: agent-1 stopped
	ts.end(woken, true, t0.Add(2*time.Minute+30*time.Second))
	noEnd(t, ends, "the other subagent still at work")
	again := aLead()
	again.noticesOf = func() []string { return []string{"agent-1", "agent-2"} }
	ts.begin(again, t0.Add(3*time.Minute))
	ts.end(again, true, t0.Add(3*time.Minute+30*time.Second))
	if e := gotEnd(t, ends); e.Took != 3*time.Minute+30*time.Second {
		t.Fatalf("end %+v, want the turn done with the lead's reply to the last notification", e)
	}
	noEnd(t, ends, "said once")
}

// A subagent's request with no turn of a lead above it (never begun, or
// its end already said) is no turn: nothing is kept, and nothing is said.
func TestTurnDoneSubagentOfAnUnfollowedTurn(t *testing.T) {
	ends, _ := turnsFollowed(t, time.Minute)
	var ts turns
	ts.begin(aSub("agent-1"), time.Now())
	ts.end(aSub("agent-1"), true, time.Now())
	noEnd(t, ends, "a subagent with no turn of a lead above it")
	if len(ts.m) != 0 {
		t.Fatalf("kept: %+v", ts.m)
	}
}

// The subagents a lead's request says stopped are read from Claude Code's
// task notifications, in the bytes Claude Code 2.1.263 sends a woken lead
// (from a real run): a block with the subagent's task-id, the
// x-claude-code-agent-id of its requests, and a status that ends its task.
// One that goes on is not, nor a block left open.
func TestTaskNoticesIn(t *testing.T) {
	const files = `/private/tmp/claude-501/-private-var-folders-hg-sc5pr5ts1ys2hg6xb9qtj9x80000gn-T-TestLiveClaudeCodeTurnDone2525892785-003-project/77ea9d1d-3cbe-47eb-9dcd-08abb491a840/tasks/`
	const note = `\n<note>A task-notification fires each time this agent stops with no live background children of its own. The user can send it another message and resume it, so the same task-id may notify more than once.</note>\n`
	failed := `<task-notification>\n<task-id>ae57d6f0ad096d445</task-id>\n<tool-use-id>toolu_a</tool-use-id>\n<output-file>` + files + `ae57d6f0ad096d445.output</output-file>\n<status>failed</status>\n<summary>Agent \"Long subagent\" failed: Agent terminated early due to an API error: API Error: 400 (HTTP 400, invalid_request_error)</summary>\n` + note + `</task-notification>`
	completed := `<task-notification>\n<task-id>ab41e6c45c9ec36b0</task-id>\n<tool-use-id>toolu_b</tool-use-id>\n<output-file>` + files + `ab41e6c45c9ec36b0.output</output-file>\n<status>completed</status>\n<summary>Agent \"Short subagent\" finished</summary>\n` + note + `<result>B finished.</result>\n<usage><subagent_tokens>29</subagent_tokens><tool_uses>1</tool_uses><duration_ms>3072</duration_ms></usage>\n</task-notification>`
	running := `<task-notification>\n<task-id>bookzvqos</task-id>\n<tool-use-id>toolu_sleep_fg</tool-use-id>\n<status>running</status>\n<summary>wait as the helper asks</summary>\n</task-notification>`
	said := func(text string) string { return `{"role":"user","content":[{"type":"text","text":"` + text + `"}]}` }
	asSent := said(completed)
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"a finished subagent", asSent, []string{"ab41e6c45c9ec36b0"}},
		{"a failed subagent", said(failed), []string{"ae57d6f0ad096d445"}},
		{"both, and one still going", asSent + `,` + said(running) + `,` + said(failed), []string{"ab41e6c45c9ec36b0", "ae57d6f0ad096d445"}},
		{"none", `{"role":"user","content":"no subagents here"}`, nil},
		{"a block left open", `<task-notification>\n<task-id>a1</task-id>\n<status>completed</status>`, nil},
	} {
		body := `{"model":"live/claude-live","messages":[{"role":"user","content":"delegate the work"},` + c.body + `]}`
		if got := taskNoticesIn([]byte(body)); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
