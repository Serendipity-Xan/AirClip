// Shared by WebView2 and WKWebView. Platform bridges stay in the host scripts.
const $ = (selector) => document.querySelector(selector);
const all = (selector) => [...document.querySelectorAll(selector)];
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
function fileKind(name) {
  return /\.(png|jpe?g|webp|gif|bmp|heic|svg|avif)$/i.test(name) ? 'image' :
    /\.(mp4|mkv|mov|avi|webm)$/i.test(name) ? 'movie' : /\.(txt|md|json|log)$/i.test(name) ? 'note' : 'file';
}
function recordDetails(r, fullDate = false) {
  const date = new Date(r.At);
  const clock = date.toLocaleTimeString('zh-CN', {hour:'2-digit', minute:'2-digit', hour12:false});
  const time = `<time title="${date.toLocaleString()}">${fullDate ? date.toLocaleDateString('zh-CN') + ' ' : ''}${clock}</time>`;
  const peer = `${r.Sending ? '发往' : '来自'} ${esc(r.Peer || '未知设备')}`;
  return {time, peer};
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
const nameOf = (d) => d.alias || d.name || d.id.slice(-6);
const deviceIcon = (d) => /windows|mac|linux/i.test(d?.platform) ? "computer" : "phone";
const themes = { system: '跟随系统', light: '浅色', dark: '深色' };
function settingItem(action, icon, tone, title, value, extra = '') {
  return `<button data-action="${action}" class="row">${tile(icon,tone)}<span class="grow"><span class="cut">${esc(title)}</span>
    <small class="cut" title="${esc(value)}">${esc(value)}</small></span>${extra}${svg('right')}</button>`;
}
function toggleItem(id, icon, tone, label, checked, hint) {
  return `<label class="row">${tile(icon,tone)}<span class="grow">${label}<small>${esc(hint)}</small></span>
    <input type="checkbox" class="switch" role="switch" data-toggle="${id}" ${checked == null ? 'disabled' : checked ? 'checked' : ''}></label>`;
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
function transferSummary(g) {
  const t = g[0], sum = (k) => g.reduce((a, b) => a + Math.max(0, b[k] || 0), 0);
  const size = sum("Size"), done = sum("Bytes"), pct = size ? Math.min(100, Math.floor(done * 100 / size)) : 0;
  const active = g.filter((x) => x.State !== "done");
  const note = active.find(x => x.Note)?.Note;
  const state = !active.length ? "已完成" : active.some(x => x.ConfirmWAN) ? "等待确认" :
    active.some((x) => x.RemotePaused) ? "对方暂停" : active.every((x) => x.State === "paused") ? "已暂停" :
    transferStatus(active, note, sum("Speed"));
  const fallback = g.find(x => x.Fallback)?.Fallback;
  return {t, size, done, pct, active, state, fallback};
}
function navigation(pages) {
  return pages.map((p, i) => `<button data-action="nav${i}" title="${p}" aria-label="${p}">
  ${svg(["home", "transfer", "devices", "gear"][i])}<span class="caption">${p}</span>${i === 1 ? '<span class="count"></span>' : ""}</button>`).join("");
}
