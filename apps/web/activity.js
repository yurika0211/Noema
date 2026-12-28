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

function clearExternal() {
  el("external-title").value = el("external-source").value = el("external-save").value = "";
  el("external-consent").checked = false;
}

function lock() {
  clearExternal();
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

async function request(command, expectedFile) {
  let downloaded = false;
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
        409: "进度已变、作品重复或条目已关联，请刷新后核对。",
        413: "文件过大，最多 4 MiB。",
        429: "本地活动预算已用尽，请检查手记容量。",
      };
      status(messages[response.status] || "无法确认保存结果，请刷新后核对。", true);
      return;
    }
    if (command?.action === "export") {
      const content = await response.text();
      if (controller.signal.aborted) return;
      if (response.headers.get("Content-Disposition") !== 'attachment; filename="noema-bangumi-local.json"' ||
          !expectedFile || content !== expectedFile) {
        return status("文件与审核内容不一致，已中止下载。请刷新后核对。", true);
      }
      const url = URL.createObjectURL(new Blob([content], { type: "application/json" }));
      try {
        const a = document.createElement("a");
        a.href = url;
        a.download = "noema-bangumi-local.json";
        a.click();
        downloaded = true;
      } finally {
        setTimeout(() => URL.revokeObjectURL(url), 1000);
      }
      return;
    }
    const archive = await response.json();
    if (controller.signal.aborted) return;
    revision = archive.revision;
    render(archive);
    if (command?.action === "candidate") el("title").value = el("topic").value = "";
    if (command?.action === "external") clearExternal();
    const changed = archive.works.find((w) => w.id === command?.id);
    if (changed?.help) status(changed.help, true);
    else status("共 " + archive.works.length + " 部作品，已记录 " + archive.steps + " 次体验。");
  } catch {
    if (!controller.signal.aborted) status("连接中断，结果未知。请重新读取手记，避免重复操作。", true);
  } finally {
    if (pending === controller) {
      pending = null;
      el("connect").disabled = false;
      if (downloaded) await request();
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

function manualScene(parent, work) {
  node(parent, "small", "已导入 " + (work.entries?.length || 0) + " 幕 · 当前存档 " + work.save);
  const d = node(parent, "details");
  if (work.status === "needs_help") {
    node(d, "summary", "人工核对存档");
    const save = field(d, "已核对的当前存档编号", "input");
    const confirm = field(d, "我已在原作中核实进度，可以继续录入", "input");
    confirm.type = "checkbox";
    button(d, "确认存档", () => {
      if (!confirm.checked || save.value !== work.save) return status("请先核对原作中的存档编号。", true);
      return request({ action: "confirm_save", id: work.id, authorized: true, save: save.value });
    });
    return;
  }
  node(d, "summary", "录入已看到的一幕");
  node(d, "small", "按原作顺序录入一幕。只保存已观察文字，不读取游戏、操作按键或载入存档文件。");
  const save = field(d, "这一幕的存档编号", "input");
  const chapter = field(d, "章节或场景名", "input");
  const dialogue = field(d, "台词（最多 4096 字）", "textarea");
  dialogue.rows = 5;
  const options = field(d, "实际可见的选项（每行一个，最多 12 项，可空）", "textarea");
  const selected = field(d, "你实际选了哪一项（无选项请留空）", "input");
  const next = field(d, "下一存档编号（结尾留空）", "input");
  const final = field(d, "剧情已结束，本幕没有选项或下一存档", "input");
  final.type = "checkbox";
  const confirm = field(d, "我有权保存这些内容，已核实本幕与存档顺序", "input");
  confirm.type = "checkbox";
  button(d, "保存这幕", () => {
    if (!confirm.checked) return status("请先核实并确认本幕。", true);
    return request({
      action: "observe", id: work.id, authorized: true,
      scene: {
        save: save.value.trim(), chapter: chapter.value.trim(), dialogue: dialogue.value,
        options: options.value.split("\n").map((s) => s.trim()).filter(Boolean),
        selected: selected.value.trim(), next_save: next.value.trim(), final: !!final.checked,
      },
    });
  });
  button(d, "结果不明，停止录入", () => request({ action: "uncertain", id: work.id }), true);
}

function reviewDraft(parent, work, draft, target, latest) {
  const review = draft.review;
  if (review?.issued_at) {
    node(parent, "small", "本机导出记录 · 条目 " + review.subject_id + " · " + review.issued_at + " · SHA-256 " + review.sha256);
  }
  if (!latest || work.status === "needs_help") {
    node(parent, "small", "请先核对进度。只有最新一条体验可导出。");
    return;
  }
  node(parent, "small", "仅导出脱敏 JSON，不登录或发布。请勿填写账号。导出后本机将固定这部作品对应的条目。");
  if (!review) {
    const subject = field(parent, "Bangumi 作品条目编号（数字）", "input");
    subject.inputMode = "numeric";
    subject.maxLength = 9;
    const prior = work.drafts.find((d) => d.review?.issued_at);
    if (prior) {
      subject.value = prior.review.subject_id;
      subject.readOnly = true;
    }
    button(parent, "生成脱敏预览", () => {
      if (!/^[1-9][0-9]{0,8}$/.test(subject.value)) return status("请填写 1 至 9 位正整数条目编号。", true);
      return request({ ...target, action: "review", subject_id: subject.value });
    });
    return;
  }
  node(parent, "p", "即将导出的全部内容");
  node(parent, "pre", review.preview);
  const consent = field(parent, "我已核对作品编号、AI 身份和全文，仅授权在本机下载这一份", "input");
  consent.type = "checkbox";
  button(parent, review.issued_at ? "再次下载原文件" : "确认并下载到本机", () => {
    if (!consent.checked) return status("请先审核并确认下载内容。", true);
    consent.checked = false;
    return request({ ...target, action: "export", authorized: true, review_sha256: review.sha256 }, review.preview);
  });
  if (!review.issued_at) {
    button(parent, "取消此次预览", () => request({ ...target, action: "cancel_review" }), true);
  }
}

function card(parent, work, entry, index) {
  const d = node(parent, "details");
  d.open = index === work.entries.length - 1;
  node(d, "summary", (work.kind === "story" ? "场景 " : "章节 ") + (index + 1) + " · " + entry.location);
  if (entry.chapter) node(d, "p", entry.chapter + (entry.next_save ? " · 下一存档 " + entry.next_save : " · 结尾"));
  node(d, "blockquote", entry.quote);
  if (entry.options) node(d, "p", "选项 · " + entry.options.join(" / ") + "　灯織倾向 · " + entry.choice);
  if (entry.selected) node(d, "p", "你实际选择 · " + entry.selected);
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
    discussion.open = !!draft.review;
    reviewDraft(discussion, work, draft, target, index === work.entries.length - 1);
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
  el("story").hidden = archive.works.some((w) => w.id === "story");
  el("discover").disabled = !archive.works.some((w) => w.status === "candidate");
  el("works").replaceChildren();
  for (const work of archive.works) {
    const section = node(el("works"), "section");
    const entries = work.entries || [];
    node(section, "h2", work.title);
    node(section, "small", [states[work.status], work.topic, work.total && (entries.length + "/" + work.total),
      categories[work.category], work.format === "manual-scene/v1" ? "手动剧情" : formats[work.format], work.source].filter(Boolean).join(" · "));
    if (work.reason) node(section, "p", work.reason);
    if (work.related_event) node(section, "small", "关联记录 · " + work.related_event);
    if (work.help) node(section, "p", work.help).className = "help";
    if (work.failures) node(section, "small", "失败 " + work.failures + " 次 · 人工恢复 " + work.interventions + " 次");
    if (work.status === "requested") resource(section, work);
    const actions = node(section, "div");
    actions.className = "actions";
    const run = (action) => () => request({ action, id: work.id });
    const manual = work.format === "manual-scene/v1";
    if (manual && ["ready", "needs_help"].includes(work.status)) manualScene(section, work);
    if (work.status === "ready") {
      if (!manual) button(actions, work.kind === "story" ? "进入下一幕" : "读下一章", run("step"));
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
el("external").onclick = () => {
  if (!el("external-consent").checked) return status("请确认有权在本机保存该作品的剧情。", true);
  return request({
    action: "external", title: el("external-title").value, source: el("external-source").value,
    save: el("external-save").value.trim(), authorized: true,
  });
};
