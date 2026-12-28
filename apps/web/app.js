const PROTOCOL = "noema.v1";
const STORE = "noema.web.sample.v1";
const FRAMES = "noema.web.frames.v1";

const wsInput = document.querySelector("#ws");
const keyInput = document.querySelector("#key");
const statusEl = document.querySelector("#status");
const logEl = document.querySelector("#log");
const noteEl = document.querySelector("#note");
const draftEl = document.querySelector("#draft");
const sendBtn = document.querySelector("#send");
const stopBtn = document.querySelector("#stop");
const stage = document.querySelector("#stage");
const workEl = document.querySelector("#work");
const workBody = document.querySelector("#work-body");

let saved = {};
try { saved = JSON.parse(localStorage.getItem(STORE) || "{}") || {}; } catch {}
// Older samples could persist a credential or a URL containing one.
if (saved.key || /[?#@]/.test(saved.ws || "")) {
  localStorage.removeItem(STORE);
  saved = {};
}
if (saved.ws) {
  wsInput.value = saved.ws;
} else if (typeof location !== "undefined" && location.host) {
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  wsInput.value = proto + "//" + location.host + "/v1/ws";
}


const reviewOption = document.querySelector("#review-option");
const reviewDraft = document.querySelector("#review-draft");
let reviewAvailable = false;
let inTheatre = false;
const drafts = { chat: "", theatre: "" };
let boundKey = "";
function clearDrafts() {
  drafts.chat = drafts.theatre = draftEl.value = "";
}
function connectionEdited() {
  globalThis.noemaAvatar?.reset();
  resetSelection(true);
  boundKey = "";
  if (!socket) return;
  const previous = socket;
  socket = null;
  previous.close();
  finishTurn();
  clearDrafts();
  setStatus("连接设置已更改，请重新连接");
}
function currentConnection() {
  try {
    return Boolean(socket && socket.readyState === WebSocket.OPEN && boundKey &&
      keyInput.value.trim() === boundKey && connectionURL().href === endpoint);
  } catch { return false; }
}
keyInput.addEventListener("input", connectionEdited);
wsInput.addEventListener("input", connectionEdited);
let memoryAvailable = false;
const memoryPanel = document.querySelector("#memory");
const facts = document.querySelector("#facts");
let selectionVersion = 0;
function resetSelection(hide = false) {
  ++selectionVersion;
  if (reviewDraft) reviewDraft.checked = false;
  if (hide && reviewOption) { reviewAvailable = false; reviewOption.hidden = true; }
  if (facts) facts.replaceChildren();
  if (hide && memoryPanel) { memoryPanel.hidden = true; memoryAvailable = false; }
}
function selectedFacts() {
  if (!memoryPanel || memoryPanel.hidden) return [];
  return Array.from(facts.querySelectorAll("input:checked"), el => el.ref);
}
if (memoryPanel) {
  document.querySelector("#load-memory").addEventListener("click", async () => {
    resetSelection();
    if (!memoryAvailable || memoryPanel.hidden || !currentConnection()) return;
    const version = selectionVersion;
    try {
      const groups = await Promise.all(["user", "character"].map(async subject => {
        const res = await fetch("/v1/inspector/records?namespace=memory&subject_id=" + subject, {
          headers: { Authorization: "Bearer " + boundKey }, redirect: "error", cache: "no-store"
        });
        if (!res.ok) throw Error();
        return (await res.json()).records || [];
      }));
      if (version !== selectionVersion) return;
      for (const r of groups.flat().reverse()) {
        const p = r.provenance;
        if (r.status !== "active" || p?.domain !== "real_interaction" || p.claim !== "fact" ||
            p.source !== r.subject_id || !r.payload?.text) continue;
        const row = document.createElement("label");
        row.style.display = "block";
        const box = document.createElement("input");
        box.type = "checkbox";
        box.ref = { subject_id: r.subject_id, event_id: r.event_id, revision: r.revision, consent_generation: r.consent_generation };
        row.append(box, (r.subject_id === "user" ? "我" : "灯織") + " · " + r.payload.text);
        facts.append(row);
      }
      if (!facts.childElementCount) facts.textContent = "还没有可引用的现实事实。可在检查页从原始事件生成事实投影。";
    } catch {
      if (version === selectionVersion) facts.textContent = "读取失败，请核对密钥。";
    }
  });
}
let socket = null;
let sessionId = saved.sessionId || "";
let lastSeq = Number(saved.lastSeq || 0);
let requestId = "";
let runId = "";
let running = false;
const seen = new Set(Array.isArray(saved.seen) ? saved.seen.slice(-400) : []);
let endpoint = wsInput.value;

function rememberFrame(env) {
  if (typeof sessionStorage === "undefined") return;
  let list = [];
  try { list = JSON.parse(sessionStorage.getItem(FRAMES) || "[]"); } catch { list = []; }
  if (!Array.isArray(list)) list = [];
  const payload = env.payload && typeof env.payload === "object" ? env.payload : {};
  const keys = Object.keys(payload);
  list.push({
    seq: typeof env.seq === "number" ? env.seq : null,
    type: env.type || "",
    run_id: env.run_id || "",
    event_id: env.event_id || "",
    created_at: env.created_at || "",
    session_id: env.session_id || "",
    payload_keys: keys,
    payload_bytes: new TextEncoder().encode(JSON.stringify(payload)).byteLength,
  });
  sessionStorage.setItem(FRAMES, JSON.stringify(list.slice(-400)));
}

function persist() {
  localStorage.setItem(STORE, JSON.stringify({
    ws: endpoint,
    sessionId,
    lastSeq,
    seen: [...seen].slice(-400),
  }));
}

function setStatus(text) { statusEl.textContent = text; }

function showWork(on) {
  if (!workEl) return;
  workEl.hidden = !on;
  if (!on) {
    workEl.open = false;
    if (workBody) workBody.textContent = "";
    return;
  }
  if (workBody) workBody.textContent = runId ? runId : "还没有 run_id";
}

function setNote(text, err) {
  noteEl.textContent = text || "";
  noteEl.classList.toggle("err", Boolean(err && text));
}

function markCurrentLine() {
  const asst = logEl.querySelectorAll(".bubble.assistant");
  asst.forEach((n, i) => n.classList.toggle("current", i === asst.length - 1));
}

function line(role, text, id) {
  const node = document.createElement("div");
  node.className = "bubble " + role;
  node.dataset.id = id || "";
  const meta = document.createElement("div");
  meta.className = "meta";
  meta.textContent = role === "user" ? "你" : "灯織";
  const body = document.createElement("p");
  body.className = "body";
  body.textContent = text;
  node.appendChild(meta);
  node.appendChild(body);
  logEl.appendChild(node);
  node.scrollIntoView({ block: "nearest" });
  markCurrentLine();
  return node;
}

function appendAssistant(text, id) {
  if (!text) return;
  const last = logEl.lastElementChild;
  if (last && last.classList.contains("assistant") && !last.dataset.closed) {
    const body = last.querySelector(".body");
    if (body) body.textContent += text;
    else last.textContent += text;
    markCurrentLine();
  } else {
    line("assistant", text, id);
  }
}

function connectionURL() {
  const url = new URL(wsInput.value.trim());
  if (!["ws:", "wss:"].includes(url.protocol) || url.username || url.password ||
      url.hash || url.search || !["/", "/v1/ws"].includes(url.pathname)) {
    throw new Error("请输入无参数的 WebSocket 地址");
  }
  url.pathname = "/v1/ws";
  return url;
}

function bindProtocol(key) {
  const bytes = new TextEncoder().encode(key);
  if (!bytes.length || bytes.length > 4096) throw new Error("请核对密钥");
  const encoded = btoa(String.fromCharCode(...bytes))
    .replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
  return "noema.bind." + encoded;
}

function finishTurn() {
  running = false;
  requestId = "";
  runId = "";
  showWork(false);
  stopBtn.hidden = true;
  sendBtn.hidden = false;
  const last = logEl.lastElementChild;
  if (last) last.dataset.closed = "1";
}

function send(obj) {
  if (!socket || socket.readyState !== WebSocket.OPEN) return false;
  socket.send(JSON.stringify(obj));
  return true;
}

function connect() {
  setNote("");
  resetSelection(true);
  const previous = socket;
  let url, mine;
  try {
    url = connectionURL();
    const same = url.href === endpoint;
    if (same && sessionId) url.searchParams.set("session", sessionId);
    mine = new WebSocket(url, [PROTOCOL, bindProtocol(keyInput.value.trim())]);
    if (!same) {
      clearDrafts();
      endpoint = url.href;
      sessionId = "";
      lastSeq = 0;
      seen.clear();
      logEl.replaceChildren();
      if (typeof sessionStorage !== "undefined") sessionStorage.removeItem(FRAMES);
    }
  } catch {
    setNote("请核对密钥和 WebSocket 地址，地址不能含参数。", true);
    return;
  }
  globalThis.noemaAvatar?.connect(endpoint);
  boundKey = keyInput.value.trim();
  socket = mine;
  if (previous) previous.close();
  finishTurn();
  persist();
  setStatus("连接中");
  socket.addEventListener("open", () => {
    if (mine !== socket) return;
    setStatus(sessionId ? "已连接 · " + sessionId : "已连接");
    if (sessionId) {
      send({ protocol: PROTOCOL, type: "replay", session_id: sessionId, payload: { last_seq: lastSeq } });
    }
  });
  socket.addEventListener("message", (ev) => { if (socket === mine) onFrame(ev.data); });
  socket.addEventListener("close", () => {
    if (socket !== mine) return;
    resetSelection(true);
    globalThis.noemaAvatar?.reset();
    boundKey = "";
    setStatus("已断开");
    finishTurn();
  });
  socket.addEventListener("error", () => {
    if (mine !== socket) return;
    setNote("连不上。展开底部连接，核对地址和密钥。", true);
  });
}

function onFrame(raw) {
  let env;
  try { env = JSON.parse(raw); } catch { setNote("无法解析的帧", true); return; }
  if (!env || typeof env !== "object") return;
  if (env.type === "error" && env.payload?.error === "session revoked" && sessionId && env.session_id === sessionId) {
    sessionId = "";
    lastSeq = 0;
    seen.clear();
    clearDrafts();
    resetSelection(true);
    globalThis.noemaAvatar?.reset();
    finishTurn();
    logEl.replaceChildren();
    if (typeof sessionStorage !== "undefined") sessionStorage.removeItem(FRAMES);
    persist();
    setNote("原会话已停用，再次连接将新建会话。", true);
    return;
  }
  rememberFrame(env);
  if (env.event_id && seen.has(env.event_id)) return;
  if (env.event_id) seen.add(env.event_id);
  if (seen.size > 400) seen.delete(seen.values().next().value);
  if (typeof env.seq === "number" && env.seq > lastSeq) lastSeq = env.seq;
  if (env.session_id) sessionId = env.session_id;
  if (env.run_id) {
    runId = env.run_id;
    if (running) showWork(true);
  }
  const helloSession = env.payload && env.payload.session_id;
  if (env.type === "hello" && helloSession) {
    sessionId = helloSession;
    if (memoryPanel && currentConnection()) {
      const url = new URL(endpoint);
      const sameOrigin = url.host === location.host && url.protocol === (location.protocol === "https:" ? "wss:" : "ws:");
      reviewAvailable = sameOrigin;
      if (reviewOption) reviewOption.hidden = !inTheatre || !reviewAvailable;
      memoryAvailable = Boolean(sameOrigin && env.payload.capabilities?.controlled_memory);
      memoryPanel.hidden = inTheatre || !memoryAvailable;
    }
  }
  persist();
  const text = env.payload && (env.payload.text || env.payload.error || "");
  if (env.type === "hello") {
    globalThis.noemaAvatar?.hello(env.payload?.character_id);
    setStatus("已连接 · " + (sessionId || "未分配"));
  }
  if (env.type === "story_review" && env.client_request_id === requestId) {
    setNote(env.payload?.pending ? "已送至共写审稿，等待你确认。" : "未能提交预览，请核对原稿和审批记录。", !env.payload?.pending);
  }
  if (env.type === "content") {
    running = true;
    stopBtn.hidden = false;
    sendBtn.hidden = true;
    showWork(true);
    appendAssistant(text, env.event_id);
  }
  if (env.type === "done") {
    const last = logEl.lastElementChild;
    const body = last && !last.dataset.closed && last.classList.contains("assistant") && last.querySelector(".body");
    if (text && body && text.startsWith(body.textContent)) body.textContent = text;
    else if (text) appendAssistant(text, env.event_id);
    finishTurn();
  }
  if (env.type === "cancelled") {
    finishTurn();
    setNote("已取消");
  }
  if (env.type === "error") {
    finishTurn();
    setNote(text || "error", true);
  }
  if (env.type === "replay_complete") {
    if (!requestId) finishTurn();
    setStatus("已重放 · " + (sessionId || ""));
  }
}

document.querySelector("#connect").addEventListener("click", connect);
document.querySelector("#form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const message = draftEl.value.trim();
  if (!message || running) return;
  const memory = selectedFacts();
  if (memory.length > 4) { setNote("每轮最多引用四条事实。", true); return; }
  requestId = crypto.randomUUID ? crypto.randomUUID()
    : Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, "0")).join("");
  const ok = send({
    protocol: PROTOCOL,
    type: "chat",
    client_request_id: requestId,
    session_id: sessionId || undefined,
    character_id: "hiori",
    payload: inTheatre ? { message, domain: "fictional_scene", draft_story: Boolean(reviewAvailable && reviewDraft?.checked) } : (memory.length ? { message, memory } : { message }),
  });
  if (!ok) { setNote("还没连上。展开底部连接。", true); return; }
  resetSelection();
  line("user", message, requestId);
  draftEl.value = "";
  runId = "";
  running = true;
  showWork(true);
  stopBtn.hidden = false;
  sendBtn.hidden = true;
  setNote("");
});
stopBtn.addEventListener("click", () => {
  if (!requestId) return;
  send({
    protocol: PROTOCOL,
    type: "cancel",
    client_request_id: requestId,
    session_id: sessionId || undefined,
  });
});

function setMode(gal) {
  if (inTheatre !== gal) {
    drafts[inTheatre ? "theatre" : "chat"] = draftEl.value;
    draftEl.value = drafts[gal ? "theatre" : "chat"];
    resetSelection();
  }
  inTheatre = gal;
  if (reviewOption) reviewOption.hidden = !gal || !reviewAvailable;
  if (memoryPanel) memoryPanel.hidden = gal || !memoryAvailable;
  draftEl.placeholder = gal ? "剧场台词 · 作为虚构场景保存" : "和她说话";
  stage.classList.toggle("gal", gal);
  stage.classList.toggle("chat", !gal);
  document.querySelector("#mode-chat").classList.toggle("on", !gal);
  document.querySelector("#mode-gal").classList.toggle("on", gal);
  markCurrentLine();
}
document.querySelector("#mode-chat").addEventListener("click", () => setMode(false));
document.querySelector("#mode-gal").addEventListener("click", () => setMode(true));

if (sessionId) {
  setStatus("已记住 session " + sessionId + " · 点连接后续上");
}
