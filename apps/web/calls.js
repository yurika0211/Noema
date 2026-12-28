(() => {
  const el = id => document.getElementById(id);
  const labels = {
    idle: "等待邀请", listening: "已接通 · 可选择样本", recognizing: "正在模拟识别", speaking: "正在回应",
    time_limit: "已达时长上限", turn_limit: "已达轮次上限", hung_up: "已挂断", revoked: "授权已撤销",
    asr_failed: "识别失败，请回到文字对话", tts_failed: "本机朗读失败，请回到文字对话",
    disconnected: "连接中断，请回到文字对话", shutdown: "服务已停止", ended: "通话已结束",
  };
  let key = "", epoch = 0, serial = 0, state, stream, utterance, localVoice, polling;
  let voiceTurn = null;
  const synth = window.speechSynthesis;

  function voices() {
    localVoice = synth?.getVoices().find(v => v.localService === true && /^zh(-|$)/i.test(v.lang));
    el("voice").disabled = !localVoice;
    if (!localVoice) mute();
    el("voiceNote").textContent = localVoice ? "仅朗读合成台词。" : "没有可用的本地中文语音，使用字幕。";
  }
  synth?.addEventListener("voiceschanged", voices);
  voices();

  el("voice").addEventListener("change", () => {
    if (!el("voice").checked) return mute();
  });

  function mute() {
    el("voice").checked = false;
    const playing = utterance && voiceTurn;
    silence();
    // Before speech arrives, keep receiving captions and interrupt only
    // once the server is waiting for this turn's playback acknowledgement.
    if (playing) return sync("interrupt", "POST", playing);
  }
  function silence() {
    voiceTurn = null;
    if (utterance) {
      utterance.onend = utterance.onerror = null;
      utterance = null;
      synth.cancel();
    }
  }
  function lock() {
    epoch++;
    serial++;
    key = "";
    state = null;
    stream?.abort();
    stream = null;
    silence();
    window.clearInterval(polling);
    polling = null;
    el("panel").hidden = true;
    el("unlock").hidden = false;
    el("key").value = "";
    el("voice").checked = false;
    for (const id of ["source", "state", "budget", "captions", "status"]) el(id).textContent = "";
  }

  function render(v) {
    const active = Boolean(v.call_id);
    if (!active || state?.call_id !== v.call_id) el("voice").checked = false;
    if (!active || state?.call_id !== v.call_id || v.turn !== state?.turn) {
      silence();
      el("captions").textContent = "";
    }
    if (v.state === "listening") silence();
    state = v;
    el("unlock").hidden = true;
    el("panel").hidden = false;
    el("state").textContent = v.invitation ? "已接受邀请，等待接通" : labels[v.reason || v.state] || labels.ended;
    const session = v.session_id || v.invitation?.session_id;
    el("source").textContent = session ? "来源会话 " + session : "";
    el("budget").textContent = active ? "剩余 " + Math.ceil(v.remaining_ms / 1000) + " 秒 · 已用 " +
      v.turn + "/" + v.max_turns + " 轮" : "每次最多 " + v.max_seconds + " 秒、" + v.max_turns + " 轮。" +
      (v.invitation ? "邀请有效至 " + new Date(v.invitation.expires_at).toLocaleString() : "");
    el("seconds").max = v.max_seconds;
    el("start").hidden = !v.invitation;
    el("empty").hidden = active || Boolean(v.invitation);
    el("clear").hidden = v.state !== "ended";
    el("controls").hidden = !active;
    for (const id of ["hello","continue","unclear"]) el(id).disabled = v.state !== "listening" || Boolean(stream);
    el("interrupt").disabled = !active || v.state === "listening";
  }

  async function request(path, method, body, signal) {
    const before = epoch;
    const response = await fetch("/v1/calls/" + path, {
      method, headers: {Authorization: "Bearer " + key, "Content-Type": "application/json"},
      body: body && JSON.stringify(body), redirect: "error", cache: "no-store", signal,
    });
    if (before !== epoch) throw Error();
    if (response.status === 401 || response.status === 403) {
      lock();
      el("status").textContent = "鉴权失败，请检查绑定密钥。";
      throw Error();
    }
    if (!response.ok) throw Error();
    return response;
  }

  async function sync(path = "", method = "GET", body) {
    if (!key) return;
    const ticket = ++serial;
    try {
      const v = await (await request(path, method, body)).json();
      if (ticket !== serial) return;
      render(v);
      el("status").textContent = "";
      if (!polling) polling = window.setInterval(() => {
        if (state?.call_id) sync();
      }, 1000);
    } catch {
      if (ticket === serial) {
        silence();
        el("status").textContent = "操作未确认，请刷新核对状态，或回到文字对话。";
      }
    }
  }

  function speak(text, turn, mine) {
    function acknowledge(result) {
      if (stream !== mine || voiceTurn !== turn) return;
      voiceTurn = null;
      utterance = null;
      return sync("playback", "POST", {...turn, result});
    }
    if (voiceTurn !== turn || !el("voice").checked || !localVoice) {
      return sync("interrupt", "POST", turn);
    }
    try {
      utterance = new window.SpeechSynthesisUtterance(text);
      utterance.voice = localVoice;
      utterance.lang = localVoice.lang;
      utterance.onend = () => acknowledge("done");
      utterance.onerror = () => acknowledge("failed");
      synth.speak(utterance);
    } catch { acknowledge("failed"); }
  }

  async function play(phrase) {
    if (state?.state !== "listening" || stream) return;
    const mine = stream = new AbortController();
    const turn = {call_id: state.call_id, turn: state.turn + 1};
    const local = Boolean(el("voice").checked && localVoice);
    serial++;
    render({...state, ...turn, state: "recognizing"});
    // Re-checking the box can only grant playback for a later turn.
    voiceTurn = local ? turn : null;
    try {
      const response = await request("turn", "POST", {...turn, phrase, local_voice: local}, mine.signal);
      const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
      let pending = "", terminal = false;
      while (stream === mine) {
        const {done, value} = await reader.read();
        if (done || stream !== mine) break;
        const lines = (pending + value).split("\n");
        pending = lines.pop();
        for (const line of lines) {
          const frame = JSON.parse(line);
          if (frame.turn !== turn.turn || terminal) throw Error();
          if (["ended","done","interrupted"].includes(frame.type)) {
            terminal = true;
            silence();
          }
          if (state?.call_id !== turn.call_id || state.turn !== turn.turn || state.state === "listening") continue;
          if (frame.type === "recognized") el("captions").textContent = "样本 · " + frame.text;
          if (frame.type === "speech") {
            render({...state, state:"speaking"});
            el("captions").textContent += "\n回应 · " + frame.text;
            if (local) speak(frame.text, turn, mine);
          }
        }
      }
      if (!terminal || pending) throw Error();
    } catch {
      if (stream === mine) {
        mine.abort();
        el("status").textContent = "演练中断，请刷新或回到文字对话。";
      }
    } finally {
      if (stream === mine) {
        stream = null;
        silence();
        await sync();
      }
    }
  }

  el("unlock").addEventListener("submit", e => {
    e.preventDefault();
    epoch++;
    key = el("key").value.trim();
    el("key").value = "";
    return sync();
  });
  el("start").addEventListener("submit", e => {
    e.preventDefault();
    if (state?.invitation) return sync("start", "POST", {
      invitation_id: state.invitation.id, seconds: Number(el("seconds").value),
    });
  });
  for (const id of ["hello","continue","unclear"]) el(id).addEventListener("click", () => play(id));
  el("interrupt").addEventListener("click", () => {
    silence();
    return sync("interrupt", "POST", {call_id: state.call_id, turn: state.turn});
  });
  el("hangup").addEventListener("click", () => {
    silence();
    return sync("hangup", "POST", {call_id: state.call_id});
  });
  el("clear").addEventListener("click", () => sync("", "DELETE"));
  el("refresh").addEventListener("click", () => sync());
  el("lock").addEventListener("click", lock);
  window.addEventListener("pagehide", lock);
})();
