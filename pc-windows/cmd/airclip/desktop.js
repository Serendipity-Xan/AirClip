const $ = (selector) => document.querySelector(selector);
const all = (selector) => [...document.querySelectorAll(selector)];
const call = (action, data = {}) => window.airclip("__KEY__", { action, ...data });
const icons = {
  home: 'M3 10 12 3l9 7v10a1 1 0 0 1-1 1h-5v-8H9v8H4a1 1 0 0 1-1-1Z',
  back: 'M20 12H4m7-7-7 7 7 7', check: 'M5 12l4 4L20 5',
  route: 'M7 21V9M3 12l4-4 4 4m-4 6c5 0 10-3 10-10V3m-4 4 4-4 4 4',
  bolt: 'M14 2 4 14h7l-1 8 10-12h-7Z',
  cloud: 'M7 19a5 5 0 0 1-1-10 6.5 6.5 0 0 1 12.4 1.2A4.5 4.5 0 0 1 18 19Zm2-6 2 2 4-4',
  usb: 'M12 21V3m-3 3 3-4 3 4M6 11v3l6 4m6-9v3l-6 4M5 9h2v2H5zm12-2h2v2h-2z',
  sun: 'M17 12a5 5 0 1 1-10 0 5 5 0 1 1 10 0ZM12 2v2m0 16v2M2 12h2m16 0h2M5 5l1 1m12 12 1 1M5 19l1-1M18 6l1-1',
  palette: 'M12 2a10 10 0 1 0 0 20c4 0-2-6 4-6h2c7 0 5-14-6-14ZM7 10h.3M11 6.5h.3m4 1h.3M18 11h.3',
  movie: 'M3 5h18v14H3zM3 10h18M6 5l3 5m3-5 3 5',
  note: 'M4 6h16M4 12h16M4 18h10',
  inbox: 'M3 14l3-10h12l3 10v6H3zM3 14h5l2 3h4l2-3h5',
  radar: 'M22 12a10 10 0 1 1-5-8.66M18 12a6 6 0 1 1-5-5.92M12 12l8-8M11 12h2',
  gear: 'M10 2h4l.8 2.7 2.1 1.2 2.7-.6 2 3.4-1.9 2v2.6l1.9 2-2 3.4-2.7-.6-2.1 1.2L14 22h-4l-.8-2.7-2.1-1.2-2.7.6-2-3.4 1.9-2v-2.6l-1.9-2 2-3.4 2.7.6 2.1-1.2ZM16 12a4 4 0 1 1-8 0 4 4 0 0 1 8 0Z',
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
const routes = new Map([
  ['usb', ['USB 有线', 'good', 'usb']], ['lan', ['局域网直连', 'good', 'wifi']],
  ['p2p', ['P2P 直连', 'teal', 'bolt']], ['stream', ['公网流式', 'blue', 'cloud']],
  ['relay', ['公网中转', 'blue', 'cloud']], ['offline', ['离线暂存', 'warn', 'inbox']],
]);
const route = r => routes.get(r)?.[0] || r || '正在连接';
function routePill(key, count = '') {
  const [title, color, icon] = routes.get(key) || [key || '未知通道', 'sub', 'route'];
  return pill(title + count, color, icon);
}
function fileIcon(item) {
  const name = item.Name;
  const kind = /\.(png|jpe?g|webp|gif|bmp|heic|svg|avif)$/i.test(name) ? 'image' :
    /\.(mp4|mkv|mov|avi|webm)$/i.test(name) ? 'movie' : /\.(txt|md|json|log)$/i.test(name) ? 'note' : 'file';
  const color = routes.get(item.Route)?.[1] || 'accent';
  return `<span class="file-icon ${color}">${tile(kind, color)}<b>${svg(item.Sending ? 'upload' : 'download')}</b></span>`;
}
const btn = (id, label, icon = "", cls = "") =>
  `<button class="${cls}" data-action="${id}">${icon ? svg(icon) : ""}${label}</button>`;
const tool = (id, label, icon) => `<button class="bare" data-action="${id}" title="${label}" aria-label="${label}">${svg(icon)}</button>`;
const field = (id, label, v = "", extra = "") =>
  `<label for="${id}">${label}</label><input id="${id}" autocomplete="off" value="${esc(v)}" ${extra}>`;
const check = (id, label, on, hint = "") => `<label class="check"><span class="grow">${label}${hint ? `<p>${hint}</p>` : ""}</span><input class="switch" role="switch" id="${id}" type="checkbox" ${on ? "checked" : ""}></label>`;
const tile = (icon, tone = 'accent') => `<span class="tile ${tone}">${svg(icon)}</span>`;
const pill = (text, tone, icon) => `<span class="pill ${tone}">${icon ? svg(icon) : '<i class="dot"></i>'}${esc(text)}</span>`;
const empty = (k, text) => `<div class="empty">${tile(k)}<span>${text}</span></div>`;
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
  if (dlg.open) {
    $('#error').textContent = message;
    $('#error').scrollIntoView({block:'nearest'});
  }
  else toast(message);
}
window.onunhandledrejection = (e) => report(e.reason);
function modal(title, html, label = "", confirm = null, danger = false) {
  submit = confirm;
  dlg.innerHTML = `<div class="bar"><h2 id="title">${title}</h2>${tool("close", "关闭", "close")}</div>
    ${html}<p id="error" role="alert" class="danger"></p>
    ${label ? `<div class="actions end">${btn("close", "取消")}${btn("confirm", label, "", danger ? "danger" : "primary")}</div>` : ""}`;
  dlg.classList.toggle('channel-editor', !!dlg.querySelector('#opt0'));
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
const appVersion = "__VERSION__";
const pages = ["首页", "传输", "设备", "设置"];
$("nav").innerHTML = pages.map((p, i) => `<button data-action="nav${i}" title="${p}" aria-label="${p}">
  ${svg(["home", "transfer", "devices", "gear"][i])}<span class="caption">${p}</span>${i === 1 ? '<span class="count"></span>' : ""}</button>`).join("");
const narrow = matchMedia("(max-width: 720px)"), dark = matchMedia("(prefers-color-scheme: dark)");
function collapse(on) {
  document.body.classList.toggle("compact", on);
  const menu = $("#menu");
  menu.title = on ? "展开侧栏" : "折叠侧栏";
  menu.setAttribute("aria-label", `AirClip · ${menu.title}`);
  menu.setAttribute("aria-expanded", !on);
  moveDrop();
}
narrow.onchange = () => collapse(narrow.matches);
collapse(narrow.matches);
window.onresize = moveDrop;
let lastDark;
const accents = {
  indigo: ['靛青蓝', '#4f6bed', '#b9c3ff', '#465aa9'], violet: ['极光紫', '#7c5cfc', '#cebdff', '#6648b9'],
  teal: ['青碧色', '#0d9488', '#80d5c9', '#006b61'], green: ['翡翠绿', '#10b981', '#83d9aa', '#116d48'],
  rose: ['玫瑰红', '#e11d48', '#ffb2be', '#a92a47'], amber: ['琥珀橙', '#d97706', '#ffb86b', '#8c5000'],
};
const accentKey = () => Object.hasOwn(accents, s.accent) ? s.accent : 'indigo';
function appearance() {
  const flag = s.theme === "system" ? dark.matches : s.theme !== "light";
  const palette = accents[accentKey()];
  const root = document.documentElement;
  root.style.setProperty('--accent', palette[flag ? 2 : 3]);
  root.style.setProperty('--seed', palette[1]);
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
    if (t.State === "failed") continue;
    if (!batches.has(t.Batch)) batches.set(t.Batch, []);
    batches.get(t.Batch).push(t);
  }
  return [...batches.values()].filter((g) => g.some((t) => t.State !== "done"));
}
const needsAction = t => t.State === "failed" || t.ConfirmWAN;
function attention() {
  const tasks = (s.tasks || []).filter(needsAction);
  if (!tasks.length) return "";
  return heading("需要处理") + list(tasks.map(t => {
    const why = t.ConfirmWAN ? "有线连接中断，未找到可用局域网。改走已允许的 P2P 或公网可能消耗流量。" : t.Note || "传输中断";
    const cmd = (a, label, cls = "") => `<button class="small ${cls}" data-action="${a}" data-job="${esc(t.ID)}">${label}</button>`;
    const buttons = t.ConfirmWAN ? cmd("denyWAN", "不切换") + cmd("allowWAN", "允许本次切换", "secondary") :
      cmd("dismiss", "移除") + (t.Retryable ? cmd("retry", "重试", "secondary") : "");
    return `<div class="row attention"><div class="grow"><h3 class="cut">${esc(t.Name)} · ${esc(t.Peer)}</h3>
      <p class="warn">${esc(why)}</p><p>${bytes(t.Bytes)} / ${bytes(t.Size)}</p></div><div class="actions">${buttons}</div></div>`;
  }).join(""));
}
function transferStatus(active, note, speed) {
  const moving = active.filter(x => x.State !== "paused" && !x.RemotePaused);
  const idle = Math.min(...moving.map(x => x.IdleSeconds || 0));
  const elapsed = Number.isFinite(idle) && idle >= 2 ? ` · ${idle} 秒` : "";
  if (note && note !== "等待接收端确认") return esc(note);
  if (speed) return `${bytes(speed)}/s`;
  if (note) return esc(note) + elapsed;
  const job = moving[0];
  if (job?.Route === "stream") {
    if (!elapsed) return job.Sending ? "正在上传分块" : "正在接收分块";
    return (job.Sending ? "等待接收进度更新" : "等待分块确认") + elapsed;
  }
  return elapsed ? "等待传输进度更新" + elapsed : "正在传输";
}
function progress(g, i, mini = false) {
  const t = g[0], sum = (k) => g.reduce((a, b) => a + Math.max(0, b[k] || 0), 0);
  const size = sum("Size"), done = sum("Bytes"), pct = size ? Math.min(100, Math.floor(done * 100 / size)) : 0;
  const active = g.filter((x) => x.State !== "done");
  const note = active.find(x => x.Note)?.Note;
  const state = !active.length ? "已完成" : active.some(x => x.ConfirmWAN) ? "等待确认" :
    active.some((x) => x.RemotePaused) ? "对方暂停" : active.every((x) => x.State === "paused") ? "已暂停" :
    transferStatus(active, note, sum("Speed"));
  const fallback = g.find(x => x.Fallback)?.Fallback;
  const many = !detail && t.Total > 1;
  return `<div class="progress"><div class="row">
    ${mini ? "" : `<input type="checkbox" aria-label="选择任务" data-i="${i}" ${selected.has(t.ID) ? "checked" : ""} ${active.length ? "" : "disabled"}>`}
    ${fileIcon(t)}<div class="grow"><h3 class="cut" title="${esc(t.Name)}">${esc(t.Name)}${many ? ` 等 ${t.Total} 个文件` : ""}</h3>
    <p class="cut">${esc(t.Peer)} · ${esc(route(active[0]?.Route || t.Route))}</p></div>
    ${many && !mini ? btn("detail" + i, "详情", "", "small") : ""}<strong class="accent">${pct}%</strong></div>
    ${fallback ? `<p class="warn">${esc(fallback)}</p>` : ""}
    <div class="track"><i style="width:${pct}%"></i></div>
    <div class="row sub"><span class="grow">${bytes(done)} / ${bytes(size)}</span>${state}</div></div>`;
}
function record(r, mini = false) {
  const date = new Date(r.At);
  const time = `<time title="${date.toLocaleString()}">${date.toLocaleTimeString('zh-CN', {hour:'2-digit', minute:'2-digit', hour12:false})}</time>`;
  const peer = `${r.Sending ? '发往' : '来自'} ${esc(r.Peer || '未知设备')}`;
  return `<div class="row record ${mini ? '' : 'full'}">${fileIcon(r)}<div class="grow">
    <h3 class="cut selectable" title="${esc(r.Path || r.Name)}">${esc(r.Name || '未命名文件')}</h3>
    <p class="cut" title="${peer}">${peer} · ${bytes(r.Size)}</p>
    <div class="actions">${routePill(r.Route)}${time}</div>
    ${r.Fallback ? `<p class="selectable">${esc(r.Fallback)}</p>` : ''}</div></div>`;
}
function historyCards(rows) {
  const today = new Date(), yesterday = new Date();
  yesterday.setDate(today.getDate() - 1);
  const days = new Map(), counts = new Map();
  for (const r of rows) {
    const day = new Date(r.At).toLocaleDateString('zh-CN');
    if (!days.has(day)) days.set(day, []);
    days.get(day).push(r);
    counts.set(r.Route, (counts.get(r.Route) || 0) + 1);
  }
  const stats = [...routes.keys()].filter(k => counts.has(k)).map(k => routePill(k, ` · ${counts.get(k)}`)).join('');
  return (stats ? `<div class="actions stats">${stats}</div>` : '') + [...days].map(([day, entries]) => {
    const label = day === today.toLocaleDateString('zh-CN') ? '今天' : day === yesterday.toLocaleDateString('zh-CN') ? '昨天' : day;
    return heading(`${label} · ${entries.length} 条`) + entries.map(r => record(r)).join('');
  }).join('');
}
function home() {
  const d = target(), peers = visible(), live = groups();
  const name = d ? nameOf(d) : s.target ? "目标暂不可用" : peers.length ? "选择目标设备" : "尚未配对设备";
  const tone = d?.lan ? 'good' : d?.online ? 'blue' : d ? 'warn' : 'accent';
  const status = d?.presence || (d ? '状态未知' : peers.length ? '待选择' : '待配对');
  const receiving = s.tasks?.some(t => !t.Sending && t.State === 'running' && !t.RemotePaused);
  const choices = peers.length > 1 ? `<div class="actions peers">${peers.slice(0, 3).map(p =>
    `<button data-action="peer${s.devices.indexOf(p)}" aria-pressed="${d === p}" title="${esc(nameOf(p))}">${svg(deviceIcon(p))}<span class="cut">${esc(nameOf(p))}</span></button>`).join('')}${peers.length > 3 ? btn('target', `+${peers.length-3}`) : ''}</div>` : '';
  const card = (id, icon, color, label, hint) => {
    const content = `${tile(icon, color)}<strong>${label}</strong><small class="cut" title="${esc(hint)}">${esc(hint)}</small>`;
    return id === 'drop' ? `<div id="drop" class="quick">${content}</div>` : `<button class="quick" data-action="${id}">${content}</button>`;
  };
  const received = records.filter((r) => !r.Sending).slice(live.length ? -3 : -4).reverse();
  const active = live.length ? heading("正在传输", btn("live", "查看全部", "", "small")) +
    list(live.slice(0, 2).map((g, i) => progress(g, i, true)).join("")) : "";
  const hint = d ? `${s.target ? '默认发送目标' : '自动选择 · 优先局域网'} · ${serverState()}` :
    peers.length ? '请选择接收设备' : '用手机打开 AirClip，扫描本机二维码';
  return `<header class="brand"><span id="homeLogo"></span><div class="grow"><h1>AirClip</h1><small class="cut" title="${esc(s.name)}">${esc(s.name)}</small></div>
      ${pill(receiving ? '正在接收' : '接收已开启', 'good', 'wifi')}</header>
    <div class="home"><div>
      <div class="connection ${tone}"><div class="row">${pill(status, tone)}<span class="grow"></span>${btn('refresh','探测','radar','tonal')}</div>
        <button class="target" data-action="${peers.length || s.target ? 'target' : 'pair'}"><span class="cut" title="${esc(name)}">${esc(name)}</span>${svg('down')}</button>
        <p>${hint}</p>${choices}
        ${d ? `<button class="routes row" data-action="device${s.devices.indexOf(d)}">${svg('route')}<span class="grow">传输通道<small class="${d.conflict ? 'warn' : ''}">${maskName(d.mask)} · ${esc(syncText(d))}</small></span>${svg('right')}</button>` : btn(peers.length ? 'target' : 'pair', peers.length ? '选择设备' : '扫码配对', peers.length ? 'devices' : 'pair', 'primary wide')}
      </div>
      ${heading('发送文件', btn('pair', '扫码配对', 'pair', 'small'))}
      <div class="grid">${card('picker','folder','good','选择文件','支持多选文件')}${card('drop','upload','blue','拖到这里发送','从资源管理器拖入')}</div>
      ${heading('剪贴板与收件', btn('keys','快捷键','key','small'))}
      <div class="grid">${card('push','clip','purple','发送剪贴板',s.clipboardKey || '发送当前剪贴板内容')}${card('open','inbox','accent','打开接收目录',s.dir || '查看已接收文件')}</div>
    </div><div>
      ${attention()}${active}
      ${heading('最近收到', btn('recent', '全部记录', 'right', 'small more'))}
      ${list(received.map(r => record(r, true)).join('') || empty('inbox', '暂无收件'))}
      <div class="row location">${svg('folder')}<span class="grow cut selectable" title="${esc(s.dir)}">${esc(s.dir)}</span>${btn('local', '更改', '', 'small')}</div>
    </div></div>`;
}

