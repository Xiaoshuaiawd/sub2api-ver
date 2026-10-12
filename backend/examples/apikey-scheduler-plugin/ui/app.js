(() => {
  "use strict";
  const token = new URLSearchParams(location.hash.slice(1)).get("bridge_token");
  const mode = document.getElementById("mode");
  const nearCost = document.getElementById("near-cost");
  const snapshotMS = document.getElementById("snapshot-ms");
  const save = document.getElementById("save");
  const status = document.getElementById("status");
  const note = document.getElementById("mode-note");
  const pending = new Map();
  let sequence = 0;

  function setStatus(message, tone = "") {
    status.textContent = message;
    status.dataset.tone = tone;
  }

  function send(type, fields = {}, wait = true) {
    if (!token) return Promise.reject(new Error("配置会话已失效，请重新打开插件页面"));
    const requestId = `policy-${Date.now()}-${++sequence}`;
    const envelope = { source: "sub2api-plugin-ui", bridge_token: token, type, request_id: requestId, ...fields };
    if (!wait) {
      parent.postMessage(envelope, "*");
      return Promise.resolve();
    }
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => { pending.delete(requestId); reject(new Error("操作超时，请重试")); }, 10000);
      pending.set(requestId, { resolve, reject, timer });
      parent.postMessage(envelope, "*");
    });
  }

  window.addEventListener("message", event => {
    if (event.source !== parent || !event.data || event.data.source !== "sub2api-plugin-host" || event.data.bridge_token !== token) return;
    const item = pending.get(event.data.request_id);
    if (!item) return;
    clearTimeout(item.timer);
    pending.delete(event.data.request_id);
    if (event.data.ok) item.resolve(event.data);
    else item.reject(new Error(event.data.error || event.data.message || "操作失败"));
  });

  function updateNote() {
    note.textContent = mode.value === "active"
      ? "当前为生效模式：插件会在核心确认健康的候选账号中应用排序。"
      : "当前为影子模式：插件不覆盖核心智能调度的排序。";
  }

  mode.addEventListener("change", updateNote);
  save.addEventListener("click", async () => {
    const value = Number(nearCost.value);
    if (!Number.isFinite(value) || value < 0 || value > 50) {
      nearCost.focus();
      setStatus("价格接近阈值必须在 0–50% 之间", "bad");
      return;
    }
    const snapshotValue = Number(snapshotMS.value);
    if (!Number.isInteger(snapshotValue) || snapshotValue < 500 || snapshotValue > 10000) {
      snapshotMS.focus();
      setStatus("快照有效期必须在 500–10000 毫秒之间", "bad");
      return;
    }
    save.disabled = true;
    setStatus("正在保存…");
    try {
      const response = await send("config.save", { config: { mode: mode.value, near_cost_percent: value, snapshot_ms: snapshotValue } });
      const config = response.config || {};
      if (config.mode) mode.value = config.mode;
      if (typeof config.near_cost_percent === "number") nearCost.value = String(config.near_cost_percent);
      if (typeof config.snapshot_ms === "number") snapshotMS.value = String(config.snapshot_ms);
      updateNote();
      setStatus("设置已保存", "good");
    } catch (error) {
      setStatus(error.message, "bad");
    } finally {
      save.disabled = false;
    }
  });

  window.addEventListener("pagehide", () => {
    for (const item of pending.values()) { clearTimeout(item.timer); item.reject(new Error("页面已关闭")); }
    pending.clear();
  });

  send("sub2api.plugin.ready", {}, false).then(() => send("config.load")).then(response => {
    const config = response.config || {};
    if (config.mode === "active" || config.mode === "shadow") mode.value = config.mode;
    if (typeof config.near_cost_percent === "number") nearCost.value = String(config.near_cost_percent);
    if (typeof config.snapshot_ms === "number") snapshotMS.value = String(config.snapshot_ms);
    updateNote();
    setStatus("配置已加载");
    return send("ui.resize", { height: document.documentElement.scrollHeight }, false);
  }).catch(error => setStatus(error.message, "bad"));
})();
