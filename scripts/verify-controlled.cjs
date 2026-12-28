// Node 22, Playwright Chromium and a built bin/noema. Loopback-only, synthetic.
const assert = require("node:assert/strict");
const { chromium } = require("playwright");
const { spawn } = require("node:child_process");
const { randomUUID } = require("node:crypto");
const { once } = require("node:events");
const http = require("node:http");
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");
const root = fs.mkdtempSync(path.join(os.tmpdir(), "noema-controlled-"));
const key = randomUUID();
const seen = [];
const fixture = http.createServer(async (req, res) => {
  if (req.url !== "/v1/chat/completions" || req.headers.authorization !== "Bearer synthetic") {
    res.writeHead(403).end(); return;
  }
  let data = "";
  for await (const chunk of req) data += chunk;
  seen.push(JSON.parse(data));
  const choices = [{ delta: { content: "receipt-" + seen.length }, finish_reason:"stop" }];
  res.writeHead(200, {"Content-Type": "text/event-stream"});
  res.end("data: " + JSON.stringify({choices}) + "\n\ndata: [DONE]\n\n");
});
let proc, browser, base;
async function api(route, data, method = data ? "POST" : "GET", code = 200) {
  const res = await fetch(base + "/v1/" + route, {
    method, redirect: "error",
    headers: {Authorization:"Bearer " + key, "Content-Type":"application/json"},
    body: data && JSON.stringify(data)
  });
  assert.equal(res.status, code, route);
  if (code !== 200) return;
  return res.json();
}
async function run() {
  fixture.listen(0, "127.0.0.1");
  await once(fixture, "listening");
  proc = spawn("./bin/noema", ["-listen", "127.0.0.1:0"], {
    env: {
      PATH:process.env.PATH, HOME:root, GOMAXPROCS:"2", NOEMA_BIND_KEY:key,
      NOEMA_STATE_DIR:path.join(root,"state"), NOEMA_HOME:path.join(root,"home"),
      NOEMA_ENGINE:"controlled", NOEMA_MODEL:"fixture", NOEMA_API_KEY:"synthetic",
      NOEMA_API_BASE:"http://127.0.0.1:" + fixture.address().port + "/v1"
    }, stdio:["ignore","pipe","inherit"]
  });
  let log = "";
  for await (const part of proc.stdout.iterator({destroyOnReturn:false})) {
    log += part.toString();
    const match = log.match(/listen=(127\.0\.0\.1:\d+)/);
    if (match) {base = "http://" + match[1];break;}
  }
  assert.ok(base);
  const caps = await api("capabilities");
  assert.ok(caps.controlled_memory && caps.host_context && !caps.approval_resolution);
  browser = await chromium.launch({headless:true});
  const page = await browser.newPage();
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on("pageerror", err => errors.push(err.message));
  let audits = 0;
  page.on("request",r=>{if (r.url()===base+"/v1/avatar/") audits++;});
  await page.goto(base + "/");
  await page.locator("details.setup").last().locator("summary").click();
  await page.fill("#key", key);
  await page.click("#connect");
  await page.locator("#memory").waitFor();
  assert.equal(audits,0);
  const checked = page.waitForResponse(r=>r.url()===base+"/v1/avatar/");
  await page.click("#avatar-check");
  const audit = await checked;
  assert.equal(audit.status(),200);
  assert.deepEqual(await audit.json(),{status:"unavailable"});
  assert.equal(await page.textContent("#avatar-status"),"Live2D 待资产，当前使用剪影。");
  async function send(text,n) {
    await page.fill("#draft", text);
    await page.click("#send");
    await page.getByText("receipt-" + n, {exact:true}).waitFor();
    await page.locator("#stop").waitFor({state:"hidden"});
  }
  for (const route of ["calls/","approval/","inspector/erase/preview","avatar/"]) {
    const res = await fetch(base + "/v1/" + route + "?access_token=" + key);
    assert.equal(res.status,401);
  }
  await api("decisions/preferences",{mode:"friend",time_zone:"UTC",daily_limit:1,
    enabled:true,invitations:true},"PUT");
  await send("canary-selected", 1);
  const invitation = (await api("decisions/")).inbox.find(i => i.kind==="invite");
  assert.equal(invitation.answer,"pending");
  const start = {invitation_id:invitation.id,seconds:60};
  await api("calls/start",start,"POST",409);
  await api("decisions/respond",{id:invitation.id,answer:"accept"});
  assert.ok(!(await api("calls/")).call_id);
  const callPage = await browser.newPage();
  callPage.setDefaultTimeout(9000);
  callPage.on("pageerror",e => errors.push(e.message));
  await callPage.goto(base + "/calls");
  await callPage.fill("#key", key);
  await callPage.click("#unlock button");
  await callPage.click("#start button");
  await callPage.locator("#controls").waitFor();
  const call = await api("calls/");
  assert.equal(call.session_id,invitation.session_id);
  assert.equal(await callPage.locator("#voice").isChecked(),false);
  await callPage.click("#hello");
  await callPage.locator("#captions").filter({hasText:"听得到"}).waitFor();
  await api("calls/interrupt",{call_id:call.call_id,turn:1});
  await callPage.click("#unclear");
  await callPage.locator("#state").filter({hasText:"识别失败"}).waitFor();
  assert.equal((await api("calls/")).reason,"asr_failed");
  await api("calls/start",start,"POST",409);
  assert.equal(seen.length,1);
  await callPage.close();
  const {records} = await api("inspector/records?namespace=event&subject_id=user");
  const source = records[0];
  const ref = {subject_id:"user",event_id:source.event_id,revision:source.revision};
  await api("inspector/project", {...ref,claim:"fact"});
  await page.click("#memory summary");
  async function select() {
    await page.click("#load-memory");
    await page.locator("#facts input").check();
  }
  await select();
  await send("current-input",2);
  assert.equal(await page.locator("#facts input").count(),0);
  assert.deepEqual(seen[1].messages.at(-1), {role:"user",content:"current-input"});
  assert.equal(seen[1].tools,undefined);
  const snap = JSON.parse(seen[1].messages[2].content);
  assert.equal(snap.quoted_facts[0].source,source.event_id);
  assert.equal(snap.quoted_facts[0].text,"canary-selected");
  assert.equal(snap.quoted_facts[0].subject,"user");
  await select();
  await api("inspector/revise", {...ref, namespace:"event",action:"delete"});
  await page.fill("#draft","stale");
  await page.click("#send");
  await page.locator("#note").filter({hasText:"revoked"}).waitFor();
  assert.equal(seen.length,2);
  await send("after-withdrawal",3);
  assert.ok(!JSON.stringify(seen[2]).includes("canary-selected"));
  await page.click("#mode-gal");
  assert.equal(await page.locator("#memory").isVisible(), false);
  await page.fill("#draft","unsubmitted-scene");
  await page.click("#mode-chat");
  assert.equal(await page.inputValue("#draft"),"");
  await page.click("#mode-gal");
  assert.equal(await page.inputValue("#draft"),"unsubmitted-scene");
  await page.check("#review-draft");
  await send("fiction-only",4);
  assert.equal(await page.isChecked("#review-draft"),false);
  const review = await api("approval/");
  assert.equal(review.pending.length,1);
  assert.equal(review.pending[0].source,"host");
  assert.equal(review.pending[0].text,"receipt-4");
  assert.equal(review.pending[0].binding.session_id,source.session_id);
  const story = path.join(root,"state","approval","story.txt");
  assert.ok(!fs.existsSync(story));
  const editor = await browser.newPage();
  editor.setDefaultTimeout(9000);
  editor.on("pageerror",e => errors.push(e.message));
  await editor.goto(base + "/approval");
  await editor.fill("#key",key);
  await editor.click("#connect");
  const approve = editor.getByRole("button",{name:"仅批准这一次"});
  await approve.waitFor();
  assert.ok(await approve.isDisabled());
  await editor.check("#pending input");
  await approve.click();
  await editor.locator("#story").filter({hasText:"receipt-4"}).waitFor();
  assert.equal(fs.readFileSync(story,"utf8"),"receipt-4");
  await api("approval/approve",review.pending[0].binding,"POST",409);
  await editor.close();
  const scene = (await api("inspector/records?namespace=event&subject_id=user")).records.find(r=>r.payload.text==="fiction-only");
  assert.equal(scene.provenance.domain,"fictional_scene");
  const peer = (await api("inspector/records?namespace=event&subject_id=character")).records.find(r=>r.event_id===scene.event_id);
  assert.equal(peer.provenance.domain,"fictional_scene");
  assert.equal(peer.event_id,scene.event_id);
  assert.equal(JSON.parse(seen[3].messages[2].content).domain,"fictional_scene");
  const {record} = await api("inspector/project", {
    subject_id:"user",event_id:scene.event_id,revision:scene.revision,claim:"fact"
  });
  assert.equal(record.provenance.domain,"fictional_scene");
  assert.deepEqual((await api("inspector/recall", {subject_id:"user",namespace:"memory",query:"fiction-only"})).records,[]);
  await page.click("#mode-chat");
  await page.click("#load-memory");
  await page.locator("#facts").filter({hasText:"还没有"}).waitFor();
  assert.equal(await page.locator("#facts input").count(),0);
  await send("back-in-chat",5);
  assert.ok(!JSON.stringify(seen[4]).includes("fiction-only"));
  assert.ok(!JSON.stringify(seen[4]).includes("canary-selected"));
  // A second client explicitly requests a full replay, then tries to select
  // the fictional projection by ID. Neither may cause another model call.
  const replay = await page.evaluate(async ({key,session,record}) => {
    const ws = new WebSocket("ws://" + location.host + "/v1/ws?session=" + encodeURIComponent(session),
      ["noema.v1","noema.bind." + btoa(key).replaceAll("=","")]);
    return new Promise((resolve,reject) => {
      const timer = setTimeout(() => {ws.close();reject(Error("replay timeout"));},5000);
      const events = [];
      ws.onmessage = ({data}) => {
        const e = JSON.parse(data);
        if (e.type === "hello") ws.send(JSON.stringify({type:"replay",payload:{last_seq:0}}));
        else if (e.type === "replay_complete") {
          const {subject_id,event_id,revision,consent_generation} = record;
          ws.send(JSON.stringify({type:"chat",client_request_id:"forbidden",payload:{
            message:"try-fiction",memory:[{subject_id,event_id,revision,consent_generation}]
          }}));
        } else if (e.client_request_id === "forbidden") {
          clearTimeout(timer);ws.close();resolve({events,error:e.payload.error});
        } else events.push(e);
      };
    });
  },{key,session:scene.session_id,record});
  assert.match(replay.error,/revoked/);
  assert.equal(replay.events.filter(e => e.type === "done").length,5);
  assert.ok(replay.events.some(e => e.payload?.text === "receipt-4"));
  assert.ok(!JSON.stringify(replay.events).includes("canary-selected"));
  assert.equal(seen.length,5);
  await page.click("#mode-gal");
  await page.check("#review-draft");
  await send("pending-before-erasure",6);
  assert.equal((await api("approval/")).pending.length,1);
  const erase = "inspector/erase/";
  const session_id = source.session_id;
  assert.equal(audits,1);
  // Changing the destination must invalidate the old hello immediately.
  const leaked = [];
  page.on("request",r=>{ if (r.url().includes("/v1/inspector/")) leaked.push(r.url()); });
  await page.fill("#ws","wss://example.invalid/v1/ws");
  await page.fill("#key","different-synthetic-key");
  assert.equal(await page.isVisible("#memory"),false);
  await page.evaluate(()=>document.querySelector("#load-memory").click());
  await page.waitForFunction(()=>document.querySelector("#memory").hidden);
  assert.equal(leaked.length,0);
  assert.equal(await page.isDisabled("#avatar-check"),true);
  assert.equal(audits,1);
  await page.close();
  const preview = await api(erase+"preview",{session_id});
  await api(erase+"confirm",{session_id,confirm:session_id,token:preview.token});
  assert.equal((await api("approval/")).pending.length,0);
  assert.equal(fs.readFileSync(story,"utf8"),"receipt-4");
  assert.equal((await api("decisions/")).inbox.filter(i=>i.session_id===session_id).length,0);
  assert.ok(!fs.existsSync(path.join(root,"state","sessions",session_id+".jsonl")));
  assert.ok(!fs.existsSync(path.join(root,"home","controlled","sessions",session_id)));
  const cli = spawn("./bin/noema",["-message","must-not-send","-session",session_id],{
    env:{PATH:process.env.PATH,HOME:root,NOEMA_ENGINE:"controlled",NOEMA_API_BASE:"http://127.0.0.1:"+fixture.address().port+"/v1",
      NOEMA_HOME:path.join(root,"home"),NOEMA_STATE_DIR:path.join(root,"state")},stdio:["ignore","ignore","pipe"]});
  let cliError="";
  cli.stderr.on("data",b=>cliError+=b);
  const [status] = await once(cli,"close");
  assert.equal(status,1);assert.match(cliError,/session revoked/);
  assert.equal(seen.length,6);
  assert.deepEqual(errors,[]);
  console.log("PASS controlled: browser + real Lucky loop + local SSE, six model calls, five replayed completions, stale + fictional selections blocked, review + revocation, two-client call interruption + fallback");
}
run().catch(e => {console.error(e);process.exitCode=1;}).finally(async () => {
  await browser?.close();
  if (proc && proc.exitCode === null && !proc.signalCode) {
    const done = once(proc,"exit");
    proc.kill("SIGTERM");await done;
  }
  fixture.close();
  fs.rmSync(root,{force:true,recursive:true});
});
