"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const test = require("node:test");

test("whole session erasure needs a fresh preview and exact ID", async () => {
  const html = fs.readFileSync(__dirname + "/inspector.html", "utf8");
  const nodes = Object.fromEntries([...html.matchAll(/id="([^"]+)"/g)].map(([,id]) => [
    id, { value:"", addEventListener(name, callback) { this[name] = callback; },
      replaceChildren(){}, reportValidity() { return true; } },
  ]));
  const calls = [];
  let answer = null;
  let status = 200;
  const context = {
    document: {getElementById: id => nodes[id]},
    prompt: () => answer,
    fetch: async (url, options) => {
      assert.equal(options.headers.Authorization,"Bearer synthetic-key");
      assert.equal(options.method,"POST");
      assert.equal(options.cache,"no-store");
      calls.push({url, body: JSON.parse(options.body)});
      return {ok:status===200,status,json:async () => ({token:"test",last_seq:3})};
    },
  };
  vm.runInNewContext(fs.readFileSync(__dirname + "/inspector.js", "utf8"), context);
  nodes.key.value = "synthetic-key";
  nodes.session.value = "test_a";
  const run = () => nodes.erase.submit({preventDefault(){}});
  await run();
  assert.equal(calls.length,1);
  answer = "test_b";
  await run();
  assert.equal(calls.length,2);
  status = 409;
  answer = "test_a";
  await run();
  assert.match(nodes.status.textContent,/关闭/);
  status = 200;
  await run();
  assert.equal(calls.length,5);
  assert.deepEqual(calls.slice(0,4),Array(4).fill({url:"/v1/inspector/erase/preview",body:{session_id:"test_a"}}));
  assert.deepEqual(calls[4],{url:"/v1/inspector/erase/confirm",body:{session_id:"test_a",confirm:"test_a",token:"test"}});
  assert.match(nodes.status.textContent,/已撤回/);
  assert.equal(nodes.session.value,"");
});
