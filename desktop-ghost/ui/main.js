// cc-stand ghost bar — front-end controller.
import {
  CcStand, chainSteps, stepGlyph, matchSubscription, itemStatusLabel, isLive,
} from "./ccstand.js";

const { invoke } = window.__TAURI__.core;
const { listen } = window.__TAURI__.event;
const { getCurrentWindow } = window.__TAURI__.window;

const MAX_VISIBLE_STEPS = 4;

const el = {
  ghost: document.getElementById("ghost"),
  header: document.getElementById("header"),
  timeline: document.getElementById("timeline"),
  settings: document.getElementById("settings"),
  accept: document.getElementById("btn-accept"),
  regen: document.getElementById("btn-regen"),
  ignore: document.getElementById("btn-ignore"),
  setBase: document.getElementById("set-base"),
  setTheme: document.getElementById("set-theme"),
  setSave: document.getElementById("set-save"),
  setTest: document.getElementById("set-test"),
  setClose: document.getElementById("set-close"),
  setStatus: document.getElementById("set-status"),
  axPanel: document.getElementById("ax-panel"),
  axStatus: document.getElementById("ax-status"),
  axOpen: document.getElementById("ax-open"),
};

const state = {
  settings: { base_url: "", theme: "auto", gap: 8, drag_dx: 0, drag_dy: 0 },
  cc: new CcStand(""),
  draftsBySub: new Map(), // sub name -> item
  currentConv: null,
  matchedSub: null,
  sse: null,
  lastFetchError: null,
  lastFetchRawCount: null,
};

// ---------- theme ----------
function systemDark() {
  return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches;
}
function resolveTheme() {
  const t = state.settings.theme || "auto";
  if (t === "light" || t === "dark") return t;
  return systemDark() ? "dark" : "light";
}
function applyTheme() {
  document.documentElement.setAttribute("data-theme", resolveTheme());
}
if (window.matchMedia) {
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
    if ((state.settings.theme || "auto") === "auto") applyTheme();
  });
}

// ---------- rendering ----------
function clear(node) { while (node.firstChild) node.removeChild(node.firstChild); }

function seg(cls, text) {
  const s = document.createElement("span");
  if (cls) s.className = cls;
  s.textContent = text;
  return s;
}

function renderHeader(sub, item) {
  clear(el.header);
  // status dot color
  let dotCls = "status-dot";
  let dotColor = "var(--text-subtle)";
  if (item) {
    if (item.status === "draft" || item.status === "pending_reply") dotColor = "var(--warning)";
    else if (item.status === "processing") dotColor = "var(--primary)";
    else if (item.status === "failed") dotColor = "var(--destructive)";
  }
  const dot = seg(dotCls, "●");
  dot.style.color = dotColor;
  el.header.appendChild(dot);

  if (sub) {
    el.header.appendChild(seg("at-sub", `@${sub}`));
    el.header.appendChild(seg(null, "  "));
    if (item && item.reply_draft) {
      const d = item.reply_draft.split("\n", 1)[0];
      el.header.appendChild(seg("header-draft", d.length > 40 ? d.slice(0, 39) + "…" : d));
    } else {
      el.header.appendChild(seg("header-status", itemStatusLabel(item)));
    }
    return;
  }
  // No matched subscription — keep the header minimal and only surface state
  // relevant to the current conversation.
  const name = state.currentConv || null;
  if (!name) {
    el.header.appendChild(seg("header-status", "未识别当前会话"));
    return;
  }
  el.header.appendChild(seg("header-draft", name));
  el.header.appendChild(seg(null, "  "));
  if (state.lastFetchError) {
    el.header.appendChild(seg("header-status", "· 连接 cc-stand 失败"));
  } else if (state.lastFetchRawCount == null) {
    el.header.appendChild(seg("header-status", "· 未连接 cc-stand"));
  } else {
    el.header.appendChild(seg("header-status", "· 无待处理"));
  }
}

