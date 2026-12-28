const assert = require("assert");
const fs = require("fs");
const vm = require("vm");

const html = fs.readFileSync(__dirname + "/index.html", "utf8");
const tokens = fs.readFileSync(__dirname + "/tokens.css", "utf8");
const src = fs.readFileSync(__dirname + "/app.js", "utf8");

assert.match(html, /灯織/);
assert.match(html, /不会写入记忆/);
assert.match(html, /ws:\/\/127\.0\.0\.1:8787\/v1\/ws/);
assert.match(tokens, /--noema-bg:#f4f1ea/);
assert.match(tokens, /--noema-ink:#1c1a16/);
assert.match(tokens, /--noema-accent:#355e4b/);
assert.match(html, /href="\/tokens.css"/);
assert.doesNotMatch(html, /var\(--bg\)|var\(--ink\)|var\(--leaf\)/);
assert.doesNotMatch(src, /lh serve|localhost:8787\/api/);

const store = {};
const log = { children: [] };
const note = { textContent: "", classList: { toggle() {} } };
const status = { textContent: "" };
const buttons = {
  send: { hidden: false, addEventListener() {} },
  stop: { hidden: true, addEventListener(type, fn) { listeners["stop:" + type] = fn; } },
};
const listeners = {};
function el(id) {
  return {
    value: id === "ws" ? "ws://127.0.0.1:8787/v1/ws" : "",
    textContent: "",
    classList: { toggle() {}, add() {}, remove() {} },
    addEventListener(type, fn) { listeners[id + ":" + type] = fn; },
    dataset: {},
  };
}
const nodes = {
  "#ws": el("ws"),
  "#key": Object.assign(el("key"), { value: "dev-loopback-key" }),
  "#status": status,
  "#log": {
    lastElementChild: null,
    appendChild(node) { this.lastElementChild = node; log.children.push(node); },
    querySelectorAll(sel) {
      if (sel === ".bubble.assistant") return log.children.filter((n) => n.className.includes("assistant"));
      return [];
    },
  },
  "#note": note,
  "#draft": Object.assign(el("draft"), { value: "你好" }),
  "#send": buttons.send,
  "#stop": buttons.stop,
  "#stage": { classList: { toggle(name, on) { this[name] = on; } } },
  "#work": { hidden: true, open: false },
  "#work-body": { textContent: "" },
  "#mode-label": { textContent: "" },
  "#connect": { addEventListener(type, fn) { listeners["connect:" + type] = fn; } },
  "#form": { addEventListener(type, fn) { listeners["form:" + type] = fn; } },
  "#mode-chat": { classList: { toggle() {} }, addEventListener(type, fn) { listeners["chat:" + type] = fn; } },
  "#mode-gal": { classList: { toggle() {} }, addEventListener(type, fn) { listeners["gal:" + type] = fn; } },
};

let opened = null;
class FakeSocket {
  static OPEN = 1;
  constructor(url, protocols) {
    this.protocols = protocols;
    this.url = url;
    this.readyState = 1;
    this.sent = [];
    this.handlers = {};
    opened = this;
  }
  addEventListener(type, fn) { this.handlers[type] = fn; }
  send(data) { this.sent.push(JSON.parse(data)); }
  close() {}
}

const sandbox = {
  localStorage: {
    getItem: (k) => store[k] || null,
    setItem: (k, v) => { store[k] = v; },
  },
  document: {
    createElement() {
      const kids = {};
      const node = {
        className: "",
        dataset: {},
        textContent: "",
        scrollIntoView() {},
        appendChild(child) {
          if (child.className) kids["." + child.className] = child;
        },
        querySelector(sel) { return kids[sel] || null; },
      };
      node.classList = {
        contains(name) { return node.className.split(/\s+/).includes(name); },
        toggle(name, on) {
          const parts = node.className.split(/\s+/).filter(Boolean);
          const has = parts.includes(name);
          if (on && !has) parts.push(name);
          if (!on && has) parts.splice(parts.indexOf(name), 1);
          node.className = parts.join(" ");
        },
      };
      return node;
    },
    querySelector: (sel) => nodes[sel],
    querySelectorAll: () => [],
  },
  WebSocket: FakeSocket,
  crypto: { randomUUID: () => "req-web-1" },
  URL, TextEncoder, btoa,
  console,
};
vm.createContext(sandbox);
vm.runInContext(src, sandbox);

assert.equal(typeof listeners["connect:click"], "function");
listeners["connect:click"]();
const openedURL = String(opened.url);
assert.doesNotMatch(openedURL, /access_token|dev-loopback-key/);
assert.equal(opened.protocols[0], "noema.v1");
assert.equal(opened.protocols[1], "noema.bind." + Buffer.from("dev-loopback-key").toString("base64url"));
assert.doesNotMatch(JSON.stringify(store), /dev-loopback-key/);
assert.ok(openedURL.includes("/v1/ws"));

opened.handlers.open();
opened.handlers.message({ data: JSON.stringify({
  protocol: "noema.v1", type: "hello", session_id: "sess-web", seq: 1, event_id: "evt_1",
  payload: { session_id: "sess-web", character_id: "hiori" },
}) });
const saved = JSON.parse(store["noema.web.sample.v1"]);
assert.equal(saved.sessionId, "sess-web");
assert.equal(saved.lastSeq, 1);

listeners["form:submit"]({ preventDefault() {} });
if (!opened.sent.length) throw new Error("chat was not sent; note=" + note.textContent);
const chat = opened.sent[opened.sent.length - 1];
assert.equal(chat.type, "chat");
assert.equal(chat.payload.message, "你好");
assert.equal(chat.client_request_id, "req-web-1");

opened.handlers.message({ data: JSON.stringify({
  type: "content", seq: 2, event_id: "evt_2", session_id: "sess-web", payload: { text: "嗯。" },
}) });
assert.equal(buttons.stop.hidden, false);
opened.handlers.message({ data: JSON.stringify({
  type: "content", seq: 2, event_id: "evt_2", session_id: "sess-web", payload: { text: "重复" },
}) });
assert.equal(log.children.filter((n) => n.className.includes("assistant")).length, 1);
assert.equal(nodes["#work"].hidden, false);
assert.equal(nodes["#work-body"].textContent, "还没有 run_id");

opened.handlers.message({ data: JSON.stringify({
  type: "content", seq: 2, event_id: "evt_2b", session_id: "sess-web", run_id: "run_sess_1", payload: { text: "。" },
}) });
assert.equal(nodes["#work"].hidden, false);
assert.equal(nodes["#work-body"].textContent, "run_sess_1");
assert.doesNotMatch(nodes["#work-body"].textContent, /\{/);

listeners["stop:click"]();
const cancel = opened.sent[opened.sent.length - 1];
assert.equal(cancel.type, "cancel");
assert.equal(cancel.client_request_id, "req-web-1");
opened.handlers.message({ data: JSON.stringify({
  type: "cancelled", seq: 3, event_id: "evt_3", payload: {},
}) });
assert.equal(note.textContent, "已取消");
assert.equal(nodes["#work"].hidden, true);
assert.equal(buttons.send.hidden, false);
const again = JSON.parse(store["noema.web.sample.v1"]);
assert.equal(again.sessionId, "sess-web");
assert.equal(again.lastSeq, 3);

assert.doesNotMatch(JSON.stringify(opened.sent), /memory|remember/i);

console.log("web sample ok");


// A stale socket must not overwrite the new session or deliver delayed errors.
const old = opened;
listeners["connect:click"]();
opened.handlers.open();
assert.equal(opened.sent[0].payload.last_seq, 3);
old.handlers.message({data:JSON.stringify({type:"hello",session_id:"other"})});
old.handlers.error();
assert.equal(JSON.parse(store["noema.web.sample.v1"]).sessionId,"sess-web");
assert.equal(note.textContent,"");
for (const [type,text] of [["content","新"],["done","新回复"]]) {
  opened.handlers.message({data:JSON.stringify({type,payload:{text}})});
}
assert.equal(nodes["#log"].lastElementChild.querySelector(".body").textContent,"新回复");
nodes["#draft"].value = "again";
listeners["form:submit"]({preventDefault(){}});
opened.handlers.message({data:JSON.stringify({type:"error",payload:{error:"failed"}})});
assert.equal(buttons.send.hidden,false);
assert.equal(buttons.stop.hidden,true);
assert.equal(note.textContent,"failed");
// An unsent fictional line must never become real-interaction evidence.
nodes["#draft"].value = "chat-only";
listeners["gal:click"]();
assert.equal(nodes["#draft"].value,"");
nodes["#draft"].value = "theatre-only";
listeners["chat:click"]();
assert.equal(nodes["#draft"].value,"chat-only");
listeners["gal:click"]();
assert.equal(nodes["#draft"].value,"theatre-only");
listeners["chat:click"]();
nodes["#ws"].value += "?access_token=leak";
const live = opened;
listeners["connect:click"]();
assert.equal(opened,live);
assert.doesNotMatch(JSON.stringify(store), /leak/);

// A revoked session must not get stuck in a reconnect loop.
nodes["#log"].replaceChildren = () => { log.children.length = 0; };
opened.handlers.message({data:JSON.stringify({type:"error",session_id:"sess-web",payload:{error:"session revoked"}})});
assert.match(note.textContent,/新建会话/);
const cleared = JSON.parse(store["noema.web.sample.v1"]);
assert.equal(cleared.sessionId,"");
assert.equal(cleared.lastSeq,0);
assert.deepEqual(cleared.seen,[]);
assert.equal(log.children.length,0);
assert.equal(nodes["#draft"].value,"");
listeners["gal:click"]();
assert.equal(nodes["#draft"].value,"");
