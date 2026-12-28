const test = require("node:test");
const fs = require("node:fs");
const vm = require("node:vm");
const assert = require("node:assert/strict");

const source = fs.readFileSync(__dirname + "/calls.js", "utf8");
const html = fs.readFileSync(__dirname + "/calls.html", "utf8");
function mount() {
  const nodes = {}, requests = [];
  for (const [, id] of html.matchAll(/ id="([^"]+)"/g)) {
    nodes[id] = {value: "", textContent: "", addEventListener(type, listener) {
      this[type] = () => listener({preventDefault() {}});
    }};
  }
  const synth = {
    addEventListener(type, fn) { this[type] = fn; },
    getVoices: () => [{lang: "zh-CN", localService: false}, {lang: "zh-TW", localService: true}],
    count: 0,
    speak(u) { this.current = u; this.count++; },
    cancel() { this.current = null; },
  };
  let state = {state: "idle", max_seconds: 300, max_turns: 20, turn: 0, invitation: {
    id: "inv", session_id: "session-A", expires_at: "2026-01-02T00:00:00Z",
  }};
  let finish;
  const sandbox = {
    document: {getElementById(id) {return nodes[id];}},
    window: {
      addEventListener() {}, speechSynthesis: synth,
      SpeechSynthesisUtterance: class {constructor(text) {this.text = text;}},
      setInterval(fn) {this.poll = fn; return 1;}, clearInterval() {this.poll = null;},
    },
    AbortController, TextDecoderStream,
    async fetch(url, options) {
      const body = options.body && JSON.parse(options.body);
      requests.push({url, ...options, body});
      if (options.headers.Authorization !== "Bearer synthetic") return {ok:false, status:401};
      if (url.endsWith("start")) state = {...state, invitation: null, state: "listening",
        call_id:"A", session_id:"session-A", remaining_ms: 30000};
      if (url.endsWith("turn")) {
        state = {...state, state:"speaking", turn:body.turn};
        return new Response(new ReadableStream({start(c) {
          const send = (type, text) => {
            const b = new TextEncoder().encode(JSON.stringify({type, text, turn:body.turn})+"\n");
            c.enqueue(b.slice(0,3)); c.enqueue(b.slice(3));
          };
          send("recognizing");
          send("recognized","你好");
          send("speech","<b>本地</b>");
          finish = type => { send(type); c.close(); };
        }}));
      }
      if (/interrupt|playback/.test(url)) {
        state = {...state,state:"listening"};
        finish(url.endsWith("interrupt") ? "interrupted" : "done");
      }
      if (url.endsWith("hangup")) state = {state:"ended", reason:"hung_up", turn:state.turn};
      return {ok:true,json:async () => state};
    },
  };
  vm.runInNewContext(source,sandbox);
  return {nodes, requests, synth, sandbox};
}

test("unlock, explicit admission, local-only TTS, interruption and hangup", async () => {
  assert.doesNotMatch(source, /localStorage|sessionStorage|innerHTML|mediaDevices|SpeechRecognition|access_token/);
  const {nodes:n, requests:r, synth, sandbox} = mount();
  n.key.value = "invalid";
  await n.unlock.submit();
  assert.match(n.status.textContent, /鉴权失败/);
  n.key.value = "synthetic";
  await n.unlock.submit();
  assert.equal(n.start.hidden,false);
  assert.equal(r.length,2);
  assert.equal(r[1].url,"/v1/calls/");
  assert.equal(r[1].redirect,"error");
  assert.equal(n.key.value,"");
  n.seconds.value = "30";
  await n.start.submit();
  assert.deepEqual(r.at(-1).body,{invitation_id:"inv",seconds:30});
  n.voice.checked = true;
  const playing = n.hello.click();
  await new Promise(setImmediate);
  assert.equal(synth.current.voice.localService,true);
  assert.match(n.captions.textContent,/<b>本地<\/b>/);
  assert.deepEqual(r.at(-1).body,{call_id:"A",turn:1,phrase:"hello",local_voice:true});
  await n.interrupt.click();
  await playing;
  assert.equal(synth.current,null);
  assert.deepEqual(r.find(q=>q.url.endsWith("interrupt")).body,{call_id:"A",turn:1});
  const next = n.continue.click();
  await new Promise(setImmediate);
  await synth.current.onend();
  await next;
  assert.deepEqual(r.find(q=>q.url.endsWith("playback")).body,{call_id:"A",turn:2,result:"done"});
  await n.hangup.click();
  assert.equal(n.controls.hidden,true);
  assert.equal(n.voice.checked,false);
  assert.equal(n.captions.textContent,"");
  assert.match(n.state.textContent,/已挂断/);
  n.lock.click();
  assert.equal(n.source.textContent,"");
  assert.equal(sandbox.window.poll,null);
  n.key.value = "synthetic";
  await n.unlock.submit();
  assert.equal(typeof sandbox.window.poll,"function");
});

