"use strict";

const el = (id) => document.getElementById(id);
const states = {
  candidate: "候选", requested: "等待授权", ready: "可继续",
  paused: "已暂停", needs_help: "需要协助", complete: "已完成",
};
const categories = {
  fiction: "虚构", paper: "论文", code: "代码", belief: "信仰或传说", other: "其他资料",
};
const formats = { txt: "TXT", epub: "EPUB", html: "网页快照", "pdf-text": "PDF 导出文本" };
let key = "";
let revision = 0;
let pending = null;

function node(parent, tag, text) {
  const child = document.createElement(tag);
  if (text != null) child.textContent = text;
  parent.appendChild(child);
  return child;
}

function field(parent, label, tag, options) {
  const control = node(node(parent, "label", label + " "), tag);
  for (const [value, name] of Object.entries(options || {})) {
    node(control, "option", name).value = value;
  }
  return control;
}

function button(parent, label, action, secondary = false) {
  const b = node(parent, "button", label);
  b.type = "button";
  if (secondary) b.className = "secondary";
  b.onclick = action;
}

function status(text, error = false) {
  el("status").textContent = text;
  el("status").className = error ? "error" : "";
}

function lock() {
  key = "";
  pending?.abort();
  pending = null;
  el("key").value = el("title").value = el("topic").value = "";
  el("works").replaceChildren();
  el("shelf").hidden = true;
  el("gate").hidden = false;
  el("connect").disabled = false;
  status("");
}

async function request(command) {
  if (pending || !key) return;
  const controller = new AbortController();
  pending = controller;
  const options = {
    headers: { Authorization: "Bearer " + key },
    signal: controller.signal,
    cache: "no-store", redirect: "error", credentials: "omit", mode: "same-origin",
  };
  if (command) {
    options.method = "POST";
    options.headers["Content-Type"] = "application/json";
    options.body = JSON.stringify({ ...command, revision });
  }
  el("connect").disabled = true;
  status("正在核对手记…");
  try {
    const response = await fetch("/v1/activity/", options);
    if (controller.signal.aborted) return;
    if (!response.ok) {
      if (response.status === 401 || !el("gate").hidden) lock();
      const messages = {
        400: "请核对输入、资料格式和篇幅。",
        401: "连接密钥无效，请重新输入。",
        409: "进度已变或作品重复，请刷新后核对。",
        413: "文件过大，最多 4 MiB。",
        429: "本地活动预算已用尽，请检查手记容量。",
      };
      status(messages[response.status] || "无法确认保存结果，请刷新后核对。", true);
      return;
    }
    const archive = await response.json();
    if (controller.signal.aborted) return;
    revision = archive.revision;
    render(archive);
    if (command?.action === "candidate") el("title").value = el("topic").value = "";
    const changed = archive.works.find((w) => w.id === command?.id);
    if (changed?.help) status(changed.help, true);
    else status("共 " + archive.works.length + " 部作品，已记录 " + archive.steps + " 次体验。");
  } catch {
    if (!controller.signal.aborted) status("连接中断，结果未知。请重新读取手记，避免重复操作。", true);
  } finally {
    if (pending === controller) {
      pending = null;
      el("connect").disabled = false;
    }
  }
}

function asBase64(data) {
  let text = "";
  for (let i = 0; i < data.length; i += 8192) {
    text += String.fromCharCode(...data.subarray(i, i + 8192));
  }
  return btoa(text);
}

function resource(parent, work) {
  node(parent, "p", "可以提供一份你有权使用的副本吗？它会保存在 Noema 本机状态目录中。");
  const source = field(parent, "来源与版本（请勿填写密钥或私人链接）", "input");
  source.maxLength = 180;
  const category = field(parent, "资料类别", "select", categories);
  const format = field(parent, "文件类型", "select", formats);
  node(parent, "small", "选文件或粘贴文字，二选一。最多 4 MiB，每章 128 KiB。TXT 和 PDF 导出文字用换页符分章，粘贴时也可用单独一行 ---。网页只接受离线 HTML。");
  const file = field(parent, "授权文件", "input");
  file.type = "file";
  file.accept = ".txt,.epub,.html,.htm";
  const pasted = field(parent, "粘贴文字", "textarea");
  pasted.rows = 4;
  const consent = field(parent, "我有使用权，允许本机保存和逐章读取", "input");
  consent.type = "checkbox";
  button(parent, "提供并校验", async () => {
    const selected = file.files[0];
    if (!consent.checked || !source.value.trim()) return status("请填写来源并确认授权。", true);
    if (!!selected === !!pasted.value || (!selected && format.value === "epub")) {
      return status("请选择一个文件或粘贴资料。EPUB 需要文件。", true);
    }
    const expected = revision;
    const command = {
      action: "provide", id: work.id, source: source.value, category: category.value,
      authorized: true, format: format.value,
    };
    try {
      if (selected?.size > 4194304) throw new RangeError();
      const raw = selected ? new Uint8Array(await selected.arrayBuffer()) :
        new TextEncoder().encode(pasted.value.replace(/^---\r?$/gm, "\f"));
      if (raw.length > 4194304) throw new RangeError();
      if (revision !== expected || !parent.isConnected || !consent.checked) return;
      command.data = asBase64(raw);
      return request(command);
    } catch {
      status("文件不可读或超过 4 MiB。", true);
    }
  });
}

