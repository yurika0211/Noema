const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

function page() {
  const requests = [];
  const nodes = {};
  for (const id of ["avatar-check", "avatar-status", "ws", "key", "status", "log",
    "note", "draft", "send", "stop", "stage", "mode-chat", "mode-gal", "connect", "form"]) {
    nodes[id] = {
      value: "", classList: { toggle() {} }, querySelectorAll() { return []; },
      addEventListener(type, f) { this[type] = f; }, replaceChildren() {},
    };
  }
  nodes.key.value = "test-only";
  nodes["avatar-check"].disabled = true;
  let socket;
  const sandbox = vm.createContext({
    URL, TextEncoder, btoa, location: { protocol: "https:", host: "noema.invalid" },
    document: { querySelector: selector => nodes[selector.slice(1)] },
    localStorage: { getItem() {}, setItem(_, data) { assert.doesNotMatch(data, /test-only/); } },
    fetch: (url, options) => new Promise(resolve => requests.push({ url, options, resolve })),
    WebSocket: class {
      constructor() { socket = this; }
      addEventListener(name, cb) { this[name] = cb; }
      send() {}
      close() {}
    },
  });
  const read = name => fs.readFileSync(__dirname + "/" + name, "utf8");
  assert.match(read("index.html"), /id="avatar-check" disabled[\s\S]*src="avatar.js"[\s\S]*src="app.js"/);
  for (const src of ["avatar.js", "app.js"]) vm.runInContext(read(src), sandbox);
  const frame = (type, payload) => socket.message({ data: JSON.stringify({ type, payload }) });
  const hello = (id = "hiori") => frame("hello", { session_id: "s1", character_id: id });
  const start = (url = "wss://noema.invalid/v1/ws") => {
    nodes.ws.value = url;
    nodes.connect.click();
    socket.open();
    return socket;
  };
  return { nodes, requests, frame, hello, start, button: nodes["avatar-check"], status: nodes["avatar-status"] };
}

const verified = { status: "verified", id: "hiori", version: "0.1.0", attribution: "Test Studio" };

test("chat and theater share one explicit metadata check and ignore model paths", async () => {
  const { nodes, requests, frame, start, hello, button, status } = page();
  start();
  hello();
  frame("character.presentation", { motion: "https://example.invalid/motion", script: "x.js" });
  assert.equal(requests.length, 0);
  const result = button.click();
  const [{ url, options, resolve }] = requests;
  assert.equal(url, "/v1/avatar/");
  assert.equal(options.headers.Authorization, "Bearer test-only");
  assert.equal(options.redirect, "error");
  assert.equal(options.mode, "same-origin");
  assert.equal(options.cache, "no-store");
  resolve({ ok: true, json: () => verified });
  await result;
  for (const mode of ["mode-gal", "mode-chat"]) {
    nodes[mode].click();
    assert.match(status.textContent, /0\.1\.0.*Test Studio.*剪影/);
    assert.match(nodes.status.textContent, /s1/);
  }
  assert.equal(requests.length, 1);
  const missing = button.click();
  requests[1].resolve({ ok: true, json: () => ({ status: "unavailable" }) });
  await missing;
  assert.match(status.textContent, /待资产/);
  const denied = button.click();
  requests[2].resolve({ ok: false });
  await denied;
  assert.match(status.textContent, /未能读取/);
});

test("external hosts, changed inputs and stale responses cannot enable an audit", async () => {
  const { nodes, requests, start, hello, button, status } = page();
  for (const endpoint of ["wss://elsewhere.invalid", "ws://noema.invalid"]) {
    start(endpoint);
    hello();
    await button.click();
  }
  start();
  hello("other");
  await button.click();
  start();
  nodes.ws.input();
  hello();
  await button.click();
  assert.equal(requests.length, 0);
  const socket = start();
  hello();
  const pending = button.click();
  socket.close();
  requests[0].resolve({ ok: true, json: () => verified });
  await pending;
  assert.match(status.textContent, /待资产/);
  assert.equal(button.disabled, true);
  start();
  hello();
  nodes.key.input();
  await button.click();
  assert.equal(requests.length, 1);
});