function transfers() {
  const tabs = ["正在传输", "已发送", "已接收", "待接收"];
  const head = `<div class="row tabs" role="group" aria-label="传输状态">${tabs.map((t, i) =>
    `<button data-action="tab${i}" aria-pressed="${tab === i}" class="${tab === i ? 'active' : ''}">${t}</button>`).join('')}</div>` + (tab === 0 ? attention() : '');
  if (tab === 3) {
    const rows = pending.map((r, i) => `<div class="row">${svg("timer")}<div class="grow">
      <h3 class="cut" title="${esc(r.name)}">${esc(r.name)}</h3><p>${r.expires ? new Date(r.expires * 1000).toLocaleString() + " 到期" : "等待对方接收"}</p></div>
      ${btn("revoke" + i, "撤回", "", "danger")}</div>`).join("");
    return head + heading("已发送 · 等待对方接收", btn("pending", "刷新", "refresh", "small")) +
      list(rows || empty("timer", pendingStatus || "暂无待接收的文件"));
  }
  if (tab) {
    const rows = records.filter((r) => r.Sending === (tab === 1)).reverse();
    return head + (rows.length ? historyCards(rows) : list(empty('timer', '暂无' + tabs[tab] + '记录')));
  }
  const live = groups(), batch = live.find((g) => g[0].Batch === detail);
  if (detail && !batch) { detail = ""; selected.clear(); }
  liveRows = batch ? batch.map((t) => [t]) : live;
  if (!live.length) return s.tasks?.some(needsAction) ? head : head + list(empty("transfer", "暂无正在传输的任务"));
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
const maskName = (mask) => channels.filter((_, i) => mask & (1 << i)).join(" → ");
function syncText(d) {
  if (d.conflict) return "本机已生效 · 通道设置有冲突";
  if (d.pending) return "本机已生效 · 对方连接后自动同步";
  if (!d.source) return "本机生效";
  const source = s.devices.find((peer) => peer.id === d.source);
  return d.source === s.id ? "本机已生效 · 由本机修改" : `同步自 ${source ? nameOf(source) : "设备"} · ${d.source.slice(-6)}`;
}
function devices() {
  const row = (d, i) => `<button class="row" data-action="device${i}">${tile(deviceIcon(d), d.hidden ? 'sub' : d.lan ? 'good' : 'blue')}
    <span class="grow"><span class="cut">${esc(nameOf(d))} · ${esc(d.id.slice(-6))}${d.id === s.target ? ' <small class="accent">默认</small>' : ""}</span>
    <small class="cut ${d.conflict ? "warn" : ""}">${esc(d.hidden ? "已隐藏" : `${maskName(d.mask)} · ${syncText(d)}`)}</small></span>
    ${pill(d.presence || '离线', d.lan ? 'good' : d.online ? 'blue' : 'sub')}${svg('right')}</button>`;
  const rows = (hidden) => s.devices.map((d, i) => !!d.hidden === hidden ? row(d, i) : "").join("");
  const hidden = rows(true);
  const usb = s.usbTethered == null ? "正在检查 USB 网络共享…" : s.usbTethered ?
    "已识别 USB 共享网卡 · 实际通道请查看传输任务" : "未识别 USB 共享网卡 · 插线后请在手机开启 USB 网络共享";
  return heading("本机") + list(`<div class="row">${tile("computer")} <div class="grow"><h3 class="cut">${esc(s.name)}</h3>
    <p class="cut selectable">${esc(s.id)}</p><p>${usb}</p></div><span class="value">${serverState()}</span></div>`) +
    heading("其他设备", btn("target", "默认发送目标", "", "small")) + list(rows(false) || empty("pair", "暂无设备，请使用手机 AirClip 扫码配对")) +
    (hidden ? heading("已隐藏") + list(hidden) : "");
}
function editDevice(d) {
  const id = d.id;
  const info = `<p class="selectable">${esc(d.name)} · ${esc(d.platform || "设备")} · ${esc(id)}</p>`;
  if (d.hidden) return modal("恢复显示此设备？", info, "恢复显示", () => call("hide", { id, flag: false }));
  const save = async () => {
    const current = s.devices.find((v) => v.id === id);
    if (!current || ['mask','conflict','hidden','alias','address','keep'].some(k => current[k] !== d[k]))
      throw Error("设备或通道状态已变化，请关闭后重新打开。");
    const mask = channels.reduce((v, _, i) => v | (+$("#opt" + i).checked << i), 0);
    if (!mask) throw Error("请至少保留一个通道");
    await call("device", { id, state: "sync", mask, alias: $("#alias").value.trim(), address: $("#addr").value.trim(), flag: $("#keep").checked });
    toast("本机已生效，当前批次沿用原通道");
  };
  modal(esc(nameOf(d)), info + '<p>保存后本机立即生效，已开始的批次继续使用原通道。</p>' +
    `<div class="bar"><h3>双向传输通道</h3><small id="sync" class="${d.conflict ? "warn" : "accent"}">${esc(syncText(d))}</small></div>` +
    (d.conflict ? `<p>本机使用${maskName(d.mask)}，另一端使用${maskName(d.conflict)}。确认后将按下方选择同步。</p>
      <div class="actions">${btn("useLocal", "采用本机设置")}${btn("useRemote", "采用对方设置")}</div>` : "") +
    channels.map((v, i) => check("opt" + i, v, d.mask & (1 << i), ["手动开启手机 USB 网络共享后优先走有线，拔线后切换公网需确认", "由服务器协助建立直连", "支持离线暂存。默认不使用 HTTP 代理，VPN 或 TUN 仍可能接管连接。"][i])).join("") +
    (!s.server || s.disconnect ? '<p class="warn">未连接服务器时仅能使用局域网直连。</p>' : "") +
    field("addr", "对方的虚拟局域网 IP 和端口（可选）", d.address, 'placeholder="10.0.0.2:18443"') +
    field('alias', '本机备注', d.alias, 'maxlength="48" placeholder="留空跟随设备名称"') +
    check('keep', '离线时保留在目标列表', d.keep) +
    `<div class="actions">${btn('hide', '隐藏此设备', '', 'danger')}${btn('setTarget', d.id === s.target ? '改为自动选择' : '设为默认目标')}</div>`,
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

// Settings pages share the same command handlers and native dialogs as the tray.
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
    await copyPair(uri);
    button.textContent = '已复制';
  };
}
async function copyPair(uri) {
  try { await navigator.clipboard.writeText(uri); }
  catch {
    const input = document.createElement('input');
    input.readOnly = true;
    input.value = uri;
    input.style.position = 'fixed';
    input.style.opacity = '0';
    const previous = document.activeElement;
    (dlg.open ? dlg : document.body).append(input);
    try {
      input.select();
      if (!document.execCommand('copy')) throw Error('复制失败，请使用二维码配对');
    } finally { input.remove(); previous?.focus({preventScroll:true}); }
  }
  if (!dlg.open) toast('已复制配对链接，内含共享密钥，请勿分享');
}

let lastContent = "", polling = false, repoll = false;
function render() {
  if (page < 0) return;
  const content = [home, transfers, devices, settings][page]();
  if (lastContent === content) return;
  lastContent = content;
  const focused = document.activeElement;
  const root = $('#body'), main = $('main'), top = main.scrollTop;
  const {action, i, toggle, job} = focused?.dataset || {};
  const restore = root.contains(focused);
  root.innerHTML = content;
  if (page === 0) $('#homeLogo').replaceWith($('#brandIcon').content.cloneNode(true));
  if (restore) {
    const match = [...root.querySelectorAll('[data-action],[data-i],[data-toggle]')].find(el =>
      el.dataset.action === action && el.dataset.i === i && el.dataset.toggle === toggle && el.dataset.job === job);
    match?.focus({preventScroll:true});
  }
  main.scrollTop = top;
  moveDrop();
}
function animatePage() {
  // Only animate navigation. Regular snapshot updates keep the same container.
  const body = $('#body');
  body.classList.add('enter');
  body.onanimationend = () => body.classList.remove('enter');
}
function selectTab(i) {
  $('main').scrollTop = 0;
  tab = i;
  detail = "";
  selected.clear();
  if (i === 1 || i === 2) lastTab = tab;
  if (i === 3) return loadPending();
  render();
}
function show(i, requestedTab) {
  subpage = '';
  settingsTop = 0;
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
    "",
    btn("clear", "清除历史", "trash", "danger"),
    tool("refresh", "刷新设备", "refresh") + btn("pair", "扫码配对", "pair", "secondary"),
    "",
  ];
  section.classList.toggle('dashboard', i === 0);
  const header = i === 0 ? '' : `<header><h1>${['首页','传输记录','设备管理','设置'][i]}</h1><div class="actions">${actions[i]}</div></header>`;
  section.innerHTML = header + '<div id="body"></div>';
  lastContent = "";
  animatePage();
  if (page === 1) return selectTab(requestedTab ?? (groups().length || s.tasks?.some(needsAction) ? 0 : lastTab));
  render();
  if (page === 3) call("system").then((v) => { system = v || {}; render(); });
}
async function poll() {
  if (polling) { repoll = true; return; }
  polling = true;
  try {
    const snapshot = await call("snapshot", { state: page === 2 ? "devices" : "" });
    const historyChanged = version !== snapshot.version;
    if (historyChanged) {
      const h = await call("history");
      records = h.list || [];
      version = h.version;
    }
    s = snapshot;
    appearance();
    $(".count").textContent = s.tasks?.some(needsAction) ? "!" : groups().length || "";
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
  if (box.hasAttribute('aria-busy')) { box.checked = !flag; return; }
  box.setAttribute('aria-busy', 'true');
  try {
    await call("toggle", { id: toggle, flag });
    if (toggle === "autostart" || toggle === "sendTo") system[toggle] = flag;
    await poll();
  } catch (error) {
    box.checked = !flag;
    report(error);
  } finally { box.removeAttribute('aria-busy'); }
};
async function action(a, job) {
  if (job && ["retry", "dismiss", "allowWAN", "denyWAN"].includes(a)) {
    const apply = () => call("resolve", { id: job, state: a });
    if (a === "dismiss") return modal("移除失败任务？", "<p>将放弃此次重试并清理未完成的缓存，原文件和已完成的收件保留。</p>", "移除", apply, true);
    await apply();
    return poll();
  }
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
  if (a.startsWith('peer')) {
    await call('default', { id: s.devices[+a.slice(4)].id });
    return poll();
  }
  if (a.startsWith("device")) return editDevice(s.devices[+a.slice(6)]);
  if (a === "pair") return pair();
  if (a === "keys") return shortcuts();
  if (a === "limits") return limits();
  if (a === 'readVps') return readVps();
  if (a === 'saveVps') return saveVps();
  if (a === 'saveNetwork') return saveNetwork();
  if (a === 'saveThreads') return saveThreads();
  if (a === 'network' && subpage === 'connection') {
    dlg.close();
    $('#endpoint').focus();
    return;
  }
  if (a === "network" || a === "local") return config(a === "network");
  if (a.startsWith('pref-')) return openSettings(a.slice(5));
  if (a.startsWith('theme-') || a.startsWith('accent-')) return changeAppearance(a);
  if (a === 'copyPair') return copyPair(await call('pairURI'));
  if (a === "reveal" || a === "generate") {
    const input = dlg.open ? $('dialog #token') : $('#secret');
    if (a === "generate") {
      const bytes = crypto.getRandomValues(new Uint8Array(24));
      input.value = btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_");
      input.dataset.edited = "1";
      input.type = "text";
    } else {
      if (!input.value && !input.dataset.edited) input.value = await call("token");
      input.type = input.type === "password" ? "text" : "password";
    }
    if (input.isConnected) input.closest('dialog,#editor').querySelector('[data-action="reveal"]').innerHTML = svg('eye') + (input.type === 'password' ? '显示密钥' : '隐藏密钥');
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
document.onkeydown = e => {
  if (dlg.open || e.isComposing || e.defaultPrevented) return;
  if (e.key === 'Escape' || (e.altKey && e.key === 'ArrowLeft')) {
    if (page === 3 && subpage) openSettings('');
    else if (page === 1 && detail) action('back');
    else return;
    e.preventDefault();
  }
  if (e.target.closest('.tabs') && ['ArrowLeft','ArrowRight','Home','End'].includes(e.key)) {
    e.preventDefault();
    const items = [...e.target.closest('.tabs').querySelectorAll('button')];
    const next = e.key === 'Home' ? 0 : e.key === 'End' ? items.length - 1 :
      (items.indexOf(e.target) + (e.key === 'ArrowLeft' ? -1 : 1) + items.length) % items.length;
    items[next].focus();
    items[next].click();
  }
};
document.onclick = async (e) => {
  const button = e.target.closest("[data-action]");
  if (!button || button.onclick || button.disabled || button.hasAttribute('aria-busy')) return;
  // Keep keyboard focus while the native bridge is busy.
  button.setAttribute('aria-busy', 'true');
  try { await action(button.dataset.action, button.dataset.job); }
  catch (error) { report(error); }
  finally { button.removeAttribute('aria-busy'); }
};
poll();
setInterval(poll, 650);
