// Run from repository root on Linux with Node 22, Playwright and Chromium.
// Only temporary Noema state and synthetic inputs are used. No provider calls.
const {chromium} = require("playwright");
const {spawn} = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const assert = require("node:assert/strict");
const {once} = require("node:events");
const {randomUUID} = require("node:crypto");
const {setTimeout: delay} = require("node:timers/promises");

const root = fs.mkdtempSync(path.join(os.tmpdir(), "noema-smoke-"));
const state = path.join(root, "state");
const key = randomUUID();
let server;
let base;
let browser;

async function start(launcher) {
  const env = {
    PATH:process.env.PATH, HOME:process.env.HOME, GOMAXPROCS:"2", GOWORK:"off",
    NOEMA_BIND_KEY:key, NOEMA_MODE:"probe", NOEMA_LISTEN:"127.0.0.1:0",
    NOEMA_HOME:path.join(root,"home"), NOEMA_STATE_DIR:state,
  };
  server = spawn(launcher, launcher.endsWith(".sh") ? [] : ["-listen", env.NOEMA_LISTEN],
    {env, detached:true, stdio:["ignore","pipe","inherit"]});
  const timer = setTimeout(() => stop(), 180000);
  try {
    let buf = "";
    for await (const part of server.stdout.iterator({destroyOnReturn:false})) {
      buf += part.toString();
      const match = buf.match(/listen=(127\.0\.0\.1:\d+)/);
      if (match) {
        base = "http://" + match[1];
        return;
      }
    }
    throw new Error("Noema did not listen");
  } finally { clearTimeout(timer); }
}

async function stop() {
  const proc = server;
  if (!proc || proc.exitCode !== null || proc.signalCode !== null) return;
  const done = once(proc, "exit");
  process.kill(-proc.pid, "SIGINT");
  await done;
}

async function api(route, body, method = body ? "POST" : "GET") {
  const r = await fetch(base + "/v1/" + route, {method, body:body && JSON.stringify(body),
    headers:{"Content-Type":"application/json", Authorization:"Bearer " + key}});
  assert.equal(r.status,200, route + " " + (body?.action || method) + " " + r.status);
  return r.json();
}

