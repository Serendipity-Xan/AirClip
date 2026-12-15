const $ = (selector) => document.querySelector(selector);
const all = (selector) => [...document.querySelectorAll(selector)];
const call = (action, data = {}) => window.airclip("__KEY__", { action, ...data });
const icons = {
  home: "M3 10 12 3l9 7v10H14v-6h-4v6H3Z",
  transfer: "M7 4v16m-4-4 4 4 4-4M17 20V4m-4 4 4-4 4 4",
  devices: "M11 17H2V4h17v3M5 21h6M14 10h8v11h-8zM17 18h2",
  settings: "M4 6h6m4 0h6M4 12h11m4 0h1M4 18h2m4 0h10M10 4h4v4h-4zM15 10h4v4h-4zM6 16h4v4H6z",
  file: "M5 2h9l5 5v15H5zM14 2v6h5M9 13h6m-6 4h4",
  clip: "M8 5H4v16h16V5h-4M8 3h8v5H8zM9 13h6m-6 4h4",
  folder: "M2 5h7l3 3h10v12H2z",
  refresh: "M20 10a8 8 0 1 0-1 7M20 4v6h-6",
  phone: "M8 2h8q2 0 2 2v16q0 2-2 2H8q-2 0-2-2V4q0-2 2-2ZM11 19h2",
  pair: "M3 3h6v6H3zM15 3h6v6h-6zM3 15h6v6H3zM15 15h3v3h3m-6 3h1m5-6v1",
  upload: "M12 15V3M7 8l5-5 5 5M3 14v4q0 3 3 3h12q3 0 3-3v-4",
  download: "M12 3v12m-5-5 5 5 5-5M3 15v6h18v-6",
  menu: "M3 6h18M3 12h18M3 18h18",
  right: "m9 6 6 6-6 6", down: "m6 9 6 6 6-6", close: "m6 6 12 12M6 18 18 6",
  computer: "M2 4h20v13H2zM12 17v4m-4 0h8",
  server: "M3 3h18v7H3zM3 14h18v7H3zM6 6.5h1M6 17.5h1",
  wifi: "M2 8q10-9 20 0M5.5 12q6.5-6 13 0M9 16q3-3 6 0M12 20h.01",
  eye: "M2 12q10-16 20 0-10 16-20 0ZM9 12a3 3 0 1 0 6 0 3 3 0 1 0-6 0",
  key: "M2 6h20v13H2zM6 10h.1m4 0h.1m4 0h.1m4 0h.1M8 15h8",
  startup: "M12 2v10M7 5a9 9 0 1 0 10 0",
  send: "M3 4l19 8-19 8 3-8zM6 12h15",
  trash: "M3 6h18M9 6V3h6v3M5 6l1 15h12l1-15M10 10v7m4-7v7",
  image: "M3 4h18v16H3zM3 18l5-5 3 3 5-6 5 6M7 9h1",
  theme: "M21 14A9 9 0 0 1 10 3a9 9 0 1 0 11 11Z",
  timer: "M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0ZM12 7v5l4 2",
  layers: "M2 7l10-5 10 5-10 5zM2 12l10 5 10-5M2 17l10 5 10-5",
  window: "M3 4h18v16H3zM3 9h18M14 14h3v3h-3z",
};
const svg = (k) => `<svg aria-hidden="true" viewBox="0 0 24 24"><path d="${icons[k]}"/></svg>`;
const esc = (x) => String(x ?? "").replace(/[&<>"']/g, (c) =>
  ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
function bytes(n = 0) {
  let i = 0;
  while (n >= 1024 && i < 4) { i++; n /= 1024; }
  return `${n.toFixed(i ? 1 : 0)} ${["B", "KB", "MB", "GB", "TB"][i]}`;
}
const route = (r) => ({ lan: "局域网", p2p: "P2P 直连", offline: "公网暂存", stream: "公网中转", relay: "公网中转" })[r] || r || "正在连接";
const btn = (id, label, icon = "", cls = "") =>
  `<button class="${cls}" data-action="${id}">${icon ? svg(icon) : ""}${label}</button>`;
const tool = (id, label, icon) => `<button class="bare" data-action="${id}" title="${label}" aria-label="${label}">${svg(icon)}</button>`;
const field = (id, label, v = "", extra = "") =>
  `<label for="${id}">${label}</label><input id="${id}" autocomplete="off" value="${esc(v)}" ${extra}>`;
const check = (id, label, on, hint = "") => `<label class="check"><span class="grow">${label}${hint ? `<p>${hint}</p>` : ""}</span><input class="switch" role="switch" id="${id}" type="checkbox" ${on ? "checked" : ""}></label>`;
const empty = (k, text) => `<div class="empty">${svg(k)}${text}</div>`;
const heading = (name, action = "") => `<div class="bar"><h3>${name}</h3>${action}</div>`;
const list = (content) => `<div class="list">${content}</div>`;
const dlg = $("dialog"), section = $("section");
let s = {}, page = -1, tab = 0, lastTab = 2, detail = "", selected = new Set(), liveRows = [];
let records = [], version = -1, system = {}, pending = [], rectSig, notice, submit;
function toast(t) {
  clearTimeout(notice);
  const node = $("#toast");
  node.textContent = t;
  notice = setTimeout(() => (node.textContent = ""), 3100);
}
function report(error) {
  const message = String(error?.message || error);
  if (dlg.open) $("#error").textContent = message;
  else toast(message);
}
window.onunhandledrejection = (e) => report(e.reason);
function modal(title, html, label = "", confirm = null, danger = false) {
  submit = confirm;
  dlg.innerHTML = `<div class="bar"><h2 id="title">${title}</h2>${tool("close", "关闭", "close")}</div>
    ${html}<p id="error" role="alert" class="danger"></p>
    ${label ? `<div class="actions end">${btn("close", "取消")}${btn("confirm", label, "", danger ? "danger" : "primary")}</div>` : ""}`;
  if (!dlg.open) dlg.showModal();
  dlg.scrollTop = 0;
  moveDrop();
}
dlg.onclose = () => {
  if (dlg.open) return;
  dlg.replaceChildren();
  submit = null;
  moveDrop();
};
// Native HDROP sits over the visible part of the drop zone in physical pixels.
function moveDrop() {
  const d = $("#drop");
  let rect = [0, 0, 0, 0];
  if (d && !dlg.open) {
    const r = d.getBoundingClientRect(), y = Math.max(0, r.y), x = Math.max(0, r.x);
    rect = [x, y, Math.max(0, Math.min(innerWidth, r.right) - x), Math.max(0, Math.min(innerHeight, r.bottom) - y)]
      .map((v) => Math.round(v * devicePixelRatio));
  }
  const sig = JSON.stringify([rect, s.target]);
  if (rectSig !== sig) {
    rectSig = sig;
    call("rect", { rect, id: s.target || "" });
  }
}
$("main").onscroll = moveDrop;
new ResizeObserver(moveDrop).observe(section);
document.ondragover = document.ondrop = (e) => e.preventDefault();
const pages = ["首页", "传输", "设备", "设置"];
$("nav").innerHTML = pages.map((p, i) => `<button data-action="nav${i}" title="${p}" aria-label="${p}">
  ${svg(["home", "transfer", "devices", "settings"][i])}<span class="caption">${p}</span>${i === 1 ? '<span class="count"></span>' : ""}</button>`).join("");
const narrow = matchMedia("(max-width: 830px)"), dark = matchMedia("(prefers-color-scheme: dark)");
function collapse(on) {
  document.body.classList.toggle("compact", on);
  $("#menu").innerHTML = tool("menu", on ? "展开侧栏" : "折叠侧栏", "menu") + '<strong class="caption">AirClip</strong>';
  $("#menu button").setAttribute("aria-expanded", !on);
  moveDrop();
}
narrow.onchange = () => collapse(narrow.matches);
collapse(narrow.matches);
window.onresize = moveDrop;
let lastDark;
function appearance() {
  const flag = s.theme === "system" ? dark.matches : s.theme !== "light";
  if (flag === lastDark) return;
  lastDark = flag;
  document.documentElement.classList.toggle("light", !flag);
  call("theme", { flag });
}
dark.onchange = appearance;

function serverState() {
  if (!s.server) return "纯局域网";
  if (s.disconnect) return "已断开服务器";
  return s.online ? "服务器已连接" : "服务器未连接";
}
const visible = () => s.devices.filter((d) => !d.hidden);
const nameOf = (d) => d.alias || d.name || d.id.slice(-6);
const deviceIcon = (d) => /windows|mac|linux/i.test(d?.platform) ? "computer" : "phone";
function target() {
  const peers = visible().filter((d) => d.available);
  if (s.target) return peers.find((d) => d.id === s.target);
  // Match sender.ResolveTarget. The host sorts LAN and online devices first.
  return peers.length === 1 ? peers[0] : peers.find((d) => d.lan || d.online);
}
function targetOptions(current, allPeers = false) {
  const peers = visible().filter((d) => allPeers || d.available);
  return `<option value="">自动选择（优先局域网）</option>` +
    (current && !peers.some((d) => d.id === current) ? `<option selected value="${esc(current)}">未发现 · ${esc(current.slice(-6))}</option>` : "") +
    peers.map((d) => `<option value="${esc(d.id)}" ${current === d.id ? "selected" : ""}>${esc(nameOf(d))} · ${esc(d.id.slice(-6))} · ${esc(d.presence)}</option>`).join("");
}
function chooseTarget() {
  modal("默认发送目标", `<select aria-label="目标设备" id="target">${targetOptions(s.target, true)}</select>
    <p>自动选择优先使用局域网。多台设备均离线时，请指定目标。</p>`, "确定", async () => {
    await call("default", { id: $("#target").value });
  });
}
function groups() {
  const batches = new Map();
  for (const t of s.tasks || []) {
    if (!batches.has(t.Batch)) batches.set(t.Batch, []);
    batches.get(t.Batch).push(t);
  }
  return [...batches.values()].filter((g) => g.some((t) => t.State !== "done"));
}
function progress(g, i, mini = false) {
  const t = g[0], sum = (k) => g.reduce((a, b) => a + Math.max(0, b[k] || 0), 0);
  const size = sum("Size"), done = sum("Bytes"), pct = size ? Math.min(100, Math.floor(done * 100 / size)) : 0;
  const active = g.filter((x) => x.State !== "done");
  const state = !active.length ? "已完成" : active.some((x) => x.RemotePaused) ? "对方暂停" :
    active.every((x) => x.State === "paused") ? "已暂停" : `${bytes(sum("Speed"))}/s`;
  const many = !detail && t.Total > 1;
  return `<div class="progress"><div class="row">
    ${mini ? "" : `<input type="checkbox" aria-label="选择任务" data-i="${i}" ${selected.has(t.ID) ? "checked" : ""} ${active.length ? "" : "disabled"}>`}
    ${svg(t.Sending ? "upload" : "download")}<div class="grow"><h3 class="cut" title="${esc(t.Name)}">${esc(t.Name)}${many ? ` 等 ${t.Total} 个文件` : ""}</h3>
    <p class="cut">${esc(t.Peer)} · ${esc(route(active[0]?.Route || t.Route))}</p></div>
    ${many && !mini ? btn("detail" + i, "详情", "", "small") : ""}<strong class="accent">${pct}%</strong></div>
    <div class="track"><i style="width:${pct}%"></i></div>
    <div class="row sub"><span class="grow">${bytes(done)} / ${bytes(size)}</span>${state}</div></div>`;
}
function record(r, mini = false) {
  const date = new Date(r.At);
  return `<div class="row record">${svg(r.Sending ? "upload" : "download")}<div class="grow">
    <h3 class="cut selectable" title="${esc(r.Path || r.Name)}">${esc(r.Name)}</h3>
    <p class="cut">${esc(r.Peer)} · ${bytes(r.Size)} · ${esc(route(r.Route))}</p></div>
    <time title="${date.toLocaleString()}">${mini ? date.toLocaleTimeString([], {hour: "2-digit", minute: "2-digit"}) : date.toLocaleString()}</time></div>`;
}
function home() {
  const d = target(), peers = visible(), live = groups();
  const name = d ? nameOf(d) : s.target ? "目标暂不可用" : peers.length ? "选择目标设备" : "尚未配对设备";
  const status = d ? `${d.presence || "未发现在线状态"} · ${s.target ? "指定设备" : "自动选择"}` : "请先选择设备或扫码配对";
  const received = records.filter((r) => !r.Sending).slice(-4).reverse();
  return `<div class="home"><div>
    ${heading("发送至", `<span class="sub"><i class="dot ${s.online ? "good" : ""}"></i>${serverState()}</span>`)}
    <div class="list send"><div class="row target">${svg(deviceIcon(d))}<div class="grow">
      ${btn(peers.length || s.target ? "target" : "pair", `<span class="cut">${esc(name)}</span>${svg("down")}`)}
      <p class="cut" title="${esc(status)}">${esc(status)}</p></div>${tool("nav2", "管理设备与通道", "settings")}</div>
    <div class="drop" id="drop">${svg("upload")}<h2>拖入文件即可发送</h2><p>支持同时发送多个文件</p></div>
    <div class="row">${btn("picker", "选择文件", "file", "primary grow")}${btn("push", "发送剪贴板", "clip", "secondary grow")}</div></div>
    ${heading("接收位置", btn("local", "更改", "", "small"))}
    ${list(`<div class="row">${svg("folder")}<span class="grow cut selectable" title="${esc(s.dir)}">${esc(s.dir)}</span>${btn("open", "打开", "", "small")}</div>`)}
  </div><div>${heading("正在传输", btn("live", "查看全部", "", "small"))}
    ${list(live.slice(0, 2).map((g, i) => progress(g, i, true)).join("") || empty("transfer", "暂无正在传输的任务"))}
    ${heading("最近收件", btn("recent", "查看全部", "", "small"))}
    ${list(received.map((r) => record(r, true)).join("") || empty("download", "暂无收件"))}
  </div></div>`;
}

function transfers() {
  const tabs = ["正在传输", "已发送", "已接收", "待接收"];
  const head = `<div class="row tabs">${tabs.map((t, i) => btn("tab" + i, t, "", tab === i ? "active" : "")).join("")}</div>`;
  if (tab === 3) {
    const rows = pending.map((r, i) => `<div class="row">${svg("timer")}<div class="grow">
      <h3 class="cut" title="${esc(r.name)}">${esc(r.name)}</h3><p>${r.expires ? new Date(r.expires * 1000).toLocaleString() + " 到期" : "等待对方接收"}</p></div>
      ${btn("revoke" + i, "撤回", "", "danger")}</div>`).join("");
    return head + heading("已发送 · 等待对方接收", btn("pending", "刷新", "refresh", "small")) +
      list(rows || empty("timer", pendingStatus || "暂无待接收的文件"));
  }
  if (tab) {
    const rows = records.filter((r) => r.Sending === (tab === 1)).reverse();
    return head + list(rows.map((r) => record(r)).join("") || empty("file", "暂无" + tabs[tab] + "记录"));
  }
  const live = groups(), batch = live.find((g) => g[0].Batch === detail);
  if (detail && !batch) { detail = ""; selected.clear(); }
  liveRows = batch ? batch.map((t) => [t]) : live;
  if (!live.length) return head + list(empty("transfer", "暂无正在传输的任务"));
  const ids = activeRows().map((g) => g[0].ID);
  selected = new Set(ids.filter((id) => selected.has(id)));
  return head + `<div class="bar"><div class="actions">${detail ? btn("back", "返回批次") : ""}
    ${btn("all", selected.size === ids.length ? "取消全选" : "全选")}${btn("pause", "暂停")}
    ${btn("resume", selected.size ? "继续" : "全部继续")}${btn("cancel", "取消传输", "", "danger")}</div></div>` +
    list(liveRows.map((g, i) => progress(g, i)).join(""));
}
const activeRows = () => liveRows.filter((g) => g.some((t) => t.State !== "done"));
async function control(action) {
  const ids = activeRows().filter((g) => selected.has(g[0].ID) || (!selected.size && action === "resume"))
    .flat().filter((t) => t.State !== "done").map((t) => t.ID);
  if (!ids.length) return toast("请先选择任务");
  const data = { state: { pause: "paused", cancel: "cancelled", resume: "running" }[action], ids, whole: !detail };
  const apply = async () => { await call("control", data); selected.clear(); };
  if (action === "cancel") return modal("取消选中的传输？", "<p>保留发送原件和已完成文件。</p>", "取消传输", apply, true);
  await apply();
  await poll();
}
let pendingStatus = "", requestID = 0;
async function loadPending() {
  const id = ++requestID;
  pending = [];
  pendingStatus = "正在读取…";
  render();
  try {
    const rows = await call("pending");
    if (requestID !== id) return;
    pending = rows || [];
    pendingStatus = "";
  } catch (error) {
    if (requestID !== id) return;
    pendingStatus = esc(error?.message || error);
  }
  render();
}
const channels = ["局域网直连", "P2P 直连", "公网中转"];
const maskName = (mask) => channels.filter((_, i) => mask & (1 << i)).join("、");
function syncText(d) {
  if (d.conflict) return "本机已生效 · 通道设置有冲突";
  if (d.pending) return "本机已生效 · 对方连接后自动同步";
  if (!d.source) return "本机生效";
  const source = s.devices.find((peer) => peer.id === d.source);
  return d.source === s.id ? "本机已生效 · 由本机修改" : `同步自 ${source ? nameOf(source) : "设备"} · ${d.source.slice(-6)}`;
}
function devices() {
  const row = (d, i) => `<button class="row" data-action="device${i}">${svg(deviceIcon(d))}
    <span class="grow"><span class="cut">${esc(nameOf(d))} · ${esc(d.id.slice(-6))}${d.id === s.target ? ' <small class="accent">默认</small>' : ""}</span>
    <small class="cut ${d.conflict ? "warn" : ""}">${esc(d.hidden ? "已隐藏" : `${maskName(d.mask)} · ${syncText(d)}`)}</small></span>
    <span class="value cut ${d.lan || d.online ? "good" : ""}">${esc(d.presence)}</span>${svg("right")}</button>`;
  const rows = (hidden) => s.devices.map((d, i) => !!d.hidden === hidden ? row(d, i) : "").join("");
  const hidden = rows(true);
  return heading("本机") + list(`<div class="row">${svg("computer")}<div class="grow"><h3 class="cut">${esc(s.name)}</h3>
    <p class="cut selectable">${esc(s.id)}</p></div><span class="value">${serverState()}</span></div>`) +
    heading("其他设备", btn("target", "默认发送目标", "", "small")) + list(rows(false) || empty("pair", "暂无设备，请使用手机 AirClip 扫码配对")) +
    (hidden ? heading("已隐藏") + list(hidden) : "");
}
function editDevice(d) {
  const id = d.id;
  const info = `<p class="selectable">${esc(d.name)} · ${esc(d.platform || "设备")} · ${esc(id)}</p>`;
  if (d.hidden) return modal("恢复显示此设备？", info, "恢复显示", () => call("hide", { id, flag: false }));
  const save = async () => {
    const current = s.devices.find((v) => v.id === id);
    if (!current || current.mask !== d.mask || current.conflict !== d.conflict)
      throw Error("设备或通道状态已变化，请关闭后重新打开。");
    const mask = channels.reduce((v, _, i) => v | (+$("#opt" + i).checked << i), 0);
    if (!mask) throw Error("请至少保留一个通道");
    await call("device", { id, state: "sync", mask, alias: $("#alias").value.trim(), address: $("#addr").value.trim(), flag: $("#keep").checked });
    toast("本机已生效，当前批次沿用原通道");
  };
  modal("设备与通道", info + field("alias", "本机备注", d.alias, 'maxlength="48" placeholder="留空跟随设备名称"') +
    check("keep", "离线时保留在目标列表", d.keep) +
    `<div class="bar"><h3>双向传输通道</h3><small id="sync" class="${d.conflict ? "warn" : "accent"}">${esc(syncText(d))}</small></div>` +
    (d.conflict ? `<p>本机使用${maskName(d.mask)}，另一端使用${maskName(d.conflict)}。确认后将按下方选择同步。</p>
      <div class="actions">${btn("useLocal", "采用本机设置")}${btn("useRemote", "采用对方设置")}</div>` : "") +
    channels.map((v, i) => check("opt" + i, v, d.mask & (1 << i), ["优先自动发现，再尝试手填地址", "由服务器协助建立直连", "支持离线暂存"][i])).join("") +
    (!s.server || s.disconnect ? '<p class="warn">未连接服务器时仅能使用局域网直连。</p>' : "") +
    field("addr", "对方的虚拟局域网 IP 和端口（可选）", d.address, 'placeholder="10.0.0.2:18443"') +
    `<div class="actions">${btn("hide", "隐藏此设备", "", "danger")}${btn("setTarget", d.id === s.target ? "改为自动选择" : "设为默认目标")}</div>`,
    d.conflict ? "确认并同步" : "保存", save);
  const preset = (mask) => channels.forEach((_, i) => $("#opt" + i).checked = !!(mask & (1 << i)));
  if (d.conflict) {
    $('[data-action="useLocal"]').onclick = () => preset(d.mask);
    $('[data-action="useRemote"]').onclick = () => preset(d.conflict);
  }
  $('[data-action="hide"]').onclick = () => modal("隐藏此设备？", "<p>隐藏后无法向此设备发送。默认目标将恢复自动选择，之后可在设备页恢复显示。</p>", "隐藏", () => call("hide", { id, flag: true }), true);
  $('[data-action="setTarget"]').onclick = async () => {
    await call("default", { id: id === s.target ? "" : id });
    dlg.close(); await poll();
  };
}

const themes = { dark: "深色", light: "浅色", system: "跟随系统" };
function settings() {
  const item = (action, icon, title, value = "") => `<button data-action="${action}" class="row">${svg(icon)}<span class="grow cut">${title}</span>
    <span class="cut value" title="${esc(value)}">${esc(value)}</span>${svg("right")}</button>`;
  const toggle = (id, icon, label, checked, hint = "") => `<label class="row">${svg(icon)}<span class="grow">${label}${hint ? `<small class="cut">${hint}</small>` : ""}</span>
    <input type="checkbox" class="switch" role="switch" data-toggle="${id}" ${checked == null ? "disabled" : checked ? "checked" : ""}></label>`;
  return `<div class="settings">` + heading("常规") + list(
    item("local", "computer", "本机名称与接收位置", s.name) +
    item("appearance", "theme", "外观", themes[s.theme || "dark"]) +
    toggle("autostart", "startup", "开机启动", system.autostart) +
    toggle("sendTo", "send", "添加到右键「发送到」菜单", system.sendTo) +
    item("keys", "key", "快捷键与拖拽", s.dragEnabled ? s.dragKey : "") +
    item("dropzone", "window", "打开投递浮窗")) +
    heading("连接与发送") + list(
    item("network", "server", "服务器与共享密钥", serverState()) +
    item("pair", "pair", "扫码配对") +
    item("target", "devices", "默认发送目标", s.target ? (target() ? nameOf(target()) : s.target.slice(-6)) : "自动选择") +
    toggle("lanOnly", "wifi", "默认仅通过局域网发送", s.lanOnly, "仅适用于未单独设置通道的设备") +
    item("vps", "timer", "服务器离线暂存", s.server ? "保留时间与文件上限" : "未配置服务器")) +
    heading("接收与存储") + list(
    toggle("atomic", "layers", "整批收齐后写入剪贴板", s.atomic, "关闭后每个文件到达时立即写入") +
    toggle("bitmap", "image", "单张图片优先写入位图", s.bitmap, "关闭后按文件写入") +
    item("limits", "settings", "缓存、端口与中转并发") +
    item("open", "folder", "打开接收位置", s.dir) +
    item("clean", "trash", "清理临时缓存", "保留已接收文件")) +
    heading("应用") + list(item("openConfig", "file", "配置文件所在目录", s.configPath) +
    item("quit", "startup", '<span class="danger">退出 AirClip</span>')) + "</div>";
}
function config(network) {
  const html = network ? field("server", "服务器地址", s.server, 'placeholder="https://clip.example.com/airclip"') +
    '<p>留空时仅通过局域网连接。</p>' + field("token", "共享密钥", "", 'type="password" placeholder="留空保持原值"') +
    `<div class="actions">${btn("reveal", "显示密钥", "eye")}${btn("generate", "随机生成")}</div><p>重新生成并保存密钥后，其他设备也需要更新密钥。</p>` +
    check("disconnect", "完全断开服务器", s.disconnect, "停用服务器同步和公网传输，仅可使用局域网直连。") :
    field("name", "本机名称", s.name) + field("dir", "接收文件保存位置", s.dir) +
    `<div class="actions">${btn("folder", "选择目录", "folder")}${btn("open", "打开当前接收位置")}</div><p>更改仅影响后续收件，同名文件自动编号。</p>`;
  modal(network ? "服务器与共享密钥" : "本机与接收", html, "保存", async () => {
    await call("settings", {
      state: network ? "network" : "local",
      address: network ? s.dir : $("#dir").value.trim(), alias: network ? s.name : $("#name").value.trim(),
      value: network ? $("#server").value.trim() : s.server, flag: network ? $("#disconnect").checked : s.disconnect,
      token: network && $("#token").dataset.edited ? $("#token").value.trim() : "",
    });
    toast("设置已保存");
  });
  if (network) $("#token").oninput = (e) => e.target.dataset.edited = "1";
}
function shortcuts() {
  modal("快捷键与拖拽", '<p>点击输入框并按组合键，退格或 Delete 清除。拖拽键需要按住修饰键再点击鼠标左键或右键。</p>' +
    field("filesKey", "发送桌面或资源管理器中选中的文件", s.filesKey, 'readonly placeholder="未启用，例如 Ctrl+Alt+S"') +
    field("clipboardKey", "发送剪贴板", s.clipboardKey, 'readonly placeholder="未启用，例如 Ctrl+Alt+V"') +
    field("dragKey", "拖文件打开投递浮窗", s.dragKey, 'readonly placeholder="例如 Alt+MouseLeft"') +
    check("dragEnabled", "启用拖拽快捷键", s.dragEnabled), "保存", () => call("keys", {
      value: $("#filesKey").value, alias: $("#clipboardKey").value, address: $("#dragKey").value, flag: $("#dragEnabled").checked,
    }));
  for (const input of all("dialog input[readonly]")) {
    const drag = input.id === "dragKey";
    function capture(e, key) {
      const mods = [e.ctrlKey && "Ctrl", e.shiftKey && "Shift", e.altKey && "Alt"].filter(Boolean);
      if (!mods.length && !/^F\d+$/.test(key)) return;
      input.value = [...mods, key].join("+");
      if (drag) $("#dragEnabled").checked = true;
    }
    input.onkeydown = (e) => {
      if (["Tab", "Escape"].includes(e.key)) return;
      e.preventDefault();
      if (["Backspace", "Delete"].includes(e.key)) {
        input.value = "";
        if (drag) $("#dragEnabled").checked = false;
      } else if (!drag && /^(Key[A-Z]|Digit[0-9]|F([1-9]|1[0-2]))$/.test(e.code)) capture(e, e.code.replace(/^(Key|Digit)/, ""));
    };
    if (drag) {
      input.oncontextmenu = (e) => e.preventDefault();
      input.onmousedown = (e) => { if ([0, 2].includes(e.button)) capture(e, e.button === 0 ? "MouseLeft" : "MouseRight"); };
    }
  }
}

const numeric = (id, label, value, min, max) => `<div>${field(id, label, value, `required type="number" min="${min}" ${max ? `max="${max}"` : ""}`)}</div>`;
function limits() {
  modal("缓存、端口与中转并发", `<div class="fields">
    ${numeric("cacheDays", "缓存保留天数", s.cacheDays, 1, 365)}${numeric("cacheMB", "缓存上限（MiB）", s.cacheMB, 64, 102400)}
    ${numeric("lanPort", "局域网直连端口", s.lanPort, 1, 65535)}${numeric("relayThreads", "大文件并发线程数", s.relayThreads, 1, 12)}</div>
    <p>更改端口后需要重启 AirClip。公网大文件按体积调整并发，建议上限为 6 个线程。</p>`, "保存", () => {
    const values = Object.fromEntries(all("dialog input").map((input) => [input.id, input.valueAsNumber]));
    return call("limits", { value: JSON.stringify(values) });
  });
}
async function vps() {
  if (!s.server) return config(true);
  const {mb, hours} = await call("vps");
  modal("服务器离线暂存", `<div class="fields">${numeric("hours", "保留时间（小时）", hours, 1)}${numeric("mb", "单文件上限（MB）", mb, 50)}</div>
    <p>对方离线时，小于上限的文件可暂存到服务器。暂停不会延长保留时间，缩短期限可能清理已过期的文件。</p>`,
    "保存到服务器", () => call("vps", { value: $("#mb").value, address: $("#hours").value }));
}
async function pair() {
  const png = await call("pair"), uri = await call("pairURI");
  const params = new URL(uri).searchParams, lan = params.get("lan"), url = params.get("url");
  modal("用手机 AirClip 扫码配对", `<p>二维码和配对链接包含共享密钥，请勿分享。</p>
    ${!lan && !url ? '<p class="warn">未检测到局域网 IP，请连接局域网或配置服务器。</p>' : ""}
    <img src="data:image/png;base64,${esc(png)}" alt="配对二维码">
    <div class="actions">${btn("copy", "复制配对链接", "clip", "secondary")}${btn("network", "服务器与密钥")}</div>
    <details><summary>查看配对信息</summary><p class="copy">${esc(s.name)} · ${esc(s.id)}<br>服务器　${esc(url || "纯局域网")}<br>局域网　${esc(lan || "未检测到地址")}<br>TLS 指纹　${esc(params.get("fp"))}</p></details>`);
  $('[data-action="copy"]').onclick = async (e) => {
    const button = e.currentTarget;
    try { await navigator.clipboard.writeText(uri); }
    catch {
      const input = document.createElement("input");
      input.readOnly = true;
      input.value = uri;
      dlg.append(input);
      input.select();
      if (!document.execCommand("copy")) throw Error("请手动复制配对链接");
      input.remove();
    }
    button.textContent = "已复制";
  };
}

let lastContent = "", polling = false, repoll = false;
function render() {
  if (page < 0) return;
  const content = [home, transfers, devices, settings][page]();
  if (lastContent === content) return;
  lastContent = content;
  const focused = document.activeElement;
  const key = focused?.dataset.action, index = focused?.dataset.i;
  const restore = $("#body").contains(focused);
  $("#body").innerHTML = content;
  if (restore && (key || index != null)) {
    const attr = key ? `[data-action="${key}"]` : `[data-i="${index}"]`;
    $("#body").querySelector(attr)?.focus({ preventScroll: true });
  }
  moveDrop();
}
function selectTab(i) {
  tab = i;
  detail = "";
  selected.clear();
  if (i === 1 || i === 2) lastTab = tab;
  if (i === 3) return loadPending();
  render();
}
function show(i, requestedTab) {
  page = i;
  detail = "";
  selected.clear();
  $("main").scrollTop = 0;
  all("nav button").forEach((b, j) => {
    b.classList.toggle("active", j === page);
    if (j === page) b.setAttribute("aria-current", "page");
    else b.removeAttribute("aria-current");
  });
  const actions = [
    tool("refresh", "刷新设备", "refresh") + btn("pair", "扫码配对", "pair"),
    btn("clear", "清除历史", "trash", "danger"),
    tool("refresh", "刷新设备", "refresh") + btn("pair", "扫码配对", "pair", "secondary"),
    "",
  ];
  section.innerHTML = `<header><h1>${pages[i]}</h1><div class="actions">${actions[i]}</div></header><div id="body"></div>`;
  lastContent = "";
  if (page === 1) return selectTab(requestedTab ?? (groups().length ? 0 : lastTab));
  render();
  if (page === 3) call("system").then((v) => { system = v || {}; render(); });
}
async function poll() {
  if (polling) { repoll = true; return; }
  polling = true;
  try {
    const snapshot = await call("snapshot");
    const historyChanged = version !== snapshot.version;
    if (historyChanged) {
      const h = await call("history");
      records = h.list || [];
      version = h.version;
    }
    s = snapshot;
    appearance();
    $(".count").textContent = groups().length || "";
    $("footer").innerHTML = `<div class="row" title="${esc(s.name)} · ${serverState()}">${svg("computer")}<div class="caption grow">
      <h3 class="cut">${esc(s.name)}</h3><p class="cut"><i class="dot ${s.online ? "good" : ""}"></i>${serverState()}</p></div></div>`;
    const request = s.page;
    if (request || page === -1) {
      if (dlg.open) dlg.close();
      show(({ home: 0, live: 1, devices: 2, settings: 3, pair: 2, network: 3 })[request] ?? 0, 0);
      await call("focus");
      if (request === "pair") await pair();
      if (request === "network") config(true);
      if (request === "picker") await call("picker", { id: s.target || "" });
    } else if (page !== 1 || !tab || historyChanged) render();
  } finally {
    polling = false;
    if (repoll) { repoll = false; poll(); }
  }
}
section.onchange = async (e) => {
  const box = e.target, { i, toggle } = box.dataset;
  if (i != null) {
    const id = liveRows[i][0].ID;
    if (box.checked) selected.add(id);
    else selected.delete(id);
    return render();
  }
  if (!toggle) return;
  const flag = box.checked;
  box.disabled = true;
  try {
    await call("toggle", { id: toggle, flag });
    if (toggle === "autostart" || toggle === "sendTo") system[toggle] = flag;
    await poll();
  } catch (error) {
    box.checked = !flag;
    report(error);
  } finally { box.disabled = false; }
};
async function action(a) {
  if (a === "menu") return collapse(!document.body.classList.contains("compact"));
  if (a.startsWith("nav")) return show(+a.slice(3));
  if (a === "live" || a === "recent") return show(1, a === "live" ? 0 : 2);
  if (a.startsWith("tab")) return selectTab(+a.slice(3));
  if (a.startsWith("detail") || a === "back") {
    detail = a === "back" ? "" : liveRows[+a.slice(6)][0].Batch;
    selected.clear();
    return render();
  }
  if (a === "all") {
    const rows = activeRows();
    selected = new Set(selected.size === rows.length ? [] : rows.map((g) => g[0].ID));
    return render();
  }
  if (["pause", "cancel", "resume"].includes(a)) return control(a);
  if (a === "pending") return loadPending();
  if (a.startsWith("revoke")) {
    const r = pending[+a.slice(6)];
    return modal("撤回待接收文件？", `<p>${esc(r.name)}</p><p>将从服务器移除暂存文件，保留本机原件。</p>`, "撤回", async () => {
      pending = await call("revoke", { value: r.id }) || [];
      render();
    }, true);
  }
  if (a === "clear") {
    const r = await call("review");
    return modal("清除全部历史记录？", `<p>将 ${r.count} 个可核实的接收文件（${bytes(r.size)}）移入回收站。保留发送原件、已修改文件和其他文件。</p>
      <p>${Object.keys(r.dirs || {}).map(esc).join("<br>")}</p>`, "确认清除", async () => {
        await call("clear", { version: r.version });
        toast("已清除历史记录");
      }, true);
  }
  if (a === "close") return dlg.close();
  if (a === "confirm") {
    for (const input of all("dialog input")) if (!input.reportValidity()) return;
    const confirm = submit;
    await confirm();
    if (submit === confirm) dlg.close();
    return poll();
  }
  if (a === "target") return chooseTarget();
  if (a.startsWith("device")) return editDevice(s.devices[+a.slice(6)]);
  if (a === "pair") return pair();
  if (a === "keys") return shortcuts();
  if (a === "limits") return limits();
  if (a === "vps") return vps();
  if (a === "network" || a === "local") return config(a === "network");
  if (a === "appearance") return modal("外观", `<select id="theme" aria-label="外观">${Object.entries(themes).map(([k, v]) =>
    `<option value="${k}" ${k === (s.theme || "dark") ? "selected" : ""}>${v}</option>`).join("")}</select>`,
    "确定", () => call("appearance", { value: $("#theme").value }));
  if (a === "reveal" || a === "generate") {
    const input = $("#token");
    if (a === "generate") {
      const bytes = crypto.getRandomValues(new Uint8Array(24));
      input.value = btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_");
      input.dataset.edited = "1";
      input.type = "text";
    } else {
      if (!input.value && !input.dataset.edited) input.value = await call("token");
      input.type = input.type === "password" ? "text" : "password";
    }
    $('[data-action="reveal"]').innerHTML = svg("eye") + (input.type === "password" ? "显示密钥" : "隐藏密钥");
    return;
  }
  if (a === "folder") {
    const p = await call("folder");
    if (p && $("#dir")) $("#dir").value = p;
    return;
  }
  if (a === "clean") {
    const r = await call("clean");
    return toast(`已清理 ${bytes(r.FreedBytes)} 临时文件`);
  }
  if (a === "quit") return modal("退出 AirClip？", "<p>退出后将停止后台收发和快捷键服务。</p>", "退出", () => call("quit"), true);
  if (a === "refresh") toast("正在刷新设备");
  if (["picker", "push", "refresh", "open", "openConfig", "dropzone"].includes(a)) return call(a, { id: s.target || "" });
}
document.onclick = async (e) => {
  const button = e.target.closest("[data-action]");
  if (!button || button.onclick || button.disabled) return;
  button.disabled = true;
  try { await action(button.dataset.action); }
  catch (error) { report(error); }
  finally { button.disabled = false; }
};
poll();
setInterval(poll, 650);
