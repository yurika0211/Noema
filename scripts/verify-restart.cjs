// Linux, Node 22. Exercise the built binary, not a stub Engine. All chat
// completions go to a local fixture; no provider keys or user profiles.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const http = require("node:http");
const { spawn } = require("node:child_process");
const { randomUUID } = require("node:crypto");
const { once } = require("node:events");

const dir = fs.mkdtempSync("/tmp/noema-restart-");
const key = randomUUID();
let requests = 0;
let streams = 0;
let server, address, socket, session;

const fixture = http.createServer(async (req, res) => {
  if (req.url !== "/v1/chat/completions") {
    res.writeHead(404).end();
    return;
  }
  let content = "";
  for await (const part of req) content += part;
  const { model, stream } = JSON.parse(content);
  const common = { id: "chatcmpl-" + ++requests, created: 1, model };
  if (!stream) {
    // The SDK also makes non-stream requests. Count these independently.
    const message = { role: "assistant", content: "合成标题" };
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ ...common, object: "chat.completion",
      choices: [{ index: 0, message, finish_reason: "stop" }] }));
    return;
  }
  res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
  for (const delta of [{ role: "assistant", content: "回合" + ++streams }, {}]) {
    const choices = [{ index: 0, delta, finish_reason: delta.content ? null : "stop" }];
    res.write("data: " + JSON.stringify({ ...common, object: "chat.completion.chunk", choices }) + "\n\n");
  }
  res.end("data: [DONE]\n\n");
});

async function start() {
  server = spawn("./bin/noema", ["-listen", "127.0.0.1:0"], {
    env: {
      PATH: process.env.PATH, HOME: dir, GOMAXPROCS: "2",
      NOEMA_HOME: dir + "/home", NOEMA_STATE_DIR: dir + "/state", NOEMA_BIND_KEY: key,
      NOEMA_API_KEY: "synthetic-local-only", NOEMA_MODEL: "gpt-4o-mini", NOEMA_PROVIDER: "openai",
      NOEMA_API_BASE: "http://127.0.0.1:" + fixture.address().port + "/v1",
      HTTPS_PROXY: "http://127.0.0.1:1", HTTP_PROXY: "http://127.0.0.1:1", NO_PROXY: "127.0.0.1",
    },
    stdio: ["ignore", "pipe", "inherit"],
  });
  let log = "";
  for await (const part of server.stdout.iterator({ destroyOnReturn: false })) {
    log += part.toString();
    const found = log.match(/listen=(127\.0\.0\.1:\d+)/);
    if (found) {
      address = found[1];
      return;
    }
  }
  throw Error("Noema did not listen");
}

async function stop() {
  socket?.close();
  if (server && server.exitCode === null && server.signalCode === null) {
    const done = once(server, "exit");
    server.kill("SIGTERM");
    await done;
  }
}

async function api(route, body) {
  const res = await fetch("http://" + address + "/v1/" + route, {
    headers: { Authorization: "Bearer " + key, "Content-Type": "application/json" },
    method: body ? "PUT" : "GET", body: body && JSON.stringify(body),
  });
  assert.equal(res.status, 200, route);
  return res.json();
}

function turn(reconnect) {
  return new Promise((resolve, reject) => {
    const seq = [];
    const beforeReplay = requests;
    const id = reconnect ? "second" : "first";
    const url = new URL("ws://" + address + "/v1/ws");
    if (session) url.searchParams.set("session", session);
    socket = new WebSocket(url, ["noema.v1", "noema.bind." + Buffer.from(key).toString("base64url")]);
    function send(type, payload) {
      socket.send(JSON.stringify({ protocol: "noema.v1", type, session_id: session,
        client_request_id: id, payload }));
    }
    socket.onmessage = e => {
      try {
        const frame = JSON.parse(e.data);
        if (frame.type === "hello") {
          if (session) assert.equal(frame.session_id, session);
          session = frame.session_id;
          if (reconnect) send("replay", { last_seq: 0 });
          else send("chat", { message: "合成消息甲" });
        }
        if (frame.type === "replay_complete") {
          assert.equal(requests, beforeReplay, "replay called the provider");
          assert.equal(frame.payload.last_seq, seq.at(-1));
          send("chat", { message: "合成消息乙" });
        }
        assert.notEqual(frame.type, "error");
        if (frame.seq) seq.push(frame.seq);
        if (frame.type === "done" && frame.client_request_id === id) {
          resolve({ seq, event: frame.event_id });
        }
      } catch (error) { reject(error); }
    };
    socket.onerror = () => reject(Error("WebSocket error"));
    socket.onclose = () => reject(Error("WebSocket closed before done"));
  });
}


