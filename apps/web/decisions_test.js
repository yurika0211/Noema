const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const test = require("node:test");

const src = fs.readFileSync(__dirname + "/decisions.js", "utf8");
const html = fs.readFileSync(__dirname + "/decisions.html", "utf8");
function mount() {
  const nodes = {};
  const calls = [];
  function element() {
    return {
      children: [], value: "", checked: false,
      addEventListener(type, listener) { this[type] = () => listener({preventDefault() {}}); },
      appendChild(node) { this.children.push(node); },
      set textContent(value) { this.children = []; this.content = value; },
      get textContent() { return this.content || ""; },
      reset() { this.value = ""; },
    };
  }
  for (const [, id] of html.matchAll(/ id="([^"]+)"/g)) nodes[id] = element();
  const state = {
    selected_at: "2026-01-01T12:00:00Z",
    preferences: {enabled: true, suggestions: false, invitations: false, dnd: false, mode: "friend",
      daily_limit: 3, quiet_from: "", quiet_to: "", time_zone: "UTC"},
    budget: {used: 1, automatic_used: 1, automatic_limit: 2},
    cognition: {interests: []}, reminders: [],
    inbox: [{id: "sample", kind: "invite", answer: "pending", at: "2026-01-01T12:00:00Z", text: "<img onerror=bad>"}],
  };
  const sandbox = {
    document: {getElementById(id) {assert.ok(nodes[id], id);return nodes[id];}, createElement: element},
    window: {addEventListener() {}, confirm() {return true;}},
    async fetch(url, options) {
      calls.push({url, ...options});
      if (options.headers.Authorization !== "Bearer sample-key") return {ok:false, status:401};
      return {ok:true, json:async () => state};
    },
  };
  vm.runInNewContext(src, sandbox);
  return {nodes, calls, sandbox};
}

test("binding stays in memory, auth failure and locking clear the screen", async () => {
  assert.doesNotMatch(src, /innerHTML|localStorage|sessionStorage|access_token|mediaDevices|WebSocket/);
  const {nodes, calls} = mount();
  nodes.key.value = "invalid";
  await nodes.unlock.submit();
  assert.equal(nodes.panel.hidden, true);
  assert.match(nodes.status.textContent, /鉴权失败/);
  nodes.key.value = "sample-key";
  await nodes.unlock.submit();
  assert.equal(nodes.key.value, "");
  assert.equal(nodes.panel.hidden, false);
  assert.equal(calls[1].url, "/v1/decisions/");
  assert.equal(calls[1].headers.Authorization, "Bearer sample-key");
  assert.equal(calls[1].redirect, "error");
  assert.equal(calls[1].cache, "no-store");
  assert.match(nodes.inbox.children[0].children[0].textContent, /<img onerror=bad>/);
  nodes.lock.click();
  assert.equal(nodes.inbox.children.length, 0);
  await nodes.refresh.click();
  assert.equal(calls.length, 2);
});

test("authorizations, due_at, consent and clear use distinct routes", async () => {
  const {nodes, calls} = mount();
  nodes.key.value = "sample-key";
  await nodes.unlock.submit();
  nodes.mode.value = "paused";
  nodes.dnd.checked = true;
  await nodes.preferences.submit();
  assert.equal(calls[1].method, "PUT");
  assert.equal(calls[1].url, "/v1/decisions/preferences");
  assert.equal(JSON.parse(calls[1].body).mode, "paused");
  assert.equal(JSON.parse(calls[1].body).dnd, true);
  nodes.due.value = "2001-01-01T00:00";
  await nodes.schedule.submit();
  assert.equal(calls.length, 2);
  nodes.due.value = "2099-01-01T12:30";
  nodes.text.value = "合成测试";
  await nodes.schedule.submit();
  assert.equal(calls[2].url, "/v1/decisions/reminders");
  assert.equal(JSON.parse(calls[2].body).due_at,new Date(nodes.due.value).toISOString());
  await nodes.inbox.children[0].children[2].click();
  assert.equal(calls[3].url, "/v1/decisions/respond");
  assert.deepEqual(JSON.parse(calls[3].body),{id:"sample",answer:"decline"});
  await nodes.clear.click();
  assert.equal(calls[4].method,"DELETE");
  assert.equal(calls[4].url,"/v1/decisions/");
});

test("response racing a lock cannot restore private state", async () => {
  const {nodes, sandbox} = mount();
  let finish;
  sandbox.fetch = () => new Promise(resolve => { finish = resolve; });
  nodes.key.value = "sample-key";
  const opening = nodes.unlock.submit();
  nodes.lock.click();
  finish({ok:true,json:async () => {throw new Error("late response");}});
  await opening;
  assert.equal(nodes.panel.hidden,true);
  assert.equal(nodes.status.textContent,"");
});
