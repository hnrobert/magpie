// Settings › Allowances › Alerts' two rows on an agent's turn: the task done
// alert (itieniu on X) and the waiting for you alert (#2335). app.js imports
// this when renderSettings first draws them (turnAlertsPaint), so they weigh
// nothing on the core. sub is the page's own: it says beside each alert why
// a notification set there wouldn't be seen.

// a long task done: Off, or how long a turn ran, in seconds
function turnDoneSegs(s, keep, sub) {
  sub("#turnDoneSub", t("A notification when Claude Code, Codex, OpenCode or another agent going through magpie finishes a task that ran at least this long"));
  const mins = [1, 3, 10];
  const d = s.turnDoneAlert || 0;
  const opts = [["0", t("Off")], ...mins.map((m) => [String(m * 60), t("{n} min", { n: m })])];
  if (d && !mins.some((m) => m * 60 === d)) opts.push([String(d), d % 60 ? t("{n} s", { n: d }) : t("{n} min", { n: d / 60 })]);
  $("#turnDoneSegs").replaceChildren(segs(opts, String(d), (v) => savePrefs({ ...keep, turnDoneAlert: Number(v) })));
}

// an agent stopped on its user, a question or a plan to approve: Off or On,
// whatever the turn's length
function turnWaitSegs(s, keep, sub) {
  sub("#turnWaitSub", t("A notification when Claude Code or Codex going through magpie stops to ask you something: a question, or a plan to approve"));
  $("#turnWaitSegs").replaceChildren(segs([["off", t("Off")], ["on", t("On")]], s.turnWaitAlert ? "on" : "off", (v) => savePrefs({ ...keep, turnWaitAlert: v === "on" })));
}

window.turnAlertsPaint = function (s, keep, sub) {
  turnDoneSegs(s, keep, sub);
  turnWaitSegs(s, keep, sub);
};