function renderTimeline(item) {
  clear(el.timeline);
  if (!item || !item.events) return;
  const steps = chainSteps(item.events);
  if (!steps.length) return;
  const visible = steps.slice(-MAX_VISIBLE_STEPS);
  const hidden = steps.length - visible.length;
  if (hidden > 0) {
    const line = document.createElement("div");
    line.className = "collapse-line";
    line.append("   … 前 ");
    const b = document.createElement("b");
    b.textContent = String(hidden);
    line.append(b, " 步");
    el.timeline.appendChild(line);
  }
  for (const s of visible) {
    const row = document.createElement("div");
    row.className = "step" + (s.error ? " error" : "");
    const { g, cls } = stepGlyph(s);
    row.appendChild(seg(`glyph ${cls}`, g));
    row.appendChild(seg("label", s.label));
    if (s.detail) {
      row.appendChild(seg("arrow", "  →  "));
      row.appendChild(seg("detail", s.detail));
    }
    el.timeline.appendChild(row);
  }
}

function render() {
  const sub = state.matchedSub;
  const item = sub ? state.draftsBySub.get(sub) : null;
  renderHeader(sub, item);
  renderTimeline(item);
  // enable/disable action buttons
  const has = !!item;
  el.accept.disabled = !has;
  el.regen.disabled = !has;
  el.ignore.disabled = !has;
  el.accept.style.opacity = has ? "1" : "0.4";
  el.regen.style.opacity = has ? "1" : "0.4";
  el.ignore.style.opacity = has ? "1" : "0.4";
  fitHeight();
}

// Shrink the window to hug the card so the transparent region below it does
// not float over the DingTalk input box and swallow clicks.
function fitHeight() {
  if (el.ghost.classList.contains("hidden")) return;
  requestAnimationFrame(() => {
    try {
      // scrollHeight of .ghost includes the card plus its padding (shadow room).
      const h = Math.ceil(el.ghost.scrollHeight);
      if (h > 0) invoke("fit_bar_height", { height: h }).catch(() => {});
    } catch {}
  });
}

// ---------- inbox / matching ----------
function upsert(item) {
  if (!item) return;
  const sub = item.subscription || item.subscription_name;
  if (!sub) return;
  if (!isLive(item)) return; // ignored/sent/failed — don't touch existing entry
  const existing = state.draftsBySub.get(sub);
  // Prefer the newest live draft when multiple exist for the same subscription.
  if (existing && existing.updated_at && item.updated_at) {
    if (item.updated_at < existing.updated_at) return;
  }
  state.draftsBySub.set(sub, item);
}

async function refreshInbox() {
  if (!state.settings.base_url) {
    state.lastFetchError = "未配置 base_url";
    matchAndRender();
    return;
  }
  try {
    const items = await state.cc.inbox();
    state.lastFetchError = null;
    state.lastFetchRawCount = items.length;
    state.draftsBySub.clear();
    for (const it of items) upsert(it);
    matchAndRender();
  } catch (e) {
    state.lastFetchError = (e && e.message) || String(e);
    console.warn("[inbox] failed", e);
    matchAndRender();
  }
}

function matchAndRender() {
  const subs = [...state.draftsBySub.keys()];
  let matched = null;
  const cands = state.currentConv ? [state.currentConv] : [];
  for (const t of cands) {
    const s = matchSubscription(t, subs);
    if (s) { matched = s; break; }
  }
  state.matchedSub = matched;
  render();
}

// ---------- SSE ----------
let inboxPoll = null;
function connectSse() {
  if (!state.settings.base_url) return;
  if (state.sse) { state.sse.close(); state.sse = null; }
  const url = state.settings.base_url.replace(/\/+$/, "") + "/api/events";
  const es = new EventSource(url);
  state.sse = es;
  const refetch = () => refreshInbox();
  for (const evt of ["inbox_created", "inbox_updated", "agent_event",
    "execution_completed", "action_plan_draft_ready", "reply_draft_ready"]) {
    es.addEventListener(evt, refetch);
  }
  es.onerror = () => { /* browser auto-reconnects */ };

  // Safety-net polling: some gateways drop long-lived SSE. Refresh every 15s.
  if (inboxPoll) clearInterval(inboxPoll);
  inboxPoll = setInterval(() => { refreshInbox().catch(() => {}); }, 15000);
}

// ---------- actions ----------
el.accept.addEventListener("click", async () => {
  const sub = state.matchedSub;
  if (!sub) return;
  const item = state.draftsBySub.get(sub);
  if (!item || !item.reply_draft) return;
  try {
    await invoke("inject_reply", { text: item.reply_draft });
  } catch (e) {
    console.error("[accept] inject failed", e);
  }
});

