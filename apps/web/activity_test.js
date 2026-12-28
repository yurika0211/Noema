"use strict";

// No framework or browser storage. Exercise the actual page script in a
// minimal DOM. With a fresh test server the same interactions hit real HTTP.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const html = fs.readFileSync(__dirname + "/activity.html", "utf8");
const src = fs.readFileSync(__dirname + "/activity.js", "utf8");
assert.match(html, /href="\/tokens\.css"/);
assert.doesNotMatch(src, /innerHTML|outerHTML|localStorage|sessionStorage|access_token|insertAdjacentHTML/);
const server = process.argv[2];
if (server) assert.match(server, /^http:\/\/127\.0\.0\.1:\d+$/);

class Element {
  constructor(tag) {
    this.tag = tag;
    this.children = [];
    this.value = "";
    this.files = [];
    this.hidden = false;
    this.isConnected = true;
  }
  click() {
    assert.equal(this.tag, "a");
    assert.equal(this.download, "noema-bangumi-local.json");
    assert.equal(this.href, "blob:local");
    downloads.push(blob);
  }
  appendChild(node) { this.children.push(node); }
  replaceChildren() { this.children = []; }
  all() { return [this, ...this.children.flatMap((child) => child.all())]; }
}
const dom = Object.fromEntries(Array.from(html.matchAll(/id="([^"]+)"/g), ([, id]) => [id, new Element(id)]));
let hide;
const calls = [];
const downloads = [];
let blob;
let tamper = false;
const fixture = { revision: 0, steps: 0, works: [] };
const secret = "activity-test-only";
const sandbox = {
  document: { getElementById: (id) => dom[id], createElement: (tag) => new Element(tag) },
  window: { addEventListener(type, fn) { if (type === "pagehide") hide = fn; } },
  AbortController, TextEncoder, btoa, Blob,
  URL: {
    createObjectURL(data) { blob = data; return "blob:local"; },
    revokeObjectURL() { blob = null; },
  },
  setTimeout(fn) { fn(); },
  async fetch(url, opts) {
    calls.push([url, opts]);
    if (server) {
      const response = await fetch(server + url, opts);
      if (tamper && response.headers.has("Content-Disposition")) {
        return new Response((await response.text()) + "changed", { headers: response.headers });
      }
      return response;
    }
    return { ok: true, json: async () => fixture };
  },
};
vm.createContext(sandbox);
vm.runInContext(src, sandbox);
const control = (label) => {
  const node = dom.works.all().find((n) => n.textContent?.startsWith(label));
  assert.ok(node, label);
  return node.tag === "label" ? node.children[0] : node;
};
const last = () => JSON.parse(calls.at(-1)[1].body);
async function run() {
  dom.key.value = secret;
  await dom.connect.onclick();
  assert.equal(dom.key.value, "");
  assert.equal(dom.shelf.hidden, false);
  dom.title.value = "<img src=x onerror=alert(1)>";
  dom.topic.value = "天文";
  const book = { id: "book-1", kind: "reading", title: dom.title.value, status: "candidate" };
  fixture.works.push(book);
  fixture.revision++;
  await dom.candidate.onclick();
  assert.equal(last().revision, 0);
  assert.equal(control("<img").tag, "h2");
  book.status = "requested";
  fixture.revision++;
  await dom.discover.onclick();
  control("来源与版本").value = "原创测试";
  control("资料类别").value = "fiction";
  control("文件类型").value = "txt";
  control("粘贴文字").value = "星星\n---\n深空";
  await control("提供并校验").onclick();
  assert.equal(calls.length, 3, "consent required");
  control("我有使用权").checked = true;
  book.status = "ready";
  fixture.revision++;
  await control("提供并校验").onclick();
  assert.equal(last().authorized, true);
  assert.equal(Buffer.from(last().data, "base64").toString(), "星星\n\f\n深空");
  book.entries = [{ quote: "星星", event_id: "fixture" }];
  fixture.revision++;
  await control("读下一章").onclick();
  assert.equal(last().action, "step");
  assert.equal(control("星星").tag, "blockquote");
  assert.ok(!dom.works.all().some((n) => n.textContent?.includes("深空")));
  if (server) {
    await control("暂停").onclick();
    await dom.refresh.onclick();
    await control("恢复").onclick();
    await control("读下一章").onclick();
    assert.equal(control("深空").tag, "blockquote");
    await dom.story.onclick();
    for (let i = 0; i < 3; i++) await control("进入下一幕").onclick();
    assert.ok(control("两页纸之间"));
    control("你的看法").value = "我喜欢另一段。";
    await control("保存我的看法").onclick();
    assert.ok(control("你 · 我喜欢另一段"));
    control("你的评分").value = "8";
    await control("生成 Bangumi 本地草稿").onclick();
    assert.ok(control("Bangumi 本地草稿"));
    // The first chapter is historical. Only the latest draft can be exported.
    assert.ok(!dom.works.all().some((n) => n.textContent === "生成脱敏预览"));
    control("你的评分").value = "7";
    await control("生成 Bangumi 本地草稿").onclick();
    control("Bangumi 作品条目编号").value = "321";
    await control("生成脱敏预览").onclick();
    await control("取消此次预览").onclick();
    control("Bangumi 作品条目编号").value = "123";
    await control("生成脱敏预览").onclick();
    const preview = dom.works.all().find((n) => n.tag === "pre").textContent;
    assert.doesNotMatch(preview, /星星|深空|天文|原创测试|onerror|user_rating|另一段/);
    assert.equal(JSON.parse(preview).author, "AI 角色灯織");
    await control("确认并下载到本机").onclick();
    assert.equal(last().action, "review", "consent required for download");
    control("我已核对作品编号").checked = true;
    await control("确认并下载到本机").onclick();
    assert.equal(downloads.length, 1);
    assert.equal(await downloads[0].text(), preview);
    assert.equal(blob, null);
    assert.ok(control("本机导出记录"));
    control("我已核对作品编号").checked = true;
    tamper = true;
    await control("再次下载原文件").onclick();
    assert.equal(downloads.length, 1, "changed attachment must never download");
    assert.match(dom.status.textContent, /不一致/);
    tamper = false;
    dom["external-title"].value = "旧船票";
    dom["external-source"].value = "合成测试";
    dom["external-save"].value = "dock";
    await dom.external.onclick();
    assert.equal(last().action, "export", "source needs permission");
    dom["external-consent"].checked = true;
    await dom.external.onclick();
    assert.equal(last().action, "external");
    await control("结果不明，停止录入").onclick();
    control("已核对的当前存档").value = "dock";
    control("我已在原作").checked = true;
    await control("确认存档").onclick();
    control("这一幕的存档编号").value = "dock";
    control("章节或场景名").value = "码头";
    control("台词").value = "几点了？";
    control("实际可见的选项").value = "上船\n核对船票";
    control("你实际选了哪").value = "上船";
    control("下一存档编号").value = "deck";
    control("我有权保存这些内容").checked = true;
    await control("保存这幕").onclick();
    assert.ok(control("你实际选择 · 上船"));
    assert.ok(control("选项 · 上船 / 核对船票　灯織倾向 · 核对船票"));
  }
  for (const [url, opts] of calls) {
    assert.equal(url, "/v1/activity/");
    assert.equal(opts.headers.Authorization, "Bearer " + secret);
    assert.equal(opts.cache, "no-store");
    assert.equal(opts.redirect, "error");
    assert.ok(!opts.body?.includes(secret));
  }
  hide();
  assert.equal(dom.works.children.length, 0);
  assert.equal(dom.shelf.hidden, true);
  const count = calls.length;
  await dom.refresh.onclick();
  assert.equal(calls.length, count, "lock must discard key");
  console.log("activity UI ok", server ? "local HTTP" : "fixture", count, "requests");
}
run().catch((err) => { console.error(err); process.exitCode = 1; });
