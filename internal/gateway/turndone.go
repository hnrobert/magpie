package gateway

// A turn's end, for the notification that an agent is done (itieniu on X):
// the user sets a long task going and works in another window, and wants
// to hear when it has finished.
//
// The gateway sees only requests, not turns. A turn is the requests one
// agent's session sends from the user's prompt to its last reply: each
// reply that asks the agent to run a tool is followed by another request
// once the tool has run, and the last reply asks for none. So a session's
// turn is done when a reply that called no tool has ended, nothing of the
// session is going, and nothing more came for turnQuiet after it. A
// request magpie makes itself (System One, titles answered here) and one
// an agent makes on the side (Kind: titles, compaction …) aren't the
// turn's.
//
// Nor is a subagent's request a turn of its own: a subagent's last reply
// is not its lead's, and one the lead set going outlives the lead's last
// reply (Claude Code's Agent tool returns at once, and wakes the lead
// again as each subagent finishes). A subagent's requests are kept under
// the turn of the lead they are of, as its agent names them apart
// (turnPart), and the lead's turn is done once its own last reply called
// no tool, nothing of it is going, and no subagent of its session is at
// work: one is with a request in flight, for subStale after a reply that
// asked it to run a tool, and for subRetry after one that failed. A reply
// that called no tool ends the subagent's run, and so does the lead's
// next request saying it stopped (taskNoticesIn).
//
// A turn may stop on the user rather than end (#2335): its last reply
// calls the tool the agent asks with (askNames: Claude Code's
// AskUserQuestion and ExitPlanMode, Codex's request_user_input) and
// nothing comes after it. Such a stop is told apart (TurnWaiting), once
// for each ask, after turnQuiet: answered, the agent sends its next
// request at once.

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/usage"
)

// TurnEnd is a turn that ran at least as long as Settings' TurnDoneAlert.
type TurnEnd struct {
	Agent   string // magpie's id for it: claude, codex, opencode …
	Session string // the agent's session id, "" when it sends none
	Folder  string // the folder it says it works in, "" when it doesn't
	Took    time.Duration
}

// TurnDone is told of each such turn; set by the app, which notifies.
// Nil (magpie serve, the CLI) has turns not followed at all.
var TurnDone func(TurnEnd)

// TurnWait is an agent's turn stopped on its user: its last reply asked a
// question (Plan false) or put a plan to approve (Plan true), and nothing
// of the turn came after it for turnQuiet.
type TurnWait struct {
	Agent   string // magpie's id for it: claude, codex …
	Session string // the agent's session id, "" when it sends none
	Folder  string // the folder it says it works in, "" when it doesn't
	Plan    bool
}

// TurnWaiting is told of each turn stopped on its user, once for each
// ask; set by the app, which notifies. Nil has no turn watched for it.
var TurnWaiting func(TurnWait)

// turnWaitOn says whether turns are watched for the agent stopping on its
// user: the app asks for it, and Settings' TurnWaitAlert is on.
var turnWaitOn = func() bool { return TurnWaiting != nil && settings.Shared().TurnWaitAlert }

// turnQuiet is how long after a reply that called no tool nothing more of
// its session comes before its turn is done: an agent sends its next
// request at once, the reply's own follow-ups (a title, a suggestion)
// within a second or two.
var turnQuiet = 4 * time.Second

// turnAfter is how long a turn runs before its end is said; 0 says none.
var turnAfter = func() time.Duration {
	if TurnDone == nil {
		return 0
	}
	return time.Duration(settings.Shared().TurnDoneAlert) * time.Second
}

// turnStale: a session with nothing for this long starts its next turn
// over, whatever its last request was (a reply read wrong as calling a
// tool, an agent closed mid-turn)
const turnStale = 30 * time.Minute

// subStale is how long after a subagent's last reply, one that asked it to
// run a tool, it is still at work: a tool may run for minutes. A subagent
// stopped in a tool's run (it was closed, its task stopped) is told from
// one at work only by the lead's next request naming it (taskNoticesIn),
// and without that holds its lead's end no longer than this.
var subStale = 5 * time.Minute

// subRetry is how long after a subagent's reply failed it is still at
// work: an agent asks again within seconds of a failure, or not at all.
var subRetry = 30 * time.Second

