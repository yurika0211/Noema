"use strict";

const el = (id) => document.getElementById(id);
const states = {
  pending: "待审", rejected: "已拒绝", cancelled: "已撤回", expired: "已过期",
  saved: "已保存", superseded: "原稿已更新", failed: "保存失败", unknown: "结果未知",
};
let key = "";
let requestInFlight = null;
let current = null;
let editingBase = "";

function node(parent, tag, text) {
  const child = document.createElement(tag);
  child.textContent = text ?? "";
  parent.appendChild(child);
  return child;
}

function status(text, error = false) {
  el("status").textContent = text;
  el("status").className = error ? "error" : "";
}

function lock() {
  requestInFlight?.abort();
  requestInFlight = current = null;
  editingBase = key = "";
  el("key").value = el("goal").value = el("draft").value = "";
  el("story").textContent = el("hash").textContent = "";
  el("pending").replaceChildren();
  el("audit").replaceChildren();
  el("desk").hidden = true;
  el("gate").hidden = false;
  el("connect").disabled = false;
  status("");
}

function loadDraft() {
  editingBase = current.base_sha256;
  el("draft").value = current.story;
  el("goal").value = "";
}

function details(parent, item, summary) {
  const d = node(parent, "details");
  node(d, "summary", summary);
  const b = item.binding;
  node(d, "small", "主体 " + b.owner + " · 会话 " + b.session_id);
  node(d, "small", "运行 " + b.run_id + " · 调用 " + b.tool_call_id);
  node(d, "small", "提案 " + b.id + " · " + item.created_at);
  node(d, "small", "审批摘要 " + b.digest);
  node(d, "small", "原稿 SHA-256 " + item.base_sha256);
  node(d, "small", "新稿 SHA-256 " + item.sha256);
  if (item.resolved_at) node(d, "small", "处理时间 " + item.resolved_at);
  if (item.shared_episode) {
    node(d, "p", "共同经历 · " + item.shared_episode.goal);
    node(d, "small", item.shared_episode.id);
  }
}

function preview(item) {
  const card = node(el("pending"), "article");
  const source = item.source === "manual" ? "手动提案" : "宿主提案";
  node(card, "small", source + " · " + item.bytes + " 字节 · 到期 " + new Date(item.expires_at).toLocaleString());
  node(card, "h3", item.goal);
  node(card, "pre", item.text);
  details(card, item, "查看调用与内容摘要");
  const action = current.story ? "覆盖" : "创建";
  const consent = node(node(card, "label", "我已核对全文，允许本次" + action + " " + current.target + " "), "input");
  consent.type = "checkbox";
  consent.checked = false;
  const actions = node(card, "div");
  actions.className = "actions";
  const submit = (label, choice, style) => {
    const button = node(actions, "button", label);
    button.type = "button";
    button.className = style;
    button.onclick = () => {
      if (button.disabled || !current?.pending.includes(item)) return;
      return request(choice, item.binding);
    };
    return button;
  };
  const approve = submit("仅批准这一次", "approve", "");
  approve.disabled = true;
  consent.disabled = current.blocked || item.base_sha256 !== current.base_sha256;
  consent.onchange = () => { approve.disabled = !consent.checked || consent.disabled; };
  submit("拒绝", "reject", "reject");
  submit("撤回提案", "cancel", "secondary");
}

function render(next, action) {
  const dirty = current && (el("draft").value !== current.story || el("goal").value);
  current = next;
  el("gate").hidden = true;
  el("desk").hidden = false;
  el("warning").hidden = !next.blocked;
  el("story").textContent = next.blocked ? "暂不可用" : next.story || "还没有保存的故事。";
  el("hash").textContent = next.blocked ? "" : "SHA-256 " + next.base_sha256;
  el("pending").replaceChildren();
  for (const item of next.pending) preview(item);
  if (!next.pending.length) node(el("pending"), "p", "暂无待审提案。");
  el("audit").replaceChildren();
  for (const item of [...next.audit].reverse()) {
    details(el("audit"), item, states[item.status] + " · " + item.created_at + " · " + item.bytes + " 字节");
  }
  if (!dirty || action === "propose") loadDraft();
  el("propose").disabled = next.blocked;
  el("reset").disabled = next.blocked;
  status("待审 " + next.pending.length + " 份。最近的处理结果可在审计记录中核对。");
}

async function request(action = "", body) {
  if (!key || requestInFlight) return;
  const controller = new AbortController();
  requestInFlight = controller;
  const opts = {
    headers: { Authorization: "Bearer " + key },
    signal: controller.signal, cache: "no-store", redirect: "error",
    credentials: "omit", mode: "same-origin",
  };
  if (action) {
    opts.method = "POST";
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  el("connect").disabled = true;
  el("goal").readOnly = el("draft").readOnly = true;
  status("正在核对原稿与审计记录…");
  try {
    const response = await fetch("/v1/approval/" + action, opts);
    if (controller.signal.aborted) return;
    if (!response.ok) {
      if (response.status === 401 || !current) lock();
      const messages = {
        400: "请核对修改目标、正文和字数。",
        401: "连接密钥无效，请重新输入。",
        409: "原稿或审批状态已变，或正文没有变化。请刷新后核对。",
        413: "稿件过大。",
        429: "待审或审计记录已达上限。",
      };
      return status(messages[response.status] || "结果未知。请刷新并核对审计记录，勿重复提交。", true);
    }
    const next = await response.json();
    if (!controller.signal.aborted) render(next, action);
  } catch {
    if (!controller.signal.aborted) {
      if (!current) lock();
      status("连接中断。请重新读取审计记录，勿重复提交。", true);
    }
  } finally {
    if (requestInFlight === controller) {
      requestInFlight = null;
      el("connect").disabled = false;
      el("goal").readOnly = el("draft").readOnly = false;
    }
  }
}

el("connect").onclick = () => {
  key = el("key").value.trim();
  el("key").value = "";
  if (!key) return status("请填写连接密钥。", true);
  return request();
};
el("lock").onclick = lock;
window.addEventListener("pagehide", lock);
el("refresh").onclick = () => request();
el("reset").onclick = () => { if (current && !requestInFlight) loadDraft(); };
el("propose").onclick = () => {
  if (!current || current.blocked) return;
  const goal = el("goal").value.trim();
  const text = el("draft").value;
  if (editingBase !== current.base_sha256) return status("编辑期间原稿有更新。请先保留你的改动，再载入原稿重新核对。", true);
  if (!goal || !text.trim() || text === current.story) return status("请填写目标，并修改故事正文。", true);
  if (new TextEncoder().encode(text).length > 65536) return status("正文不能超过 64 KiB。", true);
  return request("propose", { goal, text, base_sha256: editingBase });
};