// Use the same SDK sessions and protocol files the two model turns wrote.
// Only the matching server instance may accept an explicit, fresh confirmation.
async function verifyErasure(lastSeq) {
  async function erase(action, want, extra = {}) {
    const res = await fetch("http://" + address + "/v1/inspector/erase/" + action, {
      headers: { Authorization: "Bearer " + key, "Content-Type": "application/json" },
      method: "POST", body: JSON.stringify({session_id: session, ...extra}),
    });
    assert.equal(res.status, want, action);
    assert.equal(res.headers.get("cache-control"), "no-store");
    if (want === 200) return res.json();
    await res.text();
  }
  const log = dir + "/state/sessions/" + session + ".jsonl";
  const transcript = dir + "/home/sessions/" + session;
  assert(fs.existsSync(log));
  assert(fs.existsSync(transcript));
  await erase("preview", 409);
  const closed = once(socket, "close");
  socket.close();
  await closed;
  const preview = await erase("preview", 200);
  assert.equal(preview.last_seq, lastSeq);
  const confirmation = {token: preview.token, confirm: session};
  assert.equal((await erase("confirm", 200, confirmation)).status, "erased");
  await erase("confirm", 409, confirmation);
  await stop();
  await start();
  await erase("preview", 410);
  for (const path of [log, transcript, transcript + ".meta.json", transcript + ".md"]) {
    assert(!fs.existsSync(path), "session files restored after restart");
  }
  for (const subject of ["user", "character"]) {
    const {records} = await api("inspector/records?subject_id=" + subject + "&namespace=event&status=all");
    assert.equal(records.length, 2);
    assert(records.every(r => r.status === "deleted" && !r.payload));
  }
  socket = new WebSocket("ws://" + address + "/v1/ws?session=" + encodeURIComponent(session),
    ["noema.v1", "noema.bind." + Buffer.from(key).toString("base64url")]);
  const [message] = await once(socket, "message");
  const frame = JSON.parse(message.data);
  assert.equal(frame.type, "error");
  assert.equal(frame.payload.error, "session revoked");
  assert.equal(streams, 2);
}

async function run() {
  fixture.listen(0, "127.0.0.1");
  await once(fixture, "listening");
  await start();
  await api("decisions/preferences", { mode: "friend", time_zone: "UTC", daily_limit: 3, enabled: true });
  const first = await turn(false);
  assert.equal((await api("decisions/")).last.trigger.event_id, first.event);
  await stop();
  await start();
  const second = await turn(true);
  assert.deepEqual(second.seq.slice(0, first.seq.length), first.seq);
  assert(second.seq.length > first.seq.length);
  assert(second.seq.every((x, i) => i === 0 || x > second.seq[i - 1]));
  assert.equal(streams, 2);
  const records = async subject => (await api("inspector/records?subject_id=" + subject +
    "&namespace=event")).records.map(r => r.payload.text);
  assert.deepEqual(await records("user"), ["合成消息甲", "合成消息乙"]);
  assert.deepEqual(await records("character"), ["回合1", "回合2"]);
  assert.equal((await api("decisions/")).last.trigger.event_id, second.event);
  await verifyErasure(second.seq.at(-1));
  console.log("Restart and confirmed SDK erasure passed", { first: first.seq, replayAndSecond: second.seq, streams, requests });
}

const timeout = setTimeout(() => {
  server?.kill();
  socket?.close();
  process.exitCode = 1;
  console.error("Restart check timed out");
}, 60000);
run().catch(error => {
  console.error(error);
  process.exitCode = 1;
}).finally(async () => {
  clearTimeout(timeout);
  await stop();
  fixture.closeAllConnections();
  fixture.close();
  fs.rmSync(dir, { recursive: true, force: true });
});