type turnState struct {
	start, last time.Time
	going       int
	folder      string
	agent       string
	session     string
	timer       *time.Timer
	// final: the lead's last reply ended its turn (turnFinal). subs: the
	// session's subagents at work, by id. subTimer: set while the turn's
	// end waits for one, to look again as the next goes quiet past its time.
	// waitTimer: set while the turn, stopped on its user, is not said yet.
	final     bool
	subs      map[string]*subState
	subTimer  *time.Timer
	waitTimer *time.Timer
}

// subState is a subagent of a turn's session at work: its requests in
// flight, when its last one ended, and whether that reply ended its own
// turn (final) or failed (turnFailed).
type subState struct {
	going  int
	last   time.Time
	final  bool
	failed bool
}

// quiet is how long after its last reply the subagent is still at work.
func (s *subState) quiet() time.Duration {
	if s.failed {
		return subRetry
	}
	return subStale
}

// stop ends the timers the turn's end and its stop on the user wait on:
// the lead went on.
func (st *turnState) stop() {
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
	if st.subTimer != nil {
		st.subTimer.Stop()
		st.subTimer = nil
	}
	if st.waitTimer != nil {
		st.waitTimer.Stop()
		st.waitTimer = nil
	}
}

// turns follows each conversation's turns. An agent that sends no session
// id has its concurrent turns told apart by the conversation a request
// belongs to (Conv, the first user turn's digest): without it every task
// an agent runs at once would share one clock, and a finished task's
// notification would read the longest task still going (#2001).
type turns struct {
	mu sync.Mutex
	m  map[string]*turnState
}

func sessionTurnKey(r *Route) string {
	session := r.Session
	if session == "" {
		session = r.Conv
	}
	return r.Agent + "\x00" + session
}

