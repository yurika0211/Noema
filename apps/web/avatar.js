// One read-only audit for both layouts. Only a local click may request
// metadata. No frame, model output or manifest field becomes a URL.
globalThis.noemaAvatar = (() => {
  const button = document.querySelector("#avatar-check");
  const status = document.querySelector("#avatar-status");
  const key = document.querySelector("#key");
  const ws = document.querySelector("#ws");
  const fallback = "Live2D 待资产，当前使用剪影。";
  let generation = 0;
  let awaitingHello = false;

  function reset() {
    ++generation;
    awaitingHello = false;
    button.disabled = true;
    status.textContent = fallback;
  }

  function connect(endpoint) {
    reset();
    const url = new URL(endpoint);
    const protocol = location.protocol === "https:" ? "wss:" : "ws:";
    awaitingHello = ["http:", "https:"].includes(location.protocol) &&
      url.host === location.host && url.protocol === protocol;
  }

  function hello(character) {
    if (!awaitingHello || character !== "hiori") return reset();
    awaitingHello = false;
    button.disabled = false;
  }

  key.addEventListener("input", reset);
  ws.addEventListener("input", reset);
  button.addEventListener("click", async () => {
    if (button.disabled || !key.value.trim()) return;
    const current = ++generation;
    button.disabled = true;
    status.textContent = "正在读取本机核对结果…";
    try {
      const response = await fetch("/v1/avatar/", {
        headers: { Authorization: "Bearer " + key.value.trim() },
        mode: "same-origin", redirect: "error", cache: "no-store", credentials: "omit",
      });
      if (!response.ok) throw Error();
      const data = await response.json();
      if (current !== generation) return;
      if (data.status === "unavailable") {
        status.textContent = fallback;
      } else if (data.status === "verified" && data.id === "hiori" &&
                 typeof data.version === "string" && typeof data.attribution === "string") {
        status.textContent = "灯織 " + data.version + " · " + data.attribution +
          "。启动时已核对清单与文件哈希，尚未加载模型，当前使用剪影。";
      } else {
        throw Error();
      }
    } catch {
      if (current === generation) status.textContent = "未能读取角色包状态，当前使用剪影。";
    } finally {
      if (current === generation) button.disabled = false;
    }
  });
  return { connect, reset, hello };
})();