async function smoke() {
  // An old ledger with opposite views tests migration and startup indexing.
  fs.mkdirSync(path.join(state,"estuary"),{recursive:true});
  const rows = ["user","character"].map(subject_id => JSON.stringify({
    namespace:"event",subject_id,event_id:"synthetic",session_id:"test",seq:1,
    kind:"chat_turn",created_at:"2026-01-02T03:04:05Z",provenance:{source:subject_id},
    payload:{role:subject_id === "user" ? "user" : "assistant",text:subject_id==="user"?"选择路线甲":"选择路线乙"},
  }));
  fs.writeFileSync(path.join(state,"estuary","events.jsonl"),rows.join("\n")+"\n");
  await start("./scripts/noema-up.sh");
  assert.equal((await fetch(base+"/healthz")).status,200);
  for (const route of ["activity/","decisions/","inspector/records","capabilities"]) {
    assert.equal((await fetch(base+"/v1/"+route)).status,401);
  }
  const caps = await api("capabilities");
  assert.equal(caps.controlled_memory,false);
  assert.equal(caps.host_context,false);
  browser = await chromium.launch();
  const page = await browser.newPage({viewport:{width:375,height:800}});
  const errors = [];
  page.on("pageerror",error=>errors.push(error.message));
  page.setDefaultTimeout(15000);
  const open = async route => {
    await page.goto(base+route);
    const fits = await page.evaluate(()=> document.documentElement.scrollWidth <= innerWidth);
    assert(fits,"overflow on "+route);
    await page.fill("#key",key);
  };
  await page.goto(base+"/");
  await page.click(".setup:not(#memory) summary");
  await page.fill("#key",key);
  await page.click("#connect");
  await page.locator("#status").filter({hasText:"已连接 ·"}).waitFor();
  await page.fill("#draft","合成探测");
  await page.click("#send");
  await page.locator("#note").filter({hasText:"probe mode"}).waitFor();
  assert(await page.isVisible("#send"));
  await page.click("#mode-gal");
  assert(await page.isVisible(".stage.gal"));
  assert(!(await page.evaluate(()=>JSON.stringify(localStorage))).includes(key));
  await page.reload();
  await page.click(".setup:not(#memory) summary");
  await page.fill("#key",key);
  await page.click("#connect");
  await page.locator("#status").filter({hasText:"已重放"}).waitFor();
  await page.click('a[href="/trace"]');
  await page.locator('a[href="/inspector"]').waitFor();
  console.log("browser: probe, WS bind, error recovery, mode switch, refresh and replay passed");
  await open("/inspector");
  await page.click("#filter button:first-of-type");
  await page.getByText("选择路线甲",{exact:true}).waitFor();
  assert.equal(await page.getByText("选择路线乙",{exact:true}).count(),0);
  await page.fill("#query","路线甲");
  await page.click("#search");
  await page.getByText("选择路线甲",{exact:true}).waitFor();
  await page.selectOption("#subject","character");
  assert.equal(await page.locator("article").count(),0);
  await page.click("#filter button:first-of-type");
  await page.getByText("选择路线乙",{exact:true}).waitFor();
  console.log("browser: old ledger, SQLite index and subject switch passed");
  await open("/decisions");
  await page.click("#unlock button");
  await page.check("#enabled");
  await page.selectOption("#mode","friend");
  await page.fill("#limit","3");
  await page.fill("#zone","UTC");
  await page.uncheck("#dnd");
  await page.fill("#from","");
  await page.fill("#to","");
  const saved = page.waitForResponse(r=>r.url().endsWith("/preferences"));
  await page.click("#preferences button");
  assert((await saved).ok());
  await api("decisions/reminders",{due_at:new Date(Date.now()+2000).toISOString(),text:"合成提醒"});
  await delay(3500);
  await page.click("#refresh");
  await page.locator("#inbox").filter({hasText:"合成提醒"}).waitFor();
  await open("/activity");
  await page.click("#connect");
  await page.click("#story");
  await page.getByRole("button",{name:"进入下一幕"}).click();
  await page.locator("#status").filter({hasText:"已记录 1 次体验"}).waitFor();
  const first = await api("activity/");
  assert.equal(first.steps,1);
  assert.equal((await api("decisions/")).last.trigger.kind,"story");
  let archive = await api("activity/",{revision:first.revision,action:"candidate",title:"雨夜",topic:"雨"});
  const book = {id:archive.works.find(work=>work.kind==="reading").id};
  for (const cmd of [{action:"discover"},
    {action:"provide",...book,authorized:true,format:"txt",category:"fiction",source:"自编",
      data:Buffer.from("雨天\f晴天").toString("base64")},{action:"step",...book},{action:"pause",...book}]) {
    archive = await api("activity/",{revision:archive.revision,...cmd});
  }
  assert.equal(archive.steps,2);
  assert(!JSON.stringify(archive).includes("晴天"));
  await page.close();
  await stop();
  await start("./bin/noema");
  archive = await api("activity/");
  assert.equal(archive.steps,2);
  for (const action of ["resume","step"]) archive = await api("activity/",{revision:archive.revision,...book,action});
  assert.equal(archive.steps,3);
  assert(JSON.stringify(archive).includes("晴天"));
  const after = await api("decisions/");
  assert.equal(after.last.trigger.kind,"reading");
  assert.equal(after.inbox.filter(m=>m.text==="合成提醒").length,1);
  assert.deepEqual(errors,[]);
  console.log("browser + API: local reminder, story, progress observer, restart and chapter resume passed");
}

smoke().catch(error=>{console.error(error);process.exitCode=1;}).finally(async()=>{
  await browser?.close();
  await stop();
  fs.rmSync(root,{recursive:true,force:true});
});