test("locking invalidates pending responses and pending credentials", async () => {
  const {nodes, sandbox} = mount();
  let resolve;
  sandbox.fetch = () => new Promise(done => {resolve=done;});
  nodes.key.value = "synthetic";
  const pending = nodes.unlock.submit();
  nodes.lock.click();
  resolve({ok:true,json:async()=>{throw Error("late");}});
  await pending;
  assert.equal(nodes.panel.hidden,true);
  assert.equal(nodes.status.textContent,"");
});

async function withVoice() {
  const client = mount();
  const n = client.nodes;
  n.key.value = "synthetic";
  await n.unlock.submit();
  n.seconds.value = "30";
  await n.start.submit();
  assert.equal(n.voice.checked, false);
  n.voice.checked = true;
  return client;
}

test("revocation before speech is sticky for that turn and keeps captions", async () => {
  const {nodes:n, requests, synth} = await withVoice();
  const playing = n.hello.click();
  n.voice.checked = false;
  n.voice.change();
  n.voice.checked = true;
  n.voice.change();
  await playing;
  assert.equal(synth.count, 0);
  assert.match(n.captions.textContent, /本地/);
  assert.deepEqual(requests.filter(r => r.url.endsWith("interrupt")).map(r => r.body),
    [{call_id:"A", turn:1}]);
  assert.equal(requests.some(r => r.url.endsWith("playback")), false);
  const next = n.continue.click();
  await new Promise(setImmediate);
  assert.equal(synth.count, 1);
  await synth.current.onend();
  await next;
});

test("unchecking or losing the local voice stops playback and ignores late completion", async () => {
  for (const removeVoice of [false, true]) {
    const {nodes:n, requests, synth} = await withVoice();
    const playing = n.hello.click();
    await new Promise(setImmediate);
    const late = synth.current.onend;
    if (removeVoice) {
      synth.getVoices = () => [{lang:"zh-CN", localService:false}];
      synth.voiceschanged();
      assert.equal(n.voice.disabled, true);
    } else {
      n.voice.checked = false;
      n.voice.change();
    }
    assert.equal(n.voice.checked, false);
    assert.equal(synth.current, null);
    await late();
    await playing;
    assert.equal(requests.some(r => r.url.endsWith("playback")), false);
    assert.deepEqual(requests.find(r => r.url.endsWith("interrupt")).body, {call_id:"A", turn:1});
    assert.equal(n.hello.disabled, false);
  }
});

test("another device replacing a call cannot inherit the local voice opt-in", async () => {
  const {nodes:n, sandbox} = await withVoice();
  sandbox.fetch = async () => ({ok:true, json:async () => ({
    state:"listening", call_id:"B", session_id:"session-B", turn:0, remaining_ms:30000,
  })});
  await n.refresh.click();
  assert.equal(n.voice.checked, false);
  assert.match(n.source.textContent, /session-B/);
});
