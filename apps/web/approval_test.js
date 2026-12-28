"use strict";

// Run the actual page script with a small DOM. Under go test the same
// interaction uses the HTTP handler, a temporary workspace and a fake key.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const html = fs.readFileSync(__dirname + "/approval.html", "utf8");
const src = fs.readFileSync(__dirname + "/approval.js", "utf8");
assert.match(html, /href="\/tokens\.css"/);
assert.doesNotMatch(src, /innerHTML|outerHTML|localStorage|sessionStorage|access_token|insertAdjacentHTML/);
const server = process.argv[2];
if (server) assert.match(server, /^http:\/\/127\.0\.0\.1:\d+$/);

class Element {
  constructor(tag) { this.tag = tag; this.children = []; this.value = ""; }
  appendChild(child) { this.children.push(child); }
  replaceChildren() { this.children = []; }
  all() { return [this, ...this.children.flatMap((child) => child.all())]; }
}
const dom = Object.fromEntries(Array.from(html.matchAll(/id="([^"]+)"/g), ([, id]) => [id, new Element(id)]));
const secret = "approval-test-only";
const calls = [];
let hide;
const fixture = { target: "approval/story.txt", story: "", base_sha256: "base", pending: [], audit: [] };
const sandbox = {
  document: { getElementById: (id) => dom[id], createElement: (tag) => new Element(tag) },
  window: { addEventListener(type, fn) { if (type === "pagehide") hide = fn; } },
  AbortController, TextEncoder,
  async fetch(url, opts) {
    calls.push([url, opts]);
    if (server) return fetch(server + url, opts);
    if (url.endsWith("/propose")) {
      fixture.pending.push({
        ...JSON.parse(opts.body), source: "manual", expires_at: new Date().toISOString(),
        binding: { id: "p", session_id: "s", run_id: "r", owner: "local", tool_call_id: "t", digest: "d" },
      });
    } else if (opts.method === "POST") {
      const item = fixture.pending.pop();
      if (url.endsWith("/approve")) {
        fixture.story = item.text;
        fixture.base_sha256 += "a";
        fixture.audit.push({ ...item, status: "saved", shared_episode: { id: "episode", goal: item.goal } });
      }
    }
    return { ok: true, json: async () => structuredClone(fixture) };
  },
};
vm.runInNewContext(src, sandbox);
const control = (label) => {
  const item = dom.pending.all().find((n) => n.textContent?.startsWith(label));
  assert.ok(item, label);
  return item;
};
const last = () => JSON.parse(calls.at(-1)[1].body);
async function run() {
  dom.key.value = secret;
  await dom.connect.onclick();
  assert.equal(dom.key.value, "");
  assert.equal(dom.desk.hidden, false);
  const text = "<img src=x onerror=alert(1)>\n雨停了。";
  for (const label of ["拒绝", "撤回提案", "仅批准这一次"]) {
    dom.goal.value = "改开头";
    dom.draft.value = text;
    await dom.propose.onclick();
    assert.equal(last().text, text);
    assert.equal(control("<img").tag, "pre");
    assert.notEqual(dom.story.textContent, text);
    const count = calls.length;
    const approve = control("仅批准这一次");
    await approve.onclick();
    assert.equal(calls.length, count, "unconfirmed approval");
    const check = control("我已核对全文").children[0];
    check.checked = true;
    check.onchange();
    assert.equal(approve.disabled, false);
    await control(label).onclick();
    assert.deepEqual(Object.keys(last()).sort(), ["digest", "id", "owner", "run_id", "session_id", "tool_call_id"]);
    assert.equal(dom.story.textContent === text, label === "仅批准这一次");
    await approve.onclick();
    assert.equal(calls.length, count + 1, "stale click");
  }
  assert.ok(dom.audit.all().some((n) => n.textContent?.includes("共同经历 · 改开头")));
  dom.draft.value += "我回头看了看。";
  await dom.refresh.onclick();
  assert.ok(dom.draft.value.endsWith("看了看。"), "refresh lost edit");
  for (const [url, opts] of calls) {
    assert.match(url, /^\/v1\/approval\/(propose|approve|reject|cancel)?$/);
    assert.equal(opts.headers.Authorization, "Bearer " + secret);
    assert.equal(opts.cache, "no-store");
    assert.equal(opts.mode, "same-origin");
    assert.equal(opts.redirect, "error");
    assert.ok(!opts.body?.includes(secret));
  }
  hide();
  assert.equal(dom.desk.hidden, true);
  assert.equal(dom.pending.children.length + dom.audit.children.length, 0);
  assert.equal(dom.draft.value + dom.story.textContent, "");
  const count = calls.length;
  await dom.refresh.onclick();
  assert.equal(calls.length, count);
  console.log("story review UI ok", server ? "local HTTP" : "fixture", count, "requests");
}
run().catch((err) => { console.error(err); process.exitCode = 1; });