// begin is a request starting, of the turn or of one of its subagents.
func (ts *turns) begin(r *Route, now time.Time) {
	dir := r.dirOf
	r.dirOf = nil // the body it holds isn't kept with the route
	if !r.turn && r.turnSub == "" {
		return
	}
	if turnAfter() <= 0 && !turnWaitOn() { // neither end nor stop is asked for
		return
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.m == nil {
		ts.m = map[string]*turnState{}
	}
	for k, st := range ts.m {
		if st.going == 0 && now.Sub(st.last) > turnStale {
			st.stop()
			delete(ts.m, k)
		}
	}
	if r.turnSub != "" {
		ts.beginSub(ts.leadOf(r), r.turnSub, now)
		return
	}
	k := sessionTurnKey(r)
	st := ts.m[k]
	if st == nil {
		st = &turnState{start: now, last: now, agent: r.Agent, session: r.Session}
		if dir != nil {
			st.folder = dir()
		}
		ts.m[k] = st
	}
	st.stop() // the agent went on: not done yet
	// the lead's request says which subagents stopped (Claude Code wakes it
	// with their task notifications): they are no longer at work
	if len(st.subs) > 0 && r.noticesOf != nil {
		for _, id := range r.noticesOf() {
			delete(st.subs, id)
		}
	}
	st.final = false
	st.going++
}

// beginSub is a request of the lead's turn k's subagent id starting. A
// turn not followed (never begun, its end already said) takes none: a
// subagent at work with no turn above it is told of by nothing.
func (ts *turns) beginSub(k, id string, now time.Time) {
	st := ts.m[k]
	if st == nil {
		return
	}
	if st.subs == nil {
		st.subs = map[string]*subState{}
	}
	sub := st.subs[id]
	if sub == nil {
		sub = &subState{}
		st.subs[id] = sub
	}
	sub.going++
	sub.final, sub.failed = false, false
	st.last = now
	if st.timer != nil {
		st.timer.Stop() // the session went on: not done yet
		st.timer = nil
	}
}

// end is a request ending; final when its reply went whole to the agent,
// finished, and called no tool (turnFinal).
func (ts *turns) end(r *Route, final bool, now time.Time) {
	if !r.turn && r.turnSub == "" {
		return
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if r.turnSub != "" {
		ts.endSub(ts.leadOf(r), r.turnSub, final, turnFailed(r), now)
		return
	}
	k := sessionTurnKey(r)
	st := ts.m[k]
	if st == nil {
		return // begun while turns weren't followed
	}
	st.going = max(st.going-1, 0)
	st.last, st.final = now, final
	if st.going > 0 {
		return
	}
	if ask := turnAsked(r); ask != "" {
		ts.wait(k, st, ask == "plan")
		return
	}
	if !final {
		return
	}
	ts.settle(k, st, now)
}

// wait has the turn, whose lead's last reply asked its user, said stopped
// on the user after turnQuiet, unless the lead goes on before: answered,
// or the ask refused for it at once, the agent sends its next request at
// once. Said once for the ask.
func (ts *turns) wait(k string, st *turnState, plan bool) {
	if st.waitTimer != nil {
		st.waitTimer.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(turnQuiet, func() {
		ts.mu.Lock()
		cur := ts.m[k]
		if cur == nil || cur.waitTimer != t {
			ts.mu.Unlock()
			return // stopped: the lead went on
		}
		cur.waitTimer = nil
		ts.mu.Unlock()
		if say := TurnWaiting; say != nil {
			say(TurnWait{Agent: cur.agent, Session: cur.session, Folder: cur.folder, Plan: plan})
		}
	})
	st.waitTimer = t
}

// endSub is a request of the lead's turn k's subagent id ending. Its reply
// ends its own run, never its lead's turn: with the lead's last reply in,
// the turn's end waits for the last subagent still at work.
func (ts *turns) endSub(k, id string, final, failed bool, now time.Time) {
	st := ts.m[k]
	if st == nil {
		return
	}
	sub := st.subs[id]
	if sub == nil {
		return // begun while its lead's turn wasn't followed
	}
	sub.going = max(sub.going-1, 0)
	sub.last, sub.final, sub.failed = now, final, failed
	st.last = now
	if sub.going == 0 && final {
		delete(st.subs, id)
	}
	if st.going == 0 && st.final {
		ts.settle(k, st, now)
	}
}

// settle looks at a turn whose lead's last reply ended it and nothing of
// the lead is going. A subagent with a request in flight is at work, and
// one between two requests is for as long as its last reply allows it
// (subState.quiet); any other is let go of. While one is at work the
// turn's end waits, and is looked at again as the next goes quiet. With
// none at work the turn is done after turnQuiet.
func (ts *turns) settle(k string, st *turnState, now time.Time) {
	var next time.Time
	for id, sub := range st.subs {
		if sub.going > 0 {
			continue
		}
		if sub.final || now.Sub(sub.last) >= sub.quiet() {
			delete(st.subs, id)
			continue
		}
		if at := sub.last.Add(sub.quiet()); next.IsZero() || at.Before(next) {
			next = at
		}
	}
	if st.subTimer != nil {
		st.subTimer.Stop()
		st.subTimer = nil
	}
	if len(st.subs) > 0 {
		if !next.IsZero() {
			var t *time.Timer
			t = time.AfterFunc(next.Sub(now), func() {
				ts.mu.Lock()
				cur := ts.m[k]
				if cur != nil && cur.subTimer == t {
					cur.subTimer = nil
					if cur.going == 0 && cur.final {
						ts.settle(k, cur, time.Now())
					}
				}
				ts.mu.Unlock()
			})
			st.subTimer = t
		}
		return
	}
	// read here, not in the timer: what is in force as the turn's end waits
	after, done := turnAfter(), TurnDone
	var t *time.Timer
	t = time.AfterFunc(turnQuiet, func() {
		ts.mu.Lock()
		cur := ts.m[k]
		if cur == nil || cur.timer != t {
			ts.mu.Unlock()
			return // stopped, or another took its place
		}
		delete(ts.m, k)
		ts.mu.Unlock()
		if took := cur.last.Sub(cur.start); after > 0 && took >= after && done != nil {
			done(TurnEnd{Agent: cur.agent, Session: cur.session, Folder: cur.folder, Took: took})
		}
	})
	st.timer = t
}

// leadOf is the key of the lead's turn a subagent's request is of: its
// session's, or when its session has no turn, the one its agent names as
// the lead's (turnLead), an OpenCode subagent's session being its own.
func (ts *turns) leadOf(r *Route) string {
	k := sessionTurnKey(r)
	if st := ts.m[k]; st != nil || r.turnLead == "" {
		return k
	}
	return r.Agent + "\x00" + r.turnLead
}

// claudeHelper says whether body, a Claude Code request on its
// conversation's session, is a helper's: a title, a check on the prompt,
// which name no kind and reuse the session. Claude Code's own turns offer
// their tools, each a JSON object ("tools":[{), and a helper's offers
// none (2.1.263 sends "tools":[] beside the first turn's request, a
// title's is small). Such a request is no turn's: it would end a turn
// whose lead is running a tool, or still a notice that the lead stopped on
// its user. Only a JSON value's start is looked at: a string that says it,
// escaped, never matches.
func claudeHelper(agent string, body []byte) bool {
	return agent == "claude" && !bodyHas(body, `"tools":[{`)
}

// toolScan sees whether a reply going to the agent asks it to run a tool,
// in any of the wire formats: an Anthropic tool_use block or stop_reason,
// a Chat finish_reason of tool_calls (function_call before it), a
// Responses output item a client runs, a Gemini functionCall part. Only a
// JSON value is looked at ("type":"tool_use"), never a key, as a Chat
// delta may hold "tool_calls":[] with none; a string's escaped quotes
// (\"tool_use\") never match.
//
// It sees too whether the reply ended unfinished (#4866, emo172): an error
// event under a 200 (Anthropic's and Responses' "type":"error", Chat's and
// Gemini's "error":{…}), a Responses reply failed or incomplete, a reply
// cut at its length (max_tokens, length, MAX_TOKENS); and whether the
// agent went away before the reply's last event, Esc or a closed window.
// None of these is the task done, whatever status the request ends with.
type toolScan struct {
	tail  []byte
	saw   bool
	cut   bool            // the reply said it ended unfinished
	ended bool            // the reply's last event, or a stop reason, went by
	ctx   context.Context // the agent's request: done when it went away
	ask   int             // 1 + the place in askNames of the tool a call is named with, 0 for none
}

// askName is a tool an agent's reply calls to stop on its user: a question
// or a plan to approve (asks), found by the name it goes by in a reply,
// only as a JSON value ("name":"AskUserQuestion"): a string that mentions
// one, escaped, never matches.
type askName struct {
	name  string
	asks  string // "question" or "plan"
	found []byte
}

// askNames are the ask tools the gateway knows, by the names the agents'
// own requests give them: Claude Code 2.1.296's (testdata/workdir) names
// ExitPlanMode, a run of 2.1.316 AskUserQuestion (claude_ended_test.go),
// and Codex 0.162.0's request_user_input (testdata/workdir), whose
// request_user_input_async returns at once and stops nobody.
var askNames = []askName{
	{name: "AskUserQuestion", asks: "question", found: []byte(`"name":"AskUserQuestion"`)},
	{name: "ExitPlanMode", asks: "plan", found: []byte(`"name":"ExitPlanMode"`)},
	{name: "request_user_input", asks: "question", found: []byte(`"name":"request_user_input"`)},
}

// askTools are the askNames each agent asks with, by magpie's id for it: a
// tool of another agent's named the same is its own tool, and an agent
// not here asks with nothing the gateway knows.
var askTools = map[string]map[string]bool{
	"claude": {"AskUserQuestion": true, "ExitPlanMode": true},
	"codex":  {"request_user_input": true},
}

var toolValues = [][]byte{
	[]byte(`"tool_use"`), []byte(`"tool_calls"`), []byte(`"function_call"`),
	[]byte(`"custom_tool_call"`), []byte(`"local_shell_call"`), []byte(`"shell_call"`),
	[]byte(`"apply_patch_call"`), []byte(`"computer_call"`), []byte(`"mcp_approval_request"`),
}

var geminiCall = []byte(`"functionCall"`)

// replyMark is a member of a reply's JSON: a key and how its value starts.
// The key is matched with its quotes, so a key a string holds, escaped
// (\"type\"), never matches.
type replyMark struct{ key, value []byte }

func mark(key, value string) replyMark { return replyMark{[]byte(key), []byte(value)} }

// cutMarks say a reply ended unfinished, in each wire format.
var cutMarks = []replyMark{
	mark(`"type"`, `"error"`), // Anthropic's and Responses' error event
	mark(`"type"`, `"response.failed"`), mark(`"type"`, `"response.incomplete"`), mark(`"type"`, `"response.cancelled"`),
	mark(`"error"`, `{`), // Chat's and Gemini's error, a failed response's; a success has "error":null
	mark(`"stop_reason"`, `"max_tokens"`), mark(`"stop_reason"`, `"model_context_window_exceeded"`),
	mark(`"finish_reason"`, `"length"`), mark(`"finishReason"`, `"MAX_TOKENS"`),
}

// endMarks say a reply got to its end; a cut one ends it too.
var endMarks = []replyMark{
	mark(`"type"`, `"response.completed"`), mark(`"type"`, `"message_stop"`),
	mark(`"stop_reason"`, `"`), mark(`"finish_reason"`, `"`), mark(`"finishReason"`, `"`),
}

// clientTool is a Responses item Codex runs itself that isn't one of
// toolValues: a tool_search_call it runs ("execution":"client"), which a
// search the backend ran itself doesn't say.
var clientTool = mark(`"execution"`, `"client"`)

func (s *toolScan) add(p []byte) {
	if s == nil || len(p) == 0 || s.saw && s.cut {
		return
	}
	b := append(s.tail, p...)
	if !s.saw {
		s.saw = toolIn(b) || marked(b, clientTool)
	}
	if s.saw && s.ask == 0 && !s.cut {
		s.ask = askIn(b)
	}
	if !s.cut {
		for _, m := range cutMarks {
			if marked(b, m) {
				s.cut, s.ended = true, true
				break
			}
		}
	}
	if !s.ended {
		for _, m := range endMarks {
			if marked(b, m) {
				s.ended = true
				break
			}
		}
		s.ended = s.ended || bodyHas(b, "data: [DONE]") || bodyHas(b, "data:[DONE]") ||
			bodyHas(b, "event: message_stop") || bodyHas(b, "event:message_stop")
	}
	keep := min(len(b), 64) // longer than any value with its colon and spaces
	s.tail = append(s.tail[:0:0], b[len(b)-keep:]...)
}

// marked reports whether b holds m's key, a colon and a value starting as
// m's does, with any spaces between.
func marked(b []byte, m replyMark) bool {
	for i := 0; ; {
		j := bodyIndexBytes(b[i:], m.key)
		if j < 0 {
			return false
		}
		i += j + len(m.key)
		rest := bytes.TrimLeft(b[i:], " \t\r\n")
		if len(rest) == 0 || rest[0] != ':' {
			continue
		}
		if bytes.HasPrefix(bytes.TrimLeft(rest[1:], " \t\r\n"), m.value) {
			return true
		}
	}
}

func toolIn(b []byte) bool {
	for _, v := range toolValues {
		for i := 0; ; {
			j := bodyIndexBytes(b[i:], v)
			if j < 0 {
				break
			}
			at := i + j
			if k := bytes.TrimRight(b[:at], " \t\r\n"); len(k) > 0 && k[len(k)-1] == ':' {
				return true
			}
			i = at + 1
		}
	}
	for i := 0; ; {
		j := bodyIndexBytes(b[i:], geminiCall)
		if j < 0 {
			return false
		}
		at := i + j + len(geminiCall)
		if k := bytes.TrimLeft(b[at:], " \t\r\n"); len(k) > 0 && k[0] == ':' {
			return true
		}
		i = at
	}
}

// called reports whether the reply called a tool; false for a nil scan.
func (s *toolScan) called() bool { return s != nil && s.saw }

// unfinished reports whether the reply ended without the task done: it said
// it failed or was cut, or the agent went away before its end; false for a
// nil scan.
func (s *toolScan) unfinished() bool {
	return s != nil && (s.cut || s.ctx != nil && s.ctx.Err() != nil && !s.ended)
}

// turnFinal says whether r's reply ends its turn: it went whole to the
// agent and called no tool. A failure, a reply cut short or failed under a
// 200, and the agent gone before the reply's end (Esc, a closed window)
// are none (#4866).
func turnFinal(r *Route) bool {
	return r.Status < 400 && r.Error == "" && !r.tools.called() && !r.tools.unfinished()
}

// turnFailed says whether r's reply failed: its request was answered with
// an error, or its reply was cut, failed under a 200, or the agent went
// away before its end. A subagent's failed reply is asked again within
// subRetry, or never (subState.quiet).
func turnFailed(r *Route) bool {
	return r.Status >= 400 || r.Error != "" || r.tools.unfinished()
}

// askIn is 1 + the place in askNames of the tool a call in b is named
// with, 0 for none.
func askIn(b []byte) int {
	for i, a := range askNames {
		if bodyIndexBytes(b, a.found) >= 0 {
			return i + 1
		}
	}
	return 0
}

// asked is 1 + the place in askNames of the ask tool the reply called, 0
// for none or for a nil scan.
func (s *toolScan) asked() int {
	if s == nil || !s.saw {
		return 0
	}
	return s.ask
}

// turnAsked says what r's reply asked its user, "question" or "plan", ""
// for nothing: an ask tool its own agent asks with (askTools), in a reply
// that went whole, and only while stops on the user are watched for.
func turnAsked(r *Route) string {
	if !turnWaitOn() || turnFailed(r) {
		return ""
	}
	i := r.tools.asked()
	if i == 0 || !askTools[r.Agent][askNames[i-1].name] {
		return ""
	}
	return askNames[i-1].asks
}

// taskNoticesIn is the subagents body, the lead's request, says have
// stopped, as Claude Code tells its lead of one: the lead's next turn
// opens with a <task-notification> block holding the subagent's <task-id>
// (the x-claude-code-agent-id of its requests) and a <status> that ends
// its task. A conversation's blocks stay in its later requests, so one is
// read as many times as it was sent: letting a subagent go twice is once.
func taskNoticesIn(body []byte) []string {
	var ids []string
	const opening, closing = "<task-notification>", "</task-notification>"
	for rest := body; ; {
		at := bodyIndex(rest, opening)
		if at < 0 {
			return ids
		}
		rest = rest[at+len(opening):]
		end := bodyIndex(rest, closing)
		if end < 0 {
			return ids
		}
		if id := tagIn(rest[:end], "task-id"); id != "" && taskEnded(tagIn(rest[:end], "status")) {
			ids = append(ids, id)
		}
		rest = rest[end:]
	}
}

// tagIn is what block holds between <tag> and </tag>, "" for nothing.
func tagIn(block []byte, tag string) string {
	from, to := "<"+tag+">", "</"+tag+">"
	i := bodyIndex(block, from)
	if i < 0 {
		return ""
	}
	rest := block[i+len(from):]
	j := bodyIndex(rest, to)
	if j < 0 {
		return ""
	}
	return strings.TrimSpace(string(rest[:j]))
}

// taskEnded says whether a task notification's status ends its task, in
// Claude Code's words for it.
func taskEnded(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "cancelled", "canceled":
		return true
	}
	return false
}

// TurnFolder is the last part of a folder, for a notification.
func TurnFolder(dir string) string {
	dir = strings.TrimRight(strings.ReplaceAll(dir, `\`, "/"), "/")
	if dir == "" {
		return ""
	}
	return filepath.Base(filepath.FromSlash(dir))
}

// turnPart is how a request bears on the notification that its agent's
// turn is done. own: a request of the turn. sub: the subagent whose
// request it is, as its agent names it, never a turn of its own; lead: the
// lead's session where the agent gives the subagent one of its own.
// tools is the scan its reply goes through. A request an agent makes on
// the side (kind) is none of these.
type turnPart struct {
	own       bool
	sub, lead string
	tools     *toolScan
}

// turnPartOf says how a request bears on its agent's turn. A Claude Code
// subagent's is named by x-claude-code-agent-id, on its lead's session. A
// Codex spawned one by its kind (x-openai-subagent: collab_spawn and the
// like) on a thread of its own under the root's session: codexSub is that
// thread as codexPluginSubagent reads it, "" for any other request. An
// OpenCode one by x-opencode-parent-session-id, on a session of its own
// in OpenCode 1 and on its lead's in OpenCode 2; its request stays a
// request of a turn (own) as it was before subagents were told apart
// there, for Keep awake (toolRuns). Any other kind is no turn's.
func turnPartOf(r *http.Request, kind, codexSub string) turnPart {
	var part turnPart
	switch sub, _ := subagentOf(r.Header); {
	case sub != "":
		part.sub = sub
	case usage.PurposeOf(kind) == "kind:collab_spawn":
		if part.sub = codexSub; part.sub == "" {
			return turnPart{}
		}
		part.lead = r.Header.Get("x-codex-parent-thread-id")
	case kind != "":
		return turnPart{}
	default:
		if parent, child, ok := openCodePluginSubagent(r.Header); ok {
			part.sub, part.lead = child, parent
		}
		part.own = true
	}
	part.tools = &toolScan{ctx: r.Context()}
	return part
}

// dirOf reads the folder body says its agent works in, when asked.
func dirOf(proto provider.Protocol, body []byte) func() string {
	return func() string {
		return factsOf(proto, body).dir
	}
}
