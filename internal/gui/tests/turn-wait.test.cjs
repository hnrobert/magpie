// Run with Node's test runner and Playwright on the module path; see README.md.
// The waiting for you alert (#2335): Settings › Usage's Alerts has "Waiting
// for you alert" under "Task done alert", Off to begin with; a pick saves
// turnWaitAlert, another setting saved later keeps it, and no click moves
// the page. The row is drawn by turnalerts.js, which the page loads the
// first time it draws Alerts, with the task done alert's. When the system
// blocks magpie's notifications the row says so beside it. Every language,
// wide and narrow; the API is faked here.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");
const { watchSettingsReads, settingsDrawn, reach } = require("./reader.cjs");

const assets = path.resolve(__dirname, "../assets");

function server(lang, posts, start, notifyProblem) {
  const fixed = {
    theme: "light", lang, tray: "panel", quotaLeft: false, currency: "usd", dock: false, dockWindow: false, proxy: "",
    redact: false, redactPersonal: false, redactWords: [], codexWarmup: "", claudeWarmup: "", codexWarmAt: "", claudeWarmAt: "",
    trayUsage: "", trayUsageEvery: 3, vision: "", imageGen: "", version: "0.1.900", dir: "~/.config/magpie",
    gateway: "http://127.0.0.1:3425", proxyNow: "none", proxySource: "none", visionModels: [], imageGenModels: [], lanURLs: [],
    fx: { rate: 7.2, at: new Date().toISOString(), stale: false }, turnDoneAlert: 0, turnWaitAlert: start,
    featuresOff: [], notifyProblem: notifyProblem || "",
  };
  let cur = fixed;
  let first = true;
  return async (route) => {
    const req = route.request(), url = new URL(req.url());
    const json = (data) => route.fulfill({ json: data });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = {lang:"${lang}",theme:"light",web:false,featuresOff:[]};` });
    if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/turnalerts.js" && first) {
      // the file as the page's server makes it: a module the first draw waits for
      first = false;
      await new Promise((done) => setTimeout(done, 150));
    }
    if (url.pathname === "/api/state") return json({ agents: [], profiles: [], settings: { lang, theme: "light" }, fx: fixed.fx });
    if (url.pathname === "/api/settings") {
      if (req.method() === "POST") {
        const body = req.postDataJSON();
        posts.push(body);
        cur = { ...fixed, ...body };
      }
      return json(cur);
    }
    if (url.pathname === "/api/plugins") return json({ plugins: [] });
    if (url.pathname === "/api/usage/quotas") return json([]);
    if (url.pathname === "/api/groups") return json({ groups: [], models: [] });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    await route.fulfill({ body: await fs.readFile(file), contentType });
  };
}

const words = {
  en: { name: "Waiting for you alert", off: "Off", on: "On", m: (n) => `${n} min`,
    sub: "A notification when Claude Code or Codex going through magpie stops to ask you something: a question, or a plan to approve",
    denied: "Notifications are turned off for magpie in the system's settings" },
  zh: { name: "等你处理提醒", off: "关闭", on: "开启", m: (n) => `${n} 分钟`,
    sub: "Claude Code 或 Codex 经由 magpie 停下来问你时通知：一个提问，或一份等你确认的计划",
    denied: "系统设置里关闭了 magpie 的通知" },
  "zh-TW": { name: "等你處理提醒", off: "關閉", on: "開啟", m: (n) => `${n} 分鐘`,
    sub: "Claude Code 或 Codex 經由 magpie 停下來問你時通知：一個提問，或一份等你確認的計畫",
    denied: "系統設定裡關閉了 magpie 的通知" },
  ja: { name: "入力待ち通知", off: "オフ", on: "オン", m: (n) => `${n} 分`,
    sub: "Claude Code や Codex が magpie を通ってあなたに質問するときに通知：質問、または承認を待つ計画",
    denied: "システム設定で magpie の通知がオフになっています" },
  de: { name: "Benachrichtigung bei Warten auf dich", off: "Aus", on: "An", m: (n) => `${n} min`,
    sub: "Eine Benachrichtigung, wenn Claude Code oder Codex über magpie anhält, um dich etwas zu fragen: eine Frage oder ein Plan zum Freigeben",
    denied: "Benachrichtigungen für magpie sind in den Systemeinstellungen ausgeschaltet" },
};

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  for (const lang of Object.keys(words)) {
    for (const width of [900, 380]) {
      test(`${engine} ${lang} ${width}px: the waiting for you alert is set on the Settings page`, async (t) => {
        const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
        const page = await (await browser.newContext({ viewport: { width, height: 700 }, reducedMotion: "reduce" })).newPage();
        t.after(async () => {
          if (process.env.ARTIFACT_DIR) {
            await fs.mkdir(process.env.ARTIFACT_DIR, { recursive: true });
            await page.screenshot({ path: path.join(process.env.ARTIFACT_DIR, `${engine}-${lang}-${width}-turn-wait.png`) });
          }
          await browser.close();
        });
        page.setDefaultTimeout(5000);
        page.setDefaultNavigationTimeout(60000);
        const errors = [], posts = [];
        page.on("pageerror", (e) => errors.push(e.message));
        await page.route("**/*", server(lang, posts, false));
        const w = words[lang];
        await watchSettingsReads(page);
        await page.goto("http://magpie.test/?view=settings&tab=usage");
        await settingsDrawn(page); // rows found are the ones that stay (#1659)
        const opts = page.locator("#turnWaitSegs .opt");
        await opts.first().waitFor(); // drawn once turnalerts.js is in

        assert.equal((await page.locator("#turnWaitRow .name").textContent()).trim(), w.name);
        assert.equal((await page.locator("#turnWaitSub").textContent()).trim(), w.sub);
        assert.deepEqual(await opts.allTextContents(), [w.off, w.on]);
        assert.equal(await page.locator("#turnWaitSegs .opt.on").textContent(), w.off);
        assert.equal(await page.locator("#turnWaitRow select").count(), 0);
        assert.equal(await page.locator("#turnWaitSub .warn").count(), 0, "no warning when notifications show");
        // under the task done alert, in the Alerts list
        assert.equal(await page.locator("#alertList > #turnDoneRow + #turnWaitRow").count(), 1);
        // the task done alert is drawn from the same file
        assert.deepEqual(await page.locator("#turnDoneSegs .opt").allTextContents(), [w.off, w.m(1), w.m(3), w.m(10)]);
        // nothing of the row runs past the page's edge
        const over = await page.evaluate(() => {
          const row = document.querySelector("#turnWaitRow").getBoundingClientRect();
          return [...document.querySelectorAll("#turnWaitRow *")].filter((e) => e.getBoundingClientRect().right > Math.max(row.right, innerWidth) + 1).map((e) => e.className || e.id);
        });
        assert.deepEqual(over, [], "nothing past the edge");

        // each control wheeled wholly into sight before it is clicked: a
        // click never scrolls the page
        const scrolled = () => page.locator("#view-settings").evaluate((v) => v.scrollTop);
        await reach(page, opts.nth(1));
        let top = await scrolled();
        await opts.nth(1).click();
        const first = posts.find((p) => "turnWaitAlert" in p);
        assert.deepEqual([first.turnWaitAlert, first.turnDoneAlert], [true, 0]);
        await page.waitForTimeout(300);
        assert.equal(await page.locator("#turnWaitSegs .opt.on").textContent(), w.on);
        assert.equal(await scrolled(), top, "the click moved the page");

        // another setting saved later keeps it
        await reach(page, page.locator("#currencySegs .opt").nth(1));
        top = await scrolled();
        await page.locator("#currencySegs .opt").nth(1).click();
        const last = posts[posts.length - 1];
        assert.equal(last.turnWaitAlert, true, "kept by another save");
        await page.waitForTimeout(300);
        assert.equal(await scrolled(), top, "no click moved the page");

        // back to Off, which saves false
        await reach(page, opts.nth(0));
        await opts.nth(0).click();
        assert.deepEqual([posts[posts.length - 1].turnWaitAlert, posts[posts.length - 1].turnDoneAlert], [false, 0]);
        await page.waitForTimeout(300);
        assert.equal(await page.locator("#turnWaitSegs .opt.on").textContent(), w.off);
        assert.equal(await page.locator("#turnWaitRow").evaluate((e) => getComputedStyle(e).borderLeftWidth), "0px");
        assert.deepEqual(errors, []);
      });
    }
  }

  for (const lang of Object.keys(words)) {
    test(`${engine} ${lang}: the waiting for you alert says when notifications won't show, and is on when set`, async (t) => {
      const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
      const page = await (await browser.newContext({ viewport: { width: 900, height: 700 }, reducedMotion: "reduce" })).newPage();
      t.after(() => browser.close());
      page.setDefaultTimeout(5000);
      page.setDefaultNavigationTimeout(60000);
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      await page.route("**/*", server(lang, [], true, "denied"));
      const w = words[lang];
      await watchSettingsReads(page);
      await page.goto("http://magpie.test/?view=settings&tab=usage");
      await settingsDrawn(page);
      await page.locator("#turnWaitSegs .opt").first().waitFor();
      assert.equal(await page.locator("#turnWaitSegs .opt.on").textContent(), w.on, "on when set");
      assert.equal(await page.locator("#turnWaitSub .warn").textContent(), w.denied);
      // in sight, not held for the hover card
      const seen = await page.locator("#turnWaitSub .warn").evaluate((e) => {
        const r = e.getBoundingClientRect();
        return r.width > 40 && r.height > 8 && getComputedStyle(e.closest(".sub")).clipPath === "none";
      });
      assert.ok(seen, "the warning in sight");
      assert.deepEqual(errors, []);
    });
  }
}