el.regen.addEventListener("click", async () => {
  const sub = state.matchedSub;
  if (!sub) return;
  const item = state.draftsBySub.get(sub);
  if (!item) return;
  try {
    await state.cc.instruction(item.id, "换一版更简短的回复");
  } catch (e) {
    console.error("[regen] failed", e);
  }
});

el.ignore.addEventListener("click", async () => {
  const sub = state.matchedSub;
  if (!sub) return;
  const item = state.draftsBySub.get(sub);
  if (!item) return;
  try {
    await state.cc.ignore(item.id);
    state.draftsBySub.delete(sub);
    matchAndRender();
  } catch (e) {
    console.error("[ignore] failed", e);
  }
});

// ---------- settings ----------
function openSettings() {
  el.setBase.value = state.settings.base_url || "";
  el.setTheme.value = state.settings.theme || "auto";
  el.setStatus.textContent = "";
  el.ghost.classList.add("hidden");
  el.settings.classList.remove("hidden");
  // The backend flips the panel out of non-activating mode here, which is what
  // actually makes the text fields typeable; focus the URL field once that has
  // landed so the caret is where the user expects it.
  invoke("set_settings_open", { open: true })
    .then(() => {
      requestAnimationFrame(() => {
        try {
          el.setBase.focus();
          el.setBase.select();
        } catch {}
      });
    })
    .catch(() => {});
  startAxPoll();
}
function closeSettings() {
  el.settings.classList.add("hidden");
  el.ghost.classList.remove("hidden");
  invoke("set_settings_open", { open: false }).catch(() => {});
  stopAxPoll();
}
el.setSave.addEventListener("click", async () => {
  const next = {
    ...state.settings,
    base_url: el.setBase.value.trim(),
    theme: el.setTheme.value,
  };
  try {
    await invoke("set_settings", { next });
    state.settings = next;
    state.cc.setBase(next.base_url);
    applyTheme();
    el.setStatus.textContent = "已保存";
    connectSse();
    refreshInbox();
    setTimeout(closeSettings, 500);
  } catch (e) {
    el.setStatus.textContent = "保存失败: " + e;
  }
});
el.setClose.addEventListener("click", closeSettings);
el.axOpen.addEventListener("click", () => {
  invoke("open_ax_settings").catch(() => {});
});

async function checkAx() {
  try {
    const ok = await invoke("ax_status");
    el.axPanel.classList.remove("hidden");
    if (ok) {
      el.axPanel.classList.remove("warn");
      el.axPanel.classList.add("ok");
      el.axStatus.textContent = "已授权 · 可读取当前钉钉会话";
    } else {
      el.axPanel.classList.remove("ok");
      el.axPanel.classList.add("warn");
      el.axStatus.textContent =
        "未授权 · 幽灵条无法识别钉钉会话或跟随显示。请在系统设置里授予「cc-stand-ghost」辅助功能权限；重新安装或版本升级需要重新勾选。";
    }
  } catch {
    // Non-macOS or command unavailable — hide the panel.
    el.axPanel.classList.add("hidden");
  }
}

let axPoll = null;
function startAxPoll() {
  checkAx();
  if (axPoll) clearInterval(axPoll);
  axPoll = setInterval(checkAx, 3000);
}
function stopAxPoll() {
  if (axPoll) { clearInterval(axPoll); axPoll = null; }
}

el.setTest.addEventListener("click", async () => {
  const raw = (el.setBase.value || "").trim();
  if (!raw) {
    el.setStatus.textContent = "请先填写 cc-stand 服务地址";
    return;
  }
  const base = raw.replace(/\/+$/, "");
  const url = base + "/api/inbox";
  el.setStatus.textContent = "测试中… " + url;
  el.setTest.disabled = true;
  try {
    const ctl = new AbortController();
    const t = setTimeout(() => ctl.abort(), 5000);
    const r = await fetch(url, { method: "GET", signal: ctl.signal });
    clearTimeout(t);
    if (!r.ok) {
      el.setStatus.textContent = `HTTP ${r.status} — 请检查地址或服务是否运行`;
      return;
    }
    let items = [];
    try {
      const data = await r.json();
      items = Array.isArray(data) ? data : (data.items || []);
    } catch {
      el.setStatus.textContent = "返回非 JSON — 可能是网关拦截或地址不是 cc-stand 服务";
      return;
    }
    el.setStatus.textContent = `连接正常 · inbox ${items.length} 条`;
  } catch (e) {
    const msg = e && e.name === "AbortError" ? "超时（5s）" : (e && e.message) || String(e);
    el.setStatus.textContent = "连接失败: " + msg;
  } finally {
    el.setTest.disabled = false;
  }
});

