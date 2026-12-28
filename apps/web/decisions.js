(() => {
  const el = id => document.getElementById(id);
  const reason = {
    disabled: "未开启", paused: "关系已暂停", dnd: "免打扰", daily_limit: "达到总上限",
    soft_limit: "自动联系额度不足", expired: "已过期", stale_event: "事件已过时",
    repeat_topic: "同一主题已提醒", insufficient_progress: "等待更多进度",
    completed_chat: "一轮对话已完成", repeated_progress: "近期已有多次进度",
    not_authorized: "未授权", cooldown: "邀请冷却中",
    invite: "邀请", explore: "建议", skip: "跳过", wait: "等待",
    pending: "等待回复", accept: "已接受，可手动接通演练", consumed: "演练已使用", decline: "已拒绝", revoked: "已撤销",
    reading: "阅读", story: "故事", chat: "对话", forming: "形成中", active: "活跃", dormant: "已搁置",
  };
  const label = value => reason[value] || value;
  const when = value => new Date(value).toLocaleString();
  let key = "";
  let generation = 0;
  let busy = false;
  let dirty = false;

  function lock() {
    generation++;
    key = "";
    busy = dirty = false;
    el("unlock").hidden = false;
    el("panel").hidden = true;
    for (const id of ["unlock", "preferences", "schedule"]) el(id).reset();
    el("key").value = "";
    for (const id of ["inbox", "reminders", "evidence", "profile", "budget", "status"]) el(id).textContent = "";
  }

  function renderList(id, items, emptyText) {
    const list = el(id);
    list.textContent = items.length ? "" : emptyText;
    for (const item of items) {
      const row = document.createElement("li");
      const text = document.createElement("span");
      text.textContent = when(item.due_at || item.at) + " · " + item.text;
      if (item.skipped) text.textContent += " · 已跳过（" + label(item.skipped) + "）";
      if (item.answer) text.textContent += " · " + label(item.answer);
      row.appendChild(text);
      function button(title, path, body) {
        const b = document.createElement("button");
        b.type = "button";
        b.textContent = title;
        b.addEventListener("click", () => send(path, "POST", body));
        row.appendChild(b);
      }
      if (item.answer === "pending") {
        button("接受", "respond", {id: item.id, answer: "accept"});
        button("拒绝", "respond", {id: item.id, answer: "decline"});
      }
      button(item.due_at && !item.skipped ? "撤销" : "移除", "cancel", {id: item.id});
      list.appendChild(row);
    }
  }

  function render(data) {
    el("unlock").hidden = true;
    el("panel").hidden = false;
    el("retry").hidden = !data.needs_attention;
    const p = data.preferences;
    if (!dirty) {
      for (const id of ["enabled", "invitations", "suggestions", "dnd"]) el(id).checked = p[id];
      el("mode").value = p.mode;
      el("limit").value = p.daily_limit;
      el("from").value = p.quiet_from;
      el("to").value = p.quiet_to;
      el("zone").value = data.selected_at.startsWith("0001-")
        ? Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC" : p.time_zone;
    }
    el("add").disabled = !p.enabled || p.mode === "paused";
    const b = data.budget;
    el("budget").textContent = "总计 " + b.used + "/" + p.daily_limit +
      " · 自动 " + b.automatic_used + "/" + b.automatic_limit +
      (b.blocked ? " · " + label(b.blocked) : "") +
      (new Date(b.next_invite) > new Date() ? " · 邀请冷却至 " + when(b.next_invite) : "");
    renderList("reminders", data.reminders, "没有待办约定");
    renderList("inbox", data.inbox.slice().reverse(), "收件箱为空");
    const last = data.last;
    const show = choice => label(choice.action) + "（" + label(choice.reason) + "）" +
      (choice.source ? "，依据 " + choice.source : "");
    el("evidence").textContent = last ?
      label(last.trigger.kind) + " " + last.trigger.event_id + " · " + show(last.actual) +
      "。移除历史后 " + show(last.without_history) : "尚无完成事件";
    const c = data.cognition;
    el("profile").textContent = "精力 " + c.energy + " · 好奇 " + c.curiosity + " · 无聊 " +
      c.boredom + " · 社交 " + c.social_drive + " · 专注 " + c.focus + "。" +
      c.interests.map(item => label(item.topic) + " " + label(item.stage) + "（7 天内 " + item.count + " 次）").join(" · ");
  }

  async function send(path = "", method = "GET", body) {
    if (!key || busy) return;
    busy = true;
    const current = generation;
    try {
      const headers = {Authorization: "Bearer " + key};
      if (body) headers["Content-Type"] = "application/json";
      const response = await fetch("/v1/decisions/" + path, {
        method, headers, body: body && JSON.stringify(body), cache: "no-store", redirect: "error",
      });
      if (current !== generation) return;
      if (!response.ok) {
        if (response.status === 401 || response.status === 403) {
          lock();
          el("status").textContent = "鉴权失败，请检查绑定密钥。";
        } else {
          el("status").textContent = response.status === 400 ? "请检查时区、静默时段和未来的到期时间。" :
            response.status === 503 ? "写入失败，请检查本地存储。" : "状态已变化或未获授权，请刷新后重试。";
        }
        return;
      }
      const data = await response.json();
      if (current !== generation) return;
      if (path === "preferences" || method === "DELETE") dirty = false;
      if (path === "reminders" || method === "DELETE") el("schedule").reset();
      render(data);
      el("status").textContent = method === "GET" ? "已刷新" : "已更新";
    } catch {
      if (current === generation) el("status").textContent = "请求未确认，请刷新核对结果。";
    } finally {
      if (current === generation) busy = false;
    }
  }

  el("unlock").addEventListener("submit", event => {
    event.preventDefault();
    if (busy) return;
    key = el("key").value.trim();
    el("key").value = "";
    return send();
  });
  el("lock").addEventListener("click", lock);
  window.addEventListener("pagehide", lock);
  el("refresh").addEventListener("click", () => send());
  el("retry").addEventListener("click", () => send("retry", "POST"));
  el("clear").addEventListener("click", () => {
    if (window.confirm("清除本页的约定、邀请和经历记录，并关闭联系？")) return send("", "DELETE");
  });
  el("preferences").addEventListener("input", () => { dirty = true; });
  el("preferences").addEventListener("submit", event => {
    event.preventDefault();
    return send("preferences", "PUT", {
      mode: el("mode").value, enabled: el("enabled").checked,
      invitations: el("invitations").checked, suggestions: el("suggestions").checked,
      daily_limit: Number(el("limit").value), dnd: el("dnd").checked,
      quiet_from: el("from").value, quiet_to: el("to").value, time_zone: el("zone").value.trim(),
    });
  });
  el("schedule").addEventListener("submit", event => {
    event.preventDefault();
    const date = new Date(el("due").value);
    if (!(date > new Date())) {
      el("status").textContent = "请选择未来的到期时间。";
      return;
    }
    return send("reminders", "POST", {text: el("text").value, due_at: date.toISOString()});
  });
})();
