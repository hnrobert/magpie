package gui

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/gateway"
)

// A turn stopped on its user is said in the page's language: the agent,
// what it asks (a question, or a plan to approve), and the folder's own
// name when the agent says one.
func TestTurnWaitText(t *testing.T) {
	question := gateway.TurnWait{Agent: "claude", Session: "s", Folder: "/Users/u/work/magpie/"}
	plan := gateway.TurnWait{Agent: "claude", Session: "s", Folder: `/C:\Users\u\proj`, Plan: true}
	for _, c := range []struct{ lang, title, body, planBody string }{
		{"en", "Claude Code is waiting for you", "A question · magpie", "A plan to approve · proj"},
		{"zh", "Claude Code 在等你", "有一个提问 · magpie", "有一份计划等你确认 · proj"},
		{"zh-TW", "Claude Code 在等你", "有一個提問 · magpie", "有一份計畫等你確認 · proj"},
		{"ja", "Claude Code があなたを待っています", "質問があります · magpie", "承認を待つ計画があります · proj"},
		{"de", "Claude Code wartet auf dich", "Eine Frage · magpie", "Ein Plan zum Freigeben · proj"},
	} {
		if title, body := turnWaitText(c.lang, "Claude Code", question); title != c.title || body != c.body {
			t.Errorf("%s: %q / %q", c.lang, title, body)
		}
		if _, body := turnWaitText(c.lang, "Claude Code", plan); body != c.planBody {
			t.Errorf("%s plan: %q", c.lang, body)
		}
	}
	for _, c := range []struct {
		lang string
		w    gateway.TurnWait
		body string
	}{
		{"en", gateway.TurnWait{}, "A question"},
		{"zh", gateway.TurnWait{}, "有一个提问"},
		{"de", gateway.TurnWait{Plan: true}, "Ein Plan zum Freigeben"},
	} {
		if _, body := turnWaitText(c.lang, "Codex", c.w); body != c.body {
			t.Errorf("%s %+v: %q", c.lang, c.w, body)
		}
	}
}

// The waiting for you alert is one of the alerts the system is asked its
// leave to notify for, with every other alert off: the Settings page's save
// tells the notifier as the alert is turned on, and not as it is saved
// unchanged or turned off; the page is told why its notifications wouldn't
// be seen while it is on, and the reason isn't looked for while none is.
// This drives the real handler: POST /api/settings.
func TestTurnWaitAlertAsksAboutNotifications(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("USERPROFILE", h)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(h, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(h, ".cache"))
	wasAlerts, wasProblem := onAlerts, notifyProblem
	t.Cleanup(func() { onAlerts, notifyProblem = wasAlerts, wasProblem })
	asked, looked := 0, 0
	onAlerts = func() { asked++ }
	notifyProblem = func() string { looked++; return "denied" }
	srv := Handler(nil, nil)
	post := func(body string) {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("saving %s: %d %s", body, rec.Code, rec.Body)
		}
	}
	// the state the page reads: the problem, and how many times it was looked for
	problem := func() (string, int) {
		looked = 0
		return settingsState().NotifyProblem, looked
	}
	if p, n := problem(); p != "" || n != 0 || asked != 0 {
		t.Fatalf("no alert on: problem %q, looked %d times, the notifier asked %d times", p, n, asked)
	}
	post(`{"theme":"dark","turnWaitAlert":true}`)
	if asked != 1 {
		t.Errorf("turned on: the notifier asked %d times, want once", asked)
	}
	if p, n := problem(); p != "denied" || n != 1 {
		t.Errorf("the alert on: problem %q, looked %d times, want denied looked for once", p, n)
	}
	post(`{"theme":"dark","turnWaitAlert":true}`)
	if asked != 1 {
		t.Errorf("saved unchanged: the notifier asked %d times, want still once", asked)
	}
	post(`{"theme":"dark","turnWaitAlert":false}`)
	if asked != 1 {
		t.Errorf("turned off: the notifier asked %d times, want still once", asked)
	}
	if p, n := problem(); p != "" || n != 0 {
		t.Errorf("turned off: problem %q, looked %d times, want none not looked for", p, n)
	}
}
