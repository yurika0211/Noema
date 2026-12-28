"use strict";

const el = id => document.getElementById(id);
const form = el("filter");
const results = el("results");
const message = el("status");
let before = "";
let generation = 0;

function clearRecords() {
  generation++;
  before = "";
  results.replaceChildren();
  el("more").hidden = true;
  message.textContent = "";
}

function scope() {
  return {subject_id: el("subject").value, namespace: el("scope").value};
}

async function request(path, body) {
  const response = await fetch("/v1/inspector/" + path, {
    method: body ? "POST" : "GET",
    headers: {Authorization: "Bearer " + el("key").value.trim(), "Content-Type": "application/json"},
    body: body && JSON.stringify(body),
    cache: "no-store",
  });
  if (!response.ok) {
    if (path.startsWith("erase/")) {
      const reasons = {
        404: "没有找到协议记录，或当前引擎不支持整会话撤回。",
        409: "请先关闭该会话的连接并退出命令行聊天。若会话已更新或确认已失效，请重新核对。",
        410: "该会话已撤回，原 ID 已停用。",
        422: "请切回原来的引擎和会话目录。",
        503: "清理尚未确认完成。请保留会话 ID，稍后重新核对并重试。",
      };
      if (reasons[response.status]) throw new Error(reasons[response.status]);
    }
    throw new Error(response.status === 401 ? "密钥无效" :
      response.status === 409 ? "版本已更新，请重新查询。" : "请求失败，状态码 " + response.status);
  }
  return response.json();
}

function element(tag, text) {
  const node = document.createElement(tag);
  node.textContent = text;
  return node;
}

function card(record) {
  const article = document.createElement("article");
  const source = record.provenance || {};
  const text = record.payload?.text || "";
  article.append(element("strong", [record.subject_id, record.kind || record.namespace,
    record.status, "v" + record.revision].join(" · ")),
    element("p", text || "无正文"),
    element("p", [record.event_id, record.session_id && "会话 " + record.session_id, source.source, source.domain,
      source.claim, record.created_at].filter(Boolean).join(" · ")));
  if (record.status === "deleted") return article;
  const controls = document.createElement("nav");
  const ref = {subject_id:record.subject_id, namespace:record.namespace,
    event_id:record.event_id, revision:record.revision};
  function add(label, action, prepare) {
    const button = element("button", label);
    if (action === "delete") button.className = "danger";
    button.addEventListener("click", async () => {
      const data = prepare();
      if (!data) return;
      clearRecords();
      const current = generation;
      try {
        await request(action === "project" ? "project" : "revise", data);
        if (current === generation) await load();
      } catch (err) {
        if (current === generation) message.textContent = err.message;
      }
    });
    controls.append(button);
  }
  if (record.status === "active") {
    if (source.source_id === record.event_id) add("纠正", "correct", () => {
      const replacement = prompt("纠正这条记录", text)?.trim();
      return replacement && {...ref, action:"correct", text:replacement};
    });
    add("设为过期", "expire", () => confirm("将这条记录设为过期？") && {...ref, action:"expire"});
    if (record.namespace === "event" && !source.fictional && text) {
      add("投影原话", "project", () => confirm("按当前主体投影这条原话？") &&
        {subject_id:record.subject_id, event_id:record.event_id, revision:record.revision, claim:"fact"});
    }
  }
  add("删除", "delete", () =>
    confirm("永久删除账本中来源事件的双方记录和全部相关投影？协议回放和 SDK 会话仍保留。") &&
    {...ref, action:"delete"});
  article.append(controls);
  return article;
}

async function load(mode = "list") {
  if (!form.reportValidity()) return;
  const cursor = mode === "more" ? before : "";
  clearRecords();
  const current = generation;
  const query = el("query").value.trim();
  const params = new URLSearchParams({...scope(), status:el("state").value});
  if (cursor) params.set("before_event_id", cursor);
  message.textContent = "正在查询…";
  try {
    if (mode === "search") {
      if (scope().namespace !== "event") throw new Error("索引只覆盖事件，请先选择事件范围。");
      const {hits} = await request("search", {...scope(), query});
      if (current !== generation) return;
      for (const hit of hits || []) {
        const row = document.createElement("article");
        row.append(element("p", hit.content), element("small", hit.subject_id + " · " + hit.event_id +
          " · " + Number(hit.score).toFixed(3)));
        results.append(row);
      }
      message.textContent = "本地主体索引 · " + (hits || []).length;
      return;
    }
    const data = mode === "recall" ? await request("recall", {...scope(), query}) :
      await request("records?" + params);
    if (current !== generation) return;
    const records = data.records || [];
    for (const record of records.slice().reverse()) results.append(card(record));
    before = data.next_before_event_id || "";
    el("more").hidden = !before;
    message.textContent = (mode === "recall" ? "有效事实" : "本页记录") + " · " + records.length;
  } catch (err) {
    if (current === generation) message.textContent = err.message;
  }
}
form.addEventListener("input", clearRecords);
form.addEventListener("submit", ev => { ev.preventDefault(); load(); });
el("recall").addEventListener("click", () => load("recall"));
el("more").addEventListener("click", () => load("more"));
el("search").addEventListener("click", () => load("search"));

el("session").addEventListener("input", clearRecords);
el("erase").addEventListener("submit", async ev => {
  ev.preventDefault();
  if (!el("key").reportValidity()) return;
  const session_id = el("session").value.trim();
  if (!session_id) return;
  clearRecords();
  const current = generation;
  try {
    const preview = await request("erase/preview", {session_id});
    if (current !== generation) return;
    const title = preview.pending ? "上一次清理未完成，将继续处理。" : "最新协议序号 " + preview.last_seq + "。";
    const typed = prompt(title + "\n撤回整个会话 " + session_id + " 的双方记录、投影、回放和本机引擎会话？此操作不可撤销。\n请在两分钟内重新输入完整会话 ID 确认。");
    if (typed !== session_id) {
      message.textContent = "未确认操作。";
      return;
    }
    message.textContent = "正在清理…";
    await request("erase/confirm", {session_id, confirm:typed, token:preview.token});
    if (current !== generation) return;
    el("session").value = "";
    message.textContent = "会话已撤回，原 ID 已停用。";
  } catch (err) {
    if (current === generation) message.textContent = err.message;
  }
});