function card(parent, work, entry, index) {
  const d = node(parent, "details");
  d.open = index === work.entries.length - 1;
  node(d, "summary", (work.kind === "story" ? "场景 " : "章节 ") + (index + 1) + " · " + entry.location);
  node(d, "blockquote", entry.quote);
  if (entry.options) node(d, "p", "选项 · " + entry.options.join(" / ") + "　选择 · " + entry.choice);
  node(d, "p", "灯織 · " + entry.character_opinion + entry.question);
  if (entry.user_opinion) node(d, "p", "你 · " + entry.user_opinion);
  const discussion = node(d, "details");
  node(discussion, "summary", "讨论与本地草稿");
  const reply = field(discussion, "你的看法", "textarea");
  reply.maxLength = 500;
  reply.value = entry.user_opinion || "";
  const target = { id: work.id, event_id: entry.event_id };
  button(discussion, "保存我的看法", () => request({ ...target, action: "reply", reply: reply.value }), true);
  const draft = work.drafts?.find((item) => item.event_id === entry.event_id);
  if (draft) {
    node(discussion, "p", "Bangumi 本地草稿 · 你给了 " + draft.user_rating + "/10 · 未发布");
    node(discussion, "p", draft.text);
  } else {
    const rating = field(discussion, "你的评分（1 至 10）", "input");
    rating.type = "number";
    rating.min = 1;
    rating.max = 10;
    button(discussion, "生成 Bangumi 本地草稿", () => request({
      ...target, action: "draft", rating: Number(rating.value),
    }), true);
  }
  const trace = node(d, "details");
  node(trace, "summary", "位置与证据");
  node(trace, "small", entry.event_id + " · " + entry.created_at);
  node(trace, "small", "文字 SHA-256 · " + entry.sha256);
  node(trace, "small", entry.bytes + " 字节 · " + entry.elapsed_us + " μs · 模型 Token " + entry.model_tokens);
}

function render(archive) {
  el("gate").hidden = true;
  el("shelf").hidden = false;
  el("story").hidden = archive.works.some((w) => w.kind === "story");
  el("discover").disabled = !archive.works.some((w) => w.status === "candidate");
  el("works").replaceChildren();
  for (const work of archive.works) {
    const section = node(el("works"), "section");
    const entries = work.entries || [];
    node(section, "h2", work.title);
    node(section, "small", [states[work.status], work.topic, work.total && (entries.length + "/" + work.total),
      categories[work.category], formats[work.format], work.source].filter(Boolean).join(" · "));
    if (work.reason) node(section, "p", work.reason);
    if (work.related_event) node(section, "small", "关联记录 · " + work.related_event);
    if (work.help) node(section, "p", work.help).className = "help";
    if (work.failures) node(section, "small", "失败 " + work.failures + " 次 · 人工恢复 " + work.interventions + " 次");
    if (work.status === "requested") resource(section, work);
    const actions = node(section, "div");
    actions.className = "actions";
    const run = (action) => () => request({ action, id: work.id });
    if (work.status === "ready") {
      button(actions, work.kind === "story" ? "进入下一幕" : "读下一章", run("step"));
      button(actions, "暂停", run("pause"), true);
    }
    if (work.status === "paused") button(actions, "恢复", run("resume"));
    entries.forEach((e, i) => card(section, work, e, i));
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
el("candidate").onclick = () => request({ action: "candidate", title: el("title").value, topic: el("topic").value });
el("story").onclick = () => request({ action: "story" });
el("discover").onclick = () => request({ action: "discover" });