// ---------- drag offset persistence ----------
// The window is dragged via data-tauri-drag-region; capture the delta so the
// bar keeps its offset relative to the input box.
let dragSession = null; // { px, py, dx, dy }
let moveDebounce = null;
let safetyTimer = null;
// Fallback that only guards the pathological "native drag delivered no move
// events at all" case. It slides forward on every onMoved (see below) so a long,
// slow drag never trips it mid-gesture — the old fixed 4s-from-mousedown timer
// could fire while the user was still dragging, finalize drag_dx/dy at a
// half-way position, flip `dragging` back to false and let the follow loop fight
// the user, and then ignore the real drop position.
const DRAG_SAFETY_MS = 8000;

function armDragSafety() {
  clearTimeout(safetyTimer);
  safetyTimer = setTimeout(finishDrag, DRAG_SAFETY_MS);
}

async function finishDrag() {
  if (!dragSession) return;
  try {
    const pos = await getCurrentWindow().outerPosition();
    const scale = await getCurrentWindow().scaleFactor();
    const movedX = (pos.x - dragSession.px) / scale;
    const movedY = (pos.y - dragSession.py) / scale;
    const ndx = dragSession.dx + movedX;
    const ndy = dragSession.dy + movedY;
    state.settings.drag_dx = ndx;
    state.settings.drag_dy = ndy;
    await invoke("set_drag_offset", { dx: ndx, dy: ndy });
  } catch {}
  dragSession = null;
  invoke("set_dragging", { dragging: false }).catch(() => {});
}

document.querySelector(".bar").addEventListener("mousedown", async (e) => {
  if (e.button !== 0) return;
  invoke("set_dragging", { dragging: true }).catch(() => {});
  try {
    const pos = await getCurrentWindow().outerPosition();
    dragSession = { px: pos.x, py: pos.y, dx: state.settings.drag_dx, dy: state.settings.drag_dy };
  } catch { dragSession = null; }
  // Hard safety: never leave the bar detached from the input for long.
  armDragSafety();
});

// Native drags (data-tauri-drag-region -> OS startDragging) don't deliver a
// reliable mouseup to the webview, so settle on window move events instead.
getCurrentWindow().onMoved(() => {
  if (!dragSession) return;
  // Movement arrived: slide the safety fallback forward so it cannot fire in the
  // middle of a long drag, and (re)arm the 400ms settle debounce.
  armDragSafety();
  clearTimeout(moveDebounce);
  moveDebounce = setTimeout(() => {
    clearTimeout(safetyTimer);
    finishDrag();
  }, 400);
}).catch(() => {});

// ---------- bootstrap ----------
async function main() {
  try {
    state.settings = await invoke("get_settings");
  } catch {}
  state.cc.setBase(state.settings.base_url || "");
  applyTheme();
  render();

  // snapshot pushed by the Rust follow loop
  await listen("ghost://snapshot", (e) => {
    const snap = e.payload || {};
    const conv = snap.conversation || null;
    if (conv !== state.currentConv) {
      state.currentConv = conv;
      matchAndRender();
    }
  });
  await listen("ghost://settings-changed", (e) => {
    state.settings = e.payload;
    state.cc.setBase(state.settings.base_url || "");
    applyTheme();
    connectSse();
    refreshInbox();
  });
  await listen("ghost://open-settings", openSettings);

  if (state.settings.base_url) {
    el.settings.classList.add("hidden");
    el.ghost.classList.remove("hidden");
    connectSse();
    refreshInbox();
  } else {
    openSettings();
  }

  // If macOS Accessibility permission is missing (common after reinstall
  // because ad-hoc signed apps get a new TCC identity), surface the settings
  // panel so the user sees the fix path instead of a silently broken bar.
  try {
    const ok = await invoke("ax_status");
    if (!ok) openSettings();
  } catch {}
}

main();
