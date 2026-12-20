const call = (action, data = {}) => window.airclip("__KEY__", { action, ...data });
function fileIcon(item) {
  const kind = fileKind(item.Name);
  const color = routes.get(item.Route)?.[1] || 'accent';
  return `<span class="file-icon ${color}">${tile(kind, color)}<b>${svg(item.Sending ? 'upload' : 'download')}</b></span>`;
}
const dlg = $("dialog"), section = $("section");
let s = {}, page = -1, tab = 0, lastTab = 2, detail = "", liveRows = [];
// Batch controls and individual controls have independent selections.
const batchSelection = new Set(), itemSelection = new Set();
let batchOrder = [], noticeTarget = null;
const selection = () => detail ? itemSelection : batchSelection;
const displayKey = (d, prefix) => d.DisplayID ? `display:${d.DisplayID}` : `${prefix}:${d.ID}`;
const rowKey = ([t]) => detail ? `item:${t.ID}` :
  (t.Sending && Object.hasOwn(s.displayBatches || {}, t.Batch) ? `display:${s.displayBatches[t.Batch]}` : `batch:${t.Batch}`);
function leaveTransfers() {
  noticeTarget = null;
  liveRows = [];
  detail = '';
  batchOrder = [];
  batchSelection.clear();
  itemSelection.clear();
}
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
function modal(title, html, label = "", confirm = null, danger = false, dismiss = '取消') {
  submit = confirm;
  dlg.innerHTML = `<div class="bar"><h2 id="title">${title}</h2>${tool("close", "关闭", "close")}</div>
    ${html}<p id="error" role="alert" class="danger"></p>
    ${label ? `<div class="actions end">${btn("close", dismiss)}${btn("confirm", label, "", danger ? "danger" : "primary")}</div>` : ""}`;
  dlg.classList.toggle('channel-editor', !!dlg.querySelector('#opt0'));
  if (!dlg.open) dlg.showModal();
  dlg.scrollTop = 0;
  moveDrop();
}
let shortcutCloseHandled = false;
dlg.onclose = () => {
  const handled = shortcutCloseHandled;
  shortcutCloseHandled = false;
  if (dlg.open) return;
  dlg.replaceChildren();
  submit = null;
  if (!handled) stopShortcutCapture().catch(report);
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
  const selection = sendTarget();
  const sig = JSON.stringify([rect, selection]);
  if (rectSig !== sig) {
    rectSig = sig;
    call("rect", { rect, ...selection });
  }
}
$("main").onscroll = moveDrop;
new ResizeObserver(moveDrop).observe(section);
document.ondragover = document.ondrop = (e) => e.preventDefault();
const appVersion = "__VERSION__";
const pages = ["首页", "传输", "设备", "设置"];
$('nav').innerHTML = navigation(pages);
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
  if (s.serverInvalid) return "服务器地址无效";
  if (s.disconnect) return "已断开服务器";
  return s.online ? "服务器已连接" : "服务器未连接";
}
const visible = () => s.devices.filter((d) => !d.hidden);
function peerHint(d, peers) {
  const suffix = d.id.slice(-6);
  return peers.some(p => p.id !== d.id && p.id.slice(-6) === suffix) ? d.id : suffix;
}
function homePeerName(d, peers) {
  const name = nameOf(d);
  return peers.some(p => p.id !== d.id && nameOf(p) === name) ? `${name} · ${peerHint(d, peers)}` : name;
}
function target() {
  const peers = visible();
  if (s.target) return peers.find((d) => d.id === s.target);
  return peers.length === 1 && !s.confirmTarget ? peers[0] : undefined;
}
function sendTarget() {
  const peerVersion = s.devices?.find(d => d.id === s.target)?.peerVersion || 0;
  return { id: s.target || "", version: s.sendGroup, peerVersion, listVersion: s.listVersion, value: pullServer(s) };
}
// Authorization belongs exclusively to the independent native dialog.
function waitingCard(d, draft = false) {
  const key = displayKey(d, draft ? 'draft' : 'wait');
  const button = (a, label) => `<button class="small" data-action="${a}" data-job="${esc(d.ID)}">${label}</button>`;
  let reason, hint, extra = '', primary;
  if (d.Phase) {
    reason = d.Phase;
    hint = '当前不可操作，请稍候';
    primary = '';
  } else if (draft) {
    const until = new Date(d.Expires * 1000).toLocaleString('zh-CN', {month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit'});
    reason = '尚未发送';
    hint = `仅本机保留 · ${until} 到期`;
    extra = button('discardDraft','移除');
    primary = button('resumeDraft','重新核验');
  } else {
    reason = '等待确认通道';
    hint = '请在独立确认窗口中选择通道或取消发送';
    primary = '';
  }
  return `${cardStart(key, d.Summary, key)}${fileIcon({Sending:true, Name:d.Summary})}
    <div class="grow"><h3 class="cut" title="${esc(d.Summary)}">${esc(d.Summary)}</h3>
    <p class="wait-peer" title="${esc(d.Target)} · ${esc(reason)}"><span class="cut">${esc(d.Target)}</span> · ${esc(reason)}</p></div>
    ${extra}<strong class="danger">${d.Phase ? '准备中' : draft ? '未发送' : '等待中'}</strong></div>
    <div class="track"></div><div class="row sub"><span class="grow cut" title="${esc(hint)}">${esc(hint)}</span>${primary}</div></div>`;
}
function targetOptions(current, allPeers = false) {
  const peers = visible().filter((d) => allPeers || d.available);
  return `<option value="">多台设备时询问</option>` +
    (current && !peers.some((d) => d.id === current) ? `<option selected value="${esc(current)}">未发现 · ${esc(current.slice(-6))}</option>` : "") +
    peers.map((d) => `<option value="${esc(d.id)}" ${current === d.id ? "selected" : ""}>${esc(nameOf(d))} · ${esc(peerHint(d, peers))} · ${esc(d.presence)}</option>`).join("");
}
let phoneRequest = 0, lastPullTicket = 0;
function pullBlocked(d) {
  if (d.pullUnsupported === true) return '当前版本不支持拉取，请升级对方的 AirClip';
  if (!d.platform) return '平台未知，请重新探测';
  if (!/^(android|windows|macos)$/i.test(d.platform)) return '拉取能力未知，请重新探测';
  if (d.conflict) return '请先解决通道设置冲突';
  if (d.pullReason) return d.pullReason;
  if (!(d.mask & 1) && (!/^android$/i.test(d.platform) || !(d.mask & 4))) return '请先启用局域网直连';
  return '';
}
function canPullWAN(d, state) {
  return /^android$/i.test(d.platform) && d.online && !!(d.mask & 4) &&
    state.online && publicRoutes(state) && !pullBlocked(d);
}
const pullPeers = () => visible().filter(d => d.id && d.id !== s.id);
const pullDefault = peers => s.pullSource ? peers.find(d => d.id === s.pullSource) : peers.length === 1 ? peers[0] : undefined;
function pullServer(snapshot) { return publicRoutes(snapshot) ? snapshot.server : ''; }
const pullWAN = () => check('wanPull', '本次允许通过公网获取', false, '仅局域网不可用时使用在线中转，不会暂存');
async function pullTicket(data) {
  if (phoneRequest) throw Error('正在拉取剪贴板，请稍候或取消本次拉取');
  const ticket = await call('pullPhone', data);
  if (ticket <= lastPullTicket) return false;
  phoneRequest = lastPullTicket = ticket;
  return true;
}
async function readPhone(d, snapshot, state, flag = false, ticket = 0) {
  const current = s.devices.find(p => p.id === d.id);
  if (!current || current.hidden || s.id !== snapshot.id || s.disconnect !== snapshot.disconnect || s.server !== snapshot.server ||
      ['group','peerVersion','platform','mask'].some(k => d[k] !== current[k]) || (flag && !canPullWAN(current, s)))
    throw Error('来源设备或连接已变化，请重新选择');
  if (pullBlocked(current)) throw Error(pullBlocked(current));
  if (!(d.mask & 1) && !flag) throw Error(canPullWAN(d, snapshot) ? '请确认通过公网获取，或先启用局域网直连' : '请先启用局域网直连');
  if (await pullTicket({...peerCommand(d), value:pullServer(snapshot), state, listVersion:state === 'chosen' ? ticket : snapshot.listVersion, flag}))
    toast(`正在从 ${nameOf(d)} 拉取剪贴板`);
}
function pullSourceHeader(d) {
  const hint = peerHint(d, visible());
  return `<div class="row pull-source">${tile(deviceIcon(d), 'blue')}<div class="caption grow selectable"><h3 class="cut" title="${esc(nameOf(d))}">${esc(nameOf(d))}</h3><p class="cut">Android · ${hint === d.id ? '' : '…'}${esc(hint)}</p></div></div>`;
}
function useSource(d, state, relayOnly = false) {
  const snapshot = s, ticket = lastPullTicket;
  if (relayOnly) {
    if (!canPullWAN(d, snapshot)) return toast('在线中转不可用，本次未拉取');
    const confirm = () => {
      if (dlg.open && submit === confirm) return readPhone(d, snapshot, state, true, ticket);
    };
    return modal('本次通过公网获取？', `${pullSourceHeader(d)}<p>仅本次在线中转，不会暂存。手机在后台时，请在手机弹框中同意。若未显示，请解锁并打开手机 AirClip 确认。收到后将替换电脑剪贴板。</p>`, '允许本次在线中转', confirm);
  }
  if (pullBlocked(d)) return toast(pullBlocked(d));
  if ((state === 'chosen' || !(d.mask & 1)) && canPullWAN(d, snapshot)) {
    const confirm = () => {
      if (dlg.open && submit === confirm) return readPhone(d, snapshot, state, !!$('#wanPull')?.checked, ticket);
    };
    return modal('拉取剪贴板', `${pullSourceHeader(d)}<p>手机已解锁且 AirClip 在前台获得焦点时直接响应。后台请在手机弹框中同意。若未显示，请解锁并打开手机 AirClip 确认。收到后将替换电脑剪贴板。</p>${pullWAN()}`, '拉取剪贴板', confirm);
  }
  return readPhone(d, snapshot, state, false, ticket);
}
function choosePhone(manual = false) {
  const peers = pullPeers(), d = pullDefault(peers);
  if (!peers.length) return modal('拉取剪贴板', '<p>未发现其他设备，请配对或重新探测。</p>');
  if (!manual && d) return useSource(d, s.pullSource ? 'default' : 'sole');
  return pullTicket({state:manual || s.pullSource ? 'pick' : 'multi', version:s.phoneGroup, listVersion:s.listVersion, value:pullServer(s)});
}
function pickedPhone(choice) {
  const d = pullPeers().find(p => p.id === choice.ID);
  if (dlg.open || !d || d.group !== choice.Group || d.peerVersion !== choice.PeerVersion || d.platform !== choice.Platform ||
      choice.Server !== pullServer(s) || s.disconnect !== choice.Disconnect || (d.mask & (pullServer(s) ? 7 : 1)) !== choice.Mask)
    return toast('来源设备或连接已变化，请重新选择');
  return useSource(d, 'chosen', choice.RelayOnly);
}
function chooseTarget() {
  const snapshot = s;
  modal("默认发送目标", `<select aria-label="目标设备" id="target">${targetOptions(s.target, true)}</select>
    <p>仅一台设备时直接发送；多台设备未设默认时，每次发送前选择。默认设备离线且有其他在线设备时，可临时改选。</p>`, "确定", async () => {
    const id = $("#target").value;
    await call("default", { id, state:'check', value:snapshot.target || '', version: snapshot.sendGroup, peerVersion: snapshot.devices.find(d => d.id === id)?.peerVersion });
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
const needsAction = t => t.State === "failed";
// Dismissing a summary only changes its visibility, never the transfer or receipt.
let showAllReceived = false;
function receivedRows() {
  if (!Array.isArray(s.lanReceived)) return [];
  return s.lanReceived.filter(r => r && typeof r.Key === 'string' && /^[a-f0-9]{12}$/.test(r.Key) &&
    typeof r.Revision === 'string' && /^[a-f0-9]{32}$/.test(r.Revision) &&
    [r.Total, r.Saved, r.Pending].every(n => Number.isSafeInteger(n) && n >= 0) &&
    r.Saved < r.Total && r.Saved + r.Pending > 0 && r.Saved + r.Pending <= r.Total &&
    typeof r.Cancelled === 'boolean' && typeof r.Unconfirmed === 'boolean').slice(0, 20);
}
function receiveSummaries() {
  const rows = receivedRows();
  if (!rows.length) return '';
  const more = rows.length > 3 ? btn('toggleReceived', showAllReceived ? '收起' : `查看全部 ${rows.length} 批`, '', 'small') : '';
  const cards = rows.slice(0, showAllReceived ? rows.length : 3).map(r => {
    const unknown = r.Total - r.Saved - r.Pending;
    const state = r.Unconfirmed ? '取消未确认' : r.Cancelled ? '已取消' : '接收未完成';
    return `<div class="row">${tile('download', 'blue')}<div class="grow">
      <div class="actions"><h3>接收批次 · ${r.Key}</h3>${pill(state, r.Cancelled && !r.Unconfirmed ? '' : 'warn')}</div>
      <p>共 ${r.Total} 项 · 已保存 ${r.Saved} · 待确认 ${r.Pending}${unknown ? ` · 无记录 ${unknown}` : ''}</p></div>
      <button class="small" data-action="dismissReceived" data-received="${r.Key}" data-revision="${r.Revision}" aria-label="移除接收记录 ${r.Key}">移除</button></div>`;
  });
  const hint = rows.some(r => r.Total > r.Saved + r.Pending) ? '无记录不代表对方未发送。' : '';
  return heading('局域网接收记录', more) + `<p>近 7 天的未完成批次，请在发送设备核对。${hint}移除记录不影响已收文件和续传。</p>` + list(cards.join(''));
}
function lanBatches() {
  if (!s.lanBatches?.length) return '';
  return heading('局域网发送记录', '<small>待确认项不会重发</small>') + list(s.lanBatches.map(d => {
    const button = (a, label, cls = '') => `<button class="small ${cls}" data-action="${a}" data-job="${esc(d.ID)}">${label}</button>`;
    const items = d.Items.map(item => `<p class="cut" title="${esc(item)}">${esc(item)}</p>`).join('');
    return `<div class="row"><div class="grow"><h3 class="cut">${esc(d.Target)}</h3>
      ${d.Hold ? `<p>${esc(d.Hold)}</p>` : ''}
      ${d.Feedback ? `<p role="status">${esc(d.Feedback)}</p>` : ''}
      <div style="max-height:12rem;overflow:auto">${items}</div>
      <div class="actions">${button('removeLAN','移除记录')}${d.CanCheck ? button('checkLAN','核对结果') : ''}
      ${d.CanResume ? button(d.HasPartial ? 'resumeLAN' : 'continueLAN', d.HasPartial ? '继续传输' : '仅继续未发送项','primary') : ''}</div></div></div>`;
  }).join(''));
}
const hasTransferNotice = () => s.unsent?.length || s.lanBatches?.length || s.tasks?.some(needsAction);
function attention() {
  const tasks = (s.tasks || []).filter(needsAction);
  if (!tasks.length) return "";
  return heading("需要处理") + list(tasks.map(t => {
    const why = t.Note || "传输中断";
    const cmd = (a, label, cls = "") => `<button class="small ${cls}" data-action="${a}" data-job="${esc(t.ID)}" data-failure="${esc(t.FailureID)}">${label}</button>`;
    const buttons = !t.FailureID ? pill('重试中') : cmd("dismiss", "移除") + (t.Retryable ? cmd("retry", "重试", "secondary") : "");
    return `<div class="row attention"><div class="grow"><h3 class="cut">${esc(t.Name)} · ${esc(t.Peer)}</h3>
      <p class="warn">${esc(why)}</p><p>${bytes(t.Bytes)} / ${bytes(t.Size)}</p></div><div class="actions">${buttons}</div></div>`;
  }).join(""));
}
function cardStart(key, name, i) {
  const checked = selection().has(key);
  const mark = key ? ` data-select="${esc(key)}"` : '';
  return `<div class="progress${checked ? ' selected' : ''}"${mark}><div class="row">
    <input type="checkbox" aria-label="选择任务 · ${esc(name)}" data-i="${esc(i)}" data-job="${esc(key)}" ${checked ? 'checked' : ''} ${key ? '' : 'disabled'}>`;
}
// A receiver gap is controllable, but it is not a file and supplies no byte total.
const isGap = t => !t.Sending && /^gap:[0-9a-f]{32}$/i.test(t.ID) && t.Size === 0;
function progress(g, i, mini = false) {
  const {t, size, done, pct, active, state, fallback} = transferSummary(g);
  const many = !detail && !noticeTarget && t.Total > 1;
  const gap = active.find(isGap);
  const reconnect = active.find(x => x.State === 'running' && !x.RemotePaused &&
    /^(等待局域网恢复，|等待网络(或发送端)?，正在自动重试|正在重连)/.test(x.Note));
  const held = active.some(x => x.RemotePaused) || gap?.State === 'paused';
  const status = !held && reconnect ? `<strong class="danger" title="${esc(reconnect.Note)}">正在重连</strong>` :
    gap && !held ? esc(gap.Note || '等待下一项') : state;
  let percent = `${pct}%`, width = pct, volume = `${bytes(done)} / ${bytes(size)}`;
  if (gap) {
    const received = new Set(g.filter(x => x.State === 'done' && !isGap(x)).map(x => x.Index)).size;
    const total = gap.Total || t.Total;
    percent = !detail && total > received ? `${received} / ${total} 件` : '—';
    width = !detail && total > received ? Math.floor(100 * received / total) : 0;
    volume = detail ? '等待下一项' : `已接收 ${bytes(done)}`;
  }
  const start = mini ? '<div class="progress"><div class="row">' : cardStart(active.length ? rowKey(g) : '', t.Name, i);
  return `${start}
    ${fileIcon(t)}<div class="grow"><h3 class="cut" title="${esc(t.Name)}">${esc(t.Name)}${many ? ` 等 ${t.Total} 个文件` : ""}</h3>
    <p class="cut">${esc(t.Peer)} · ${esc(route(active[0]?.Route || t.Route))}</p></div>
    ${many && !mini ? btn("detail" + i, "详情", "", "small") : ""}<strong class="accent">${percent}</strong></div>
    ${fallback ? `<p class="warn">${esc(fallback)}</p>` : ""}
    <div class="track"><i style="width:${width}%"></i></div>
    <div class="row sub"><span class="grow">${volume}</span>${status}</div></div>`;
}
function record(r, mini = false) {
  const {time, peer} = recordDetails(r);
  return `<div class="row record ${mini ? '' : 'full'}">${fileIcon(r)}<div class="grow">
    <h3 class="cut selectable" title="${esc(r.Path || r.Name)}">${esc(r.Name || '未命名文件')}</h3>
    <p class="cut" title="${peer}">${peer} · ${bytes(r.Size)}</p>
    <div class="actions">${routePill(r.Route)}${time}
    ${r.TextID && !mini && !noticeTarget ? `<button class="secondary" data-action="copyHistoryText" data-job="${esc(r.TextID)}">复制全文</button><button class="danger" data-action="removeHistoryText" data-job="${esc(r.TextID)}">移除</button>` : ''}</div>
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
let probingDevices = false;
function homeConnection(d, peers) {
  const valid = ms => Number.isSafeInteger(ms) && ms >= 0;
  const lan = d?.lan && (d.mask & 1) && !d.lanChecking;
  const server = publicRoutes(s);
  let status = '状态未知', tone = 'warn', hint = serverState();
  if (!d) {
    tone = 'accent';
    status = s.target ? '状态未知' : peers.length ? '待选择' : '待配对';
  } else if (lan) {
    status = '局域网直连';
    tone = 'good';
  } else if (s.serverInvalid) status = '服务器地址无效';
  else if (s.disconnect) status = '已断开服务器';
  else if (!routeMask(d)) status = s.server ? '暂无可用通道' : '未配置服务器';
  else if (!s.server || !(d.mask & 6)) status = '仅局域网';
  else if (!s.online) {
    if (s.serverUnreachable) status = '服务器不可达';
    else if (valid(s.serverMs)) hint = '服务器可达，设备名单未连接';
  } else if (d.online) {
    status = '公网在线';
    tone = 'teal';
    if (d.mask === 4) hint = '仅公网中转';
  } else if (d.publicKnown) {
    status = '设备离线';
    if ((d.mask & 4) && !d.conflict) hint += '，可公网暂存';
  }
  const ms = lan ? d.lanMs : server && (d?.mask & 6) && !s.serverUnreachable ? s.serverMs : null;
  const title = lan ? '本机发起局域网发现到收到目标设备首次有效回复的耗时' : '本机与服务器同步传输通道设置的耗时';
  const latency = !probingDevices && valid(ms)
    ? `<span class="pill latency ${lan ? 'good' : 'blue'}" title="${title}">${ms}ms</span>` : '';
  return {tone, hint, badges: pill(status, tone) + latency};
}
function home() {
  const d = target(), peers = visible(), live = groups();
  const name = d ? homePeerName(d, peers) : s.target ? "目标暂不可用" : peers.length ? "选择目标设备" : "尚未配对设备";
  const {tone, hint:connectionHint, badges} = homeConnection(d, peers);
  const receiving = s.tasks?.some(t => !t.Sending && t.State === 'running' && !t.RemotePaused);
  const choices = peers.length > 1 ? `<div class="actions peers">${peers.slice(0, 3).map(p =>
    `<button data-action="peer${s.devices.indexOf(p)}" aria-pressed="${d === p}" title="${esc(nameOf(p))} · ${esc(p.id)}">${svg(deviceIcon(p))}<span class="cut">${esc(homePeerName(p, peers))}</span></button>`).join('')}${peers.length > 3 ? btn('target', `+${peers.length-3}`) : ''}</div>` : '';
  const card = (id, icon, color, label, hint) => {
    const content = `${tile(icon, color)}<strong>${label}</strong><small class="cut" title="${esc(hint)}">${esc(hint)}</small>`;
    return id === 'drop' ? `<div id="drop" class="quick">${content}</div>` : `<button class="quick" data-action="${id}">${content}</button>`;
  };
  const source = pullDefault(pullPeers());
  const sourceHint = source ? `${homePeerName(source, peers)}${pullBlocked(source) ? ' · ' + pullBlocked(source) : ''}` : peers.length ? '选择来源设备' : '暂无来源设备';
  const pullCard = phoneRequest ? card('cancelPhone','close','warn','取消拉取',s.phonePull?.ID === phoneRequest && s.phonePull.Progress || '正在拉取剪贴板') :
    `<div class="pull-card">${card('pullPhone','download','accent','拉取剪贴板',sourceHint)}<button class="pull-arrow" data-action="pickSource" title="临时选择拉取来源" aria-label="临时选择拉取来源">${svg('down')}</button></div>`;
  const received = records.filter((r) => !r.Sending).slice(live.length ? -3 : -4).reverse();
  const active = live.length ? heading("正在传输", btn("live", "查看全部", "", "small")) +
    list(live.slice(0, 2).map((g, i) => progress(g, i, true)).join("")) : "";
  const hint = d ? `${s.target ? '默认发送目标' : '唯一设备'} · ${connectionHint}` :
    peers.length ? '发送时选择设备，点击设备可设置默认' : '用手机打开 AirClip，扫描本机二维码';
  return `<header class="brand"><span id="homeLogo"></span><div class="grow"><h1>AirClip</h1><small class="cut" title="${esc(s.name)}">${esc(s.name)}</small></div>
      ${pill(receiving ? '正在接收' : '接收已开启', 'good', 'wifi')}</header>
    <div class="home"><div>
      <div class="connection ${tone}"><div class="row"><div class="actions grow badges">${badges}</div>${btn('refresh',probingDevices ? '探测中' : '探测','radar','tonal')}</div>
        <button class="target" data-action="${peers.length || s.target ? 'target' : 'pair'}"><span class="cut" title="${esc(name)}">${esc(name)}</span>${svg('down')}</button>
        <p>${hint}</p>${choices}
        ${d ? `<button class="routes row" data-action="device${s.devices.indexOf(d)}">${svg('route')}<span class="grow">传输通道<small class="${d.conflict ? 'warn' : ''}">${esc(routeSummary(d))}</small></span>${svg('right')}</button>` : btn(peers.length ? 'target' : 'pair', peers.length ? '选择设备' : '扫码配对', peers.length ? 'devices' : 'pair', 'primary wide')}
      </div>
      ${heading('发送文件', btn('pair', '扫码配对', 'pair', 'small'))}
      <div class="grid">${card('picker','folder','good','选择文件','支持多选文件')}${card('drop','upload','blue','拖到这里发送','从资源管理器拖入')}</div>
      ${heading('剪贴板', btn('keys','快捷键','key','small'))}
      <div class="grid">${card('push','clip','purple','发送剪贴板',s.clipboardKey || '发送当前剪贴板内容')}${pullCard}</div>
    </div><div>
      ${lanBatches()}${attention()}${active}
      ${heading('最近收到', btn('recent', '全部记录', 'right', 'small more'))}
      ${list(received.map(r => record(r, true)).join('') || empty('inbox', deferHomeHistory ? '正在读取收件记录…' : '暂无收件'))}
      <div class="row location">${btn('open','打开接收目录','folder','small')}<span class="grow cut selectable" title="${esc(s.dir)}">${esc(s.dir)}</span>${btn('directory', '更改', '', 'small')}</div>
    </div></div>`;
}

// Notification clicks never select or construct control rows. Unlike groups(),
// match direction before grouping; even an incoming copy of a batch ID must
// not appear. A missing target stays unavailable, never the most recent row.
function sendNoticeDetails(target) {
  const missing = list(empty('timer', '找不到原发送记录，通知可能已失效或记录已删除'));
  if (!Number.isSafeInteger(target.Group) || target.Group !== s.sendGroup) return missing;
  const {Batch, WaitID, DraftID, DeliveryID, History} = target;
  const valid = id => typeof id === 'string' && id.length > 0 && id.trim() === id;
  const tasks = valid(Batch) ? (s.tasks || []).filter(t => t.Sending === true && t.Batch === Batch) : [];
  const card = (title, peer, info) => `<div class="row"><div class="grow"><h3 class="cut">${esc(title)}</h3>
    <p>${esc(peer)}</p>${info.filter(Boolean).map(x => `<p>${esc(x)}</p>`).join('')}</div></div>`;
  const taskCards = () => heading('发送任务') + list(tasks.map((t,i) =>
    t.State === 'failed' || t.State === 'cancelled' ? card(t.Name, t.Peer, [t.Note || (t.State === 'failed' ? '发送失败' : '已取消')]) :
    progress([t], i, true)).join(''));
  if (tasks.some(t => t.State === 'running' || t.State === 'paused')) return taskCards();
  const delivery = valid(DeliveryID) && s.lanBatches?.find(d => d.ID === DeliveryID);
  if (delivery) return heading('局域网发送记录') + list(card(delivery.Target, delivery.Hold,
    [delivery.Feedback, ...(delivery.Items || [])]));
  if (tasks.some(t => t.State === 'failed' || t.State === 'cancelled')) return taskCards();
  if (valid(WaitID) && s.sendWait?.ID === WaitID) {
    return heading('等待确认通道') + list(card(s.sendWait.Summary, s.sendWait.Target, []));
  }
  const draft = valid(DraftID) && s.unsent?.find(d => d.ID === DraftID && d.Expires * 1000 > Date.now());
  if (draft) return heading('未发送') + list(card(draft.Summary, draft.Target, ['仅本机保留']));

  // A completed task may have disappeared from the registry. Only the same
  // outgoing batch (or the explicit catch-up set) can supply its history.
  const ids = History?.length ? History : valid(Batch) ? [Batch] : [];
  if (!Array.isArray(ids) || !ids.length || !ids.every(valid)) return missing;
  const batches = new Map(ids.map(id => [id, []]));
  for (const r of records) if (r.Sending === true) batches.get(r.Batch)?.push(r);
  const found = [...batches.values()].filter(rows => rows.length);
  if (!found.length) return missing;
  const gap = batches.size - found.length;
  return (gap ? `<p role="status">有 ${gap} 批发送记录已不可用</p>` : '') + found.map((rows, i) =>
    heading(`发送记录${batches.size > 1 ? ` · 第 ${i + 1} 批` : ''} · ${rows.length} 项`) + historyCards(rows.slice().reverse())).join('');
}

function transfers() {
  if (noticeTarget) return sendNoticeDetails(noticeTarget);
  const tabs = ["正在传输", "已发送", "已接收", "待接收"];
  const head = `<div class="row tabs" role="group" aria-label="传输状态">${tabs.map((t, i) =>
    `<button data-action="tab${i}" aria-pressed="${tab === i}" class="${tab === i ? 'active' : ''}">${t}</button>`).join('')}</div>` + (tab === 0 ? attention() : '');
  if (tab === 3) {
    const rows = pending.map((r, i) => `<div class="row">${svg("timer")}<div class="grow">
      <h3 class="cut" title="${esc(r.name)}">${esc(r.name)}</h3><p>${r.expires ? new Date(r.expires * 1000).toLocaleString() + " 到期" : "等待对方接收"}</p></div>
      ${r.inFlight ? '<span>领取中</span>' : r.expires && r.expires * 1000 <= Date.now() ? '<span>已过期</span>' : btn("revoke" + i, "撤回", "", "danger")}</div>`).join("");
    return head + heading("已发送 · 等待对方接收", btn("pending", "刷新", "refresh", "small")) +
      list(rows || empty("timer", pendingStatus || "暂无待接收的文件"));
  }
  if (tab) {
    const rows = records.filter((r) => r.Sending === (tab === 1)).reverse();
    const summary = tab === 2 ? receiveSummaries() : '';
    return head + summary + (rows.length ? historyCards(rows) : summary ? '' : list(empty('timer', '暂无' + tabs[tab] + '记录')));
  }
  const live = groups(), batch = live.find((g) => g[0].Batch === detail);
  if (detail && !batch) { detail = ""; itemSelection.clear(); }
  liveRows = batch ? batch.map((t) => [t]) : live;
  const keys = selectableKeys(), selected = selection();
  for (const key of selected) if (!keys.has(key)) selected.delete(key);
  const results = detail ? '' : lanBatches() + receiveSummaries();
  if (!keys.size) return results || hasTransferNotice() ? head + results : head + list(empty('transfer', '暂无正在传输的任务'));
  // A wait or draft can be selected, but is not a transfer control target.
  const controls = liveRows.length && (!selected.size || liveRows.some(g => selected.has(rowKey(g))))
    ? btn('pause','暂停') + btn('resume', selected.size ? '继续' : '全部继续') + btn('cancel','取消传输','','danger') : '';
  const cards = liveRows.map((g,i) => [rowKey(g), progress(g,i)]);
  if (!detail) {
    if (s.sendWait) cards.push([displayKey(s.sendWait,'wait'), waitingCard(s.sendWait)]);
    for (const d of s.sendPreparations || []) cards.push([displayKey(d,'wait'), waitingCard(d)]);
    for (const d of s.unsent || []) cards.push([displayKey(d,'draft'), waitingCard(d,true)]);
    const visibleKeys = new Set(cards.map(([key]) => key));
    batchOrder = batchOrder.filter(key => visibleKeys.has(key));
    for (const [key] of cards) if (!batchOrder.includes(key)) batchOrder.push(key);
    cards.sort((a,b) => batchOrder.indexOf(a[0]) - batchOrder.indexOf(b[0]));
  }
  return head + `<div class="bar"><div class="actions">${detail ? btn("back", "返回批次") : ""}
    ${btn('all','全选')}${selected.size ? `<span class="selection-count">已选 ${selected.size} 项</span>${btn('clearSelection','清空选择')}` : ''}
    ${controls}</div></div>` +
    list(cards.map(([,markup]) => markup).join('')) + results;
}
const activeRows = () => liveRows.filter((g) => g.some((t) => t.State !== "done"));
function selectableKeys() {
  const keys = new Set(activeRows().map(rowKey));
  if (!detail) {
    if (s.sendWait) keys.add(displayKey(s.sendWait, 'wait'));
    for (const d of s.sendPreparations || []) keys.add(displayKey(d, 'wait'));
    for (const d of s.unsent || []) keys.add(displayKey(d, 'draft'));
  }
  return keys;
}
async function control(action) {
  const selected = selection();
  const ids = activeRows().filter((g) => selected.has(rowKey(g)) || (!selected.size && action === "resume"))
    .flat().filter((t) => t.State !== "done").map((t) => t.ID);
  if (!ids.length) return toast("请先选择任务");
  const data = { state: { pause: "paused", cancel: "cancelled", resume: "running" }[action], ids, whole: !detail };
  const apply = () => call("control", data);
  if (action === "cancel") return modal("取消选中的传输？", "<p>保留发送原件和已完成文件。</p>", "取消传输", apply, true);
  await apply();
  await poll();
}
let pendingStatus = "", requestID = 0;
function resetPending() {
  requestID++;
  pending = [];
  pendingStatus = '请点击刷新查看已发出的暂存项目';
}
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
function publicRoutes(state) {
  return !!state.server && !state.serverInvalid && !state.disconnect;
}
function routeMask(d, state = s) {
  return (d.allowed ?? d.mask) & (publicRoutes(state) ? 7 : 1);
}
function routeReason(state) {
  if (!state.server) return '未配置服务器，无法开启 P2P 和公网中转';
  if (state.serverInvalid) return '服务器地址无效，请先修改地址再开启 P2P 或公网中转';
  if (state.disconnect) return '已完全断开服务器，P2P 和公网中转已停用';
  return state.online ? '' : '服务器暂未连接，公网通道暂不可用，仍可编辑偏好';
}
function routeSummary(d) {
  const mask = routeMask(d), reason = routeReason(s);
  const current = maskName(mask) || '暂无可用通道';
  const paused = !publicRoutes(s) && (d.mask & 6);
  return [current, d.conflict ? '通道设置有冲突' : '',
    paused ? reason : mask & 6 && !s.online ? '公网暂不可用' : '',
    !paused && !d.conflict ? syncText(d) : ''].filter(Boolean).join(' · ');
}
function syncText(d) {
  if (d.conflict) return "通道设置有冲突";
  if (routeMask(d) !== d.mask) return '已保留原通道偏好';
  if (d.pending) return "本机已生效 · 对方连接后自动同步";
  if (!d.source) return "本机生效";
  const source = s.devices.find((peer) => peer.id === d.source);
  return d.source === s.id ? "本机已生效 · 由本机修改" : `同步自 ${source ? nameOf(source) : "设备"} · ${d.source.slice(-6)}`;
}
function managedCandidates(rows, restore) {
  return list(rows.map(d => `<div class="row">${tile(deviceIcon(d), 'sub')}
    <div class="grow"><h3 class="cut">${esc(nameOf(d))}</h3>
    <small class="cut selectable" title="${esc(d.id)}">${esc(d.platform || '设备')} · ${esc(d.id)}</small>
    <small>${esc(d.presence || '离线 · 时间未知')}</small></div>
    <button class="small" data-action="${restore ? 'restoreDevice' : 'addDevice'}" data-job="${esc(d.id)}">${restore ? '恢复' : '添加'}</button></div>`).join(''));
}
function confirmAddition(action, id, original) {
  const restore = action === 'restoreDevice';
  const d = (restore ? s.removedDevices : s.otherDevices)?.find(p => p.id === id);
  if (!d || original && (d.group !== original.group || d.peerVersion !== original.peerVersion)) throw Error('设备列表已变化，请重新选择');
  const label = restore ? '恢复设备' : '添加设备';
  modal(label, `<p class="selectable">${esc(nameOf(d))} · ${esc(d.platform || '设备')} · ${esc(d.id)}</p>
    <p>仅在本机显示，离线时仍保留在设备列表。${restore ? '不会恢复旧备注和默认设置。' : ''}</p>`,
    label, () => call(action, peerCommand(d)));
}
function devices() {
  const row = (d, i) => `<div class="row managed-peer"><button class="row grow" data-action="device${i}">${tile(deviceIcon(d), d.hidden ? 'sub' : d.lan ? 'good' : 'blue')}
    <span class="grow"><span class="cut">${d.number ? d.number + ' · ' : ''}${esc(nameOf(d))} · ${esc(peerHint(d, s.devices))}${d.id === s.target ? ' <small class="accent">默认发送</small>' : ""}${d.id === s.pullSource ? ' <small class="accent">默认拉取</small>' : ''}</span>
    <small class="cut ${d.conflict ? "warn" : ""}">${esc(d.hidden ? "已隐藏" : routeSummary(d))}</small>
    ${!d.lan && !d.online ? `<small>${esc(d.presence || '离线 · 时间未知')}</small>` : ''}</span>
    ${pill(d.lan || d.online ? d.presence : '离线', d.lan ? 'good' : d.online ? 'blue' : 'sub')}</button>
    <button class="bare" data-action="options${i}" title="更多操作" aria-label="${esc(nameOf(d))} 的更多操作">⋯</button></div>`;
  const rows = (hidden) => s.devices.map((d, i) => !!d.hidden === hidden ? row(d, i) : "").join("");
  const hidden = rows(true);
  return heading("本机") + list(`<div class="row">${tile("computer")} <div class="grow"><h3 class="cut">${esc(s.name)}</h3>
    <p class="cut selectable">${esc(s.id)}</p></div><span class="value">${serverState()}</span></div>`) +
    heading("已添加设备", btn("target", "默认发送目标", "", "small")) + list(rows(false) || empty("pair", "请用手机扫码配对，或从其他设备中添加")) +
    (s.otherDevices?.length ? heading('其他设备') + managedCandidates(s.otherDevices, false) : '') +
    (hidden ? heading("已隐藏") + list(hidden) : "") +
    (s.canRepair ? heading('已移除的设备', btn('repair', '重新配对')) + managedCandidates(s.removedDevices || [], true) : '');
}
const peerCommand = d => ({ id: d.id, version: d.group, peerVersion: d.peerVersion });
function deviceOptions(d) {
  modal(esc(nameOf(d)), `<p class="selectable">${esc(d.platform)} · ${esc(d.id)}</p>
    <div class="actions">${btn('hide',d.hidden ? '恢复显示' : '隐藏')}${btn('forget','移除设备','','danger')}</div>`);
  bindDeviceActions(d);
}
function bindDeviceActions(d) {
  const peer = peerCommand(d);
  const hide = dlg.querySelector('[data-action="hide"]');
  if (hide) hide.onclick = () => d.hidden ? editDevice(d) : modal('隐藏此设备？', '<p>隐藏后无法向此设备发送。隐藏默认目标后，下次发送需重新选设备。可在设备页恢复显示。</p>', '隐藏', () => call('hide', { ...peer, flag: true }), true);
  dlg.querySelector('[data-action="forget"]').onclick = () => modal('移除设备？',
    `<p class="selectable">${esc(nameOf(d))} · ${esc(d.platform)} · ${esc(d.id)}</p>
     <p>仅移除本机记录，清除备注和默认身份，后续设备编号将自动补位。不退出设备组，不删除已收文件。</p>
     <p>设备再次上线也不会自动恢复。可在「已移除的设备」中恢复，或在同一局域网重新配对。</p>`,
    '移除设备', () => call('removeDevice', peer), true);
}
async function repairDevice() {
  const version = s.sendGroup;
  const peers = await call('findRemoved', { version });
  if (dlg.open || page !== 2 || version !== s.sendGroup) return;
  modal('重新配对', `<p>选择同一局域网中要重新添加的设备。设备将排到末尾，不恢复旧备注或默认目标。</p>
    <select id="repairPeer" aria-label="选择重新配对的设备"><option disabled selected value="">请选择设备</option>
    ${peers.map((d,i) => `<option value="${i}">${esc(d.name)} · ${esc(d.platform)} · ${esc(d.id)}</option>`).join('')}</select>`,
    '重新配对', async () => {
      const d = peers[$('#repairPeer').value];
      if (!d) throw Error('请选择要重新添加的设备');
      await call('repairDevice', { version, id:d.id, peerVersion:d.peerVersion, value:d.fingerprint });
    });
}
function editDevice(d) {
  const id = d.id, snapshot = s, initial = routeMask(d, snapshot);
  const info = `<p class="selectable">${esc(d.name)} · ${esc(d.platform || "设备")} · ${esc(id)}</p>`;
  if (d.hidden) {
    modal('恢复显示此设备？', info + btn('forget','移除设备','','danger'), '恢复显示', () => call('hide', { ...peerCommand(d), flag:false }));
    return bindDeviceActions(d);
  }
  let explicitPreset = false;
  const stale = () => {
    const current = s.devices.find(v => v.id === id);
    return !current || snapshot.server !== s.server || snapshot.disconnect !== s.disconnect ||
      ['group','peerVersion','routeRevision','mask','conflict','hidden','alias','address','keep'].some(k => current[k] !== d[k]);
  };
  const selected = () => channels.reduce((v, _, i) => v | (+$('#opt' + i).checked << i), 0);
  const changed = () => explicitPreset || selected() !== initial;
  const canSelect = mask => mask > 0 && mask <= 7 && (publicRoutes(s) || mask === 1);
  const save = async () => {
    if (stale()) throw Error('设备或通道状态已变化，请关闭后重新打开。');
    const sync = changed(), mask = sync ? selected() : 0;
    if (sync && !mask) throw Error('请至少保留一个通道');
    if (sync && !canSelect(mask)) throw Error(routeReason(s) || '无效通道');
    await call('device', { ...peerCommand(d), state: sync ? 'sync' : 'local', mask, value: d.routeRevision,
      alias: $('#alias').value.trim(), address: $('#addr').value.trim(), flag: !!d.keep });
    toast(sync ? '已保存通道设置，当前批次沿用原通道' : '本机资料已保存，通道设置未变');
  };
  const blocked = pullBlocked(d);
  const isSource = id === snapshot.pullSource;
  const pull = id && id !== snapshot.id ? `<div class="actions"><button data-action="pullDevice" ${blocked ? 'disabled' : ''}>拉取剪贴板</button>
    <button data-action="setSource" ${blocked && !isSource ? 'disabled' : ''}>${isSource ? '取消默认拉取来源' : '设为默认拉取来源'}</button></div>
    <small>${esc(blocked || '仅使用已保存的通道设置，可能替换本机剪贴板')}</small>${canPullWAN(d,snapshot) ? pullWAN() : ''}` : '';
  modal(esc(nameOf(d)), info + pull + '<p>保存后本机立即生效，已开始的批次继续使用原通道。</p>' +
    `<div class="bar"><h3>双向传输通道</h3><small id="sync" class="${d.conflict ? "warn" : "accent"}">${esc(syncText(d))}</small></div>` +
    (d.conflict ? `<p>本机偏好为${maskName(d.mask)}，对方偏好为${maskName(d.conflict)}。请选择一方或修改通道后同步。仅保存资料会保留冲突。</p>
      <div class="actions">${btn("useLocal", "采用本机设置")}${btn("useRemote", "采用对方设置")}</div>` : "") +
    channels.map((v, i) => check("opt" + i, v, initial & (1 << i), ["两台设备在同一局域网时直接传输，无需中转服务器", "由服务器协助建立直连", "支持离线暂存。默认不使用 HTTP 代理，VPN 或 TUN 仍可能接管连接。"][i])).join("") +
    `<p id="routeStatus" role="status" class="warn"></p>` +
    (!publicRoutes(s) ? `<div class="actions">${btn('network', s.serverInvalid ? '修改服务器地址' : s.server ? '连接设置' : '配置服务器')}
      ${initial !== d.mask ? btn('useLAN','改为仅局域网') : ''}</div>` : '') +
    field("addr", "对方的虚拟局域网 IP 和端口（可选）", d.address, 'placeholder="10.0.0.2:18443"') +
    field('alias', '本机备注', d.alias, 'maxlength="48" placeholder="留空跟随设备名称"') +
    '<small>设备离线时仍保留在列表中。</small>' +
    `<div class="actions">${btn('hide', '隐藏此设备')}${btn('setTarget', d.id === s.target ? '取消默认目标' : '设为默认目标')}${btn('forget','移除设备','','danger')}</div>`,
    '保存本机资料', save);
  const status = $('#routeStatus');
  const confirm = dlg.querySelector('[data-action="confirm"]');
  const label = () => { confirm.textContent = changed() ? '保存并同步通道' : '保存本机资料'; };
  channels.forEach((_, i) => {
    const box = $('#opt' + i);
    box.disabled = i > 0 && !publicRoutes(s);
    box.onchange = () => { explicitPreset = false; label(); };
  });
  for (const [action, mask] of [['useLocal', d.mask], ['useRemote', d.conflict], ['useLAN', 1]]) {
    const button = dlg.querySelector(`[data-action="${action}"]`);
    if (!button) continue;
    button.disabled = !canSelect(mask);
    button.onclick = () => {
      if (stale() || !canSelect(mask)) return;
      channels.forEach((_, i) => $('#opt' + i).checked = !!(mask & (1 << i)));
      explicitPreset = true;
      label();
    };
  }
  status.refresh = () => {
    if (stale()) {
      status.textContent = '设备、服务器或通道已变化，请关闭后重新打开。';
      for (const el of dlg.querySelectorAll('input, button:not([data-action="close"])')) el.disabled = true;
      return;
    }
    status.textContent = [routeReason(s), initial !== d.mask ? `已保留偏好「${maskName(d.mask)}」，恢复连接后生效` : ''].filter(Boolean).join('。');
  };
  status.refresh();
  bindDeviceActions(d);
  if (pull && !blocked) dlg.querySelector('[data-action="pullDevice"]').onclick = async () => {
    if (!dlg.open || submit !== save) return;
    await readPhone(d, snapshot, 'device', !!(canPullWAN(d, snapshot) && $('#wanPull')?.checked));
    if (dlg.open && submit === save) dlg.close();
    await poll();
  };
  if (pull) dlg.querySelector('[data-action="setSource"]').onclick = async () => {
    if (!dlg.open || submit !== save) return;
    await call('defaultPull', {...peerCommand(d), flag:!isSource, value:snapshot.pullSource || ''});
    if (dlg.open && submit === save) dlg.close();
    await poll();
  };
  $('[data-action="setTarget"]').onclick = async () => {
    const current = s.devices.find(v => v.id === id);
    if (!current || current.group !== d.group || current.peerVersion !== d.peerVersion || snapshot.target !== s.target)
      throw Error('设备已变化，请关闭后重新选择');
    await call("default", {...(id === s.target ? { id:'', version:d.group } : peerCommand(d)), state:'check', value:snapshot.target || ''});
    dlg.close(); await poll();
  };
}

// Settings pages share the same command handlers and native dialogs as the tray.
function chooseDefaultSource() {
  const peers = pullPeers(), original = s.pullSource || '';
  const choices = peers.map(d => {
    const reason = pullBlocked(d);
    return `<option value="${esc(d.id)}" ${d.id === original ? 'selected' : ''} ${reason ? 'disabled' : ''}>${esc(homePeerName(d, peers))}${reason ? ' · ' + esc(reason) : ''}</option>`;
  });
  modal('默认拉取来源', `<select id="source" aria-label="来源设备"><option value="">多台设备时询问</option>${choices.join('')}</select>
    <p>只有一台设备时自动选择。此设置不会更改默认发送目标或立即读取剪贴板。</p>`, '确定', () => {
    const id = $('#source').value;
    if (id === original) return;
    const d = peers.find(p => p.id === (id || original));
    if (!d || (s.pullSource || '') !== original || (id && pullBlocked(d))) throw Error('来源设备已变化，请重新选择');
    return call('defaultPull', {...peerCommand(d), flag:!!id, value:original});
  });
}
function openNetwork() {
  if (dlg.open) dlg.close();
  if (page !== 3) show(3);
  if (subpage !== 'network') openSettings('network');
  $('#endpoint').focus();
}
// Keep native shortcuts suspended throughout the editor, including focus changes.
let captureQueue = Promise.resolve(), captureActive = false, captureOpening = false, captureGeneration = 0, captureTimer = null, captureDeadline = 0, captureSaved = false, captureSaving = false;
function queueCapture(flag) {
  const operation = captureQueue.catch(() => {}).then(async () => {
    if (captureActive === flag) return;
    await call('shortcutCapture', {flag});
    captureActive = flag;
  });
  captureQueue = operation;
  return operation;
}
function stopShortcutCapture() {
  captureGeneration++;
  clearTimeout(captureTimer);
  captureTimer = null;
  captureDeadline = 0;
  return queueCapture(false);
}
async function beginShortcutCapture() {
  if (captureOpening) return false;
  captureOpening = true;
  const generation = captureGeneration;
  try {
    await queueCapture(true);
    if (generation !== captureGeneration) return false;
    captureSaved = false;
    return true;
  }
  finally { captureOpening = false; }
}
function expireShortcutCapture() {
  if (!captureDeadline) return;
  captureDeadline = 0;
  if (dlg.open) dlg.close();
  stopShortcutCapture().catch(report);
  report(Error('快捷键编辑已超时，请重新打开设置'));
}
function armShortcutCapture() {
  clearTimeout(captureTimer);
  captureDeadline = Date.now() + 20000;
  captureTimer = setTimeout(expireShortcutCapture, 20000);
}
function shortcutCaptureReady() {
  if (!captureActive || !captureDeadline) return false;
  if (Date.now() < captureDeadline) return true;
  expireShortcutCapture();
  return false;
}
async function saveShortcutCapture(action, data) {
  if (captureSaving) throw Error('正在保存快捷键设置');
  if (!captureSaved && !shortcutCaptureReady()) throw Error('快捷键编辑已结束，请重新打开设置');
  captureSaving = true;
  shortcutCloseHandled = true;
  const inputs = all('dialog input');
  for (const input of inputs) input.disabled = true;
  clearTimeout(captureTimer);
  captureDeadline = 0;
  try {
    if (!captureSaved) {
      // A close while saving queues restoration after the pending save.
      const operation = captureQueue.catch(() => {}).then(() => call(action, data));
      captureQueue = operation;
      try { await operation; }
      catch (error) {
        if (dlg.open) {
          shortcutCloseHandled = false;
          armShortcutCapture();
          for (const input of inputs) input.disabled = false;
        } else {
          await stopShortcutCapture().catch(report);
        }
        throw error;
      }
      captureSaved = true;
    }
    if (dlg.open) dlg.close();
    try { await stopShortcutCapture(); }
    catch (error) { toast(`设置已保存，快捷键恢复失败：${error.message || error}。请重新打开并关闭快捷键设置以重试。`); }
  } finally { captureSaving = false; }
}
function shortcutFromEvent(e) {
  if (e.metaKey || e.isComposing || e.repeat) return '';
  const code = e.code || '';
  let key = /^(Key[A-Z]|Digit[0-9])$/.test(code) ? code.replace(/^(Key|Digit)/, '') :
    /^Arrow(Left|Right|Up|Down)$/.test(code) ? code.slice(5) : code;
  if (!/^(?:[A-Z0-9]|F(?:[1-9]|1[0-2])|Left|Right|Up|Down|Space|Home|End|PageUp|PageDown|Numpad[0-9]|NumpadAdd|NumpadSubtract|NumpadMultiply|NumpadDivide|NumpadDecimal|Backquote|Minus|Equal|BracketLeft|BracketRight|Backslash|Semicolon|Quote|Comma|Period|Slash)$/.test(key)) return '';
  const fn = /^F(?:[1-9]|1[0-2])$/.test(key);
  const navigation = /^(Left|Right|Up|Down|Home|End|PageUp|PageDown)$/.test(key);
  if (!fn && !e.ctrlKey && !e.altKey && !(e.shiftKey && navigation)) return '';
  if (e.ctrlKey && !e.shiftKey && !e.altKey && /^[CVXAZ]$/.test(key)) return '';
  return [e.ctrlKey && 'Ctrl', e.shiftKey && 'Shift', e.altKey && 'Alt', key].filter(Boolean).join('+');
}
async function shortcuts() {
  if (!await beginShortcutCapture()) return;
  const initial = {files:s.filesKey || '', clipboard:s.clipboardKey || '', pull:s.pullKey || '', global:!!s.hotkeysGlobal};
  modal('键盘快捷键', '<p>点击输入框录制，退格或 Delete 清除。组合键录制后需点击保存；Tab 或 Escape 取消录制。</p>' +
    field('filesKey','发送选中的文件',initial.files,'readonly placeholder="未启用"') +
    field('clipboardKey','发送剪贴板',initial.clipboard,'readonly placeholder="未启用"') +
    field('pullKey','拉取剪贴板',initial.pull,'readonly placeholder="未启用"') +
    check('hotkeysGlobal','启用全局快捷键',initial.global,'全局快捷键可能与其他应用冲突，也可能在其他窗口触发发送或拉取。') +
    check('shortcutConflictConfirm','我了解快捷键可能与资源管理器或其他应用冲突',false,'更改快捷键时请确认，冲突可能影响其他操作。') +
    check('shortcutConfirm','我了解全局快捷键可能在其他窗口触发操作',false,'启用全局快捷键或修改已启用的全局快捷键时必须确认。'), '保存', async () => {
      const values = {files:$('#filesKey').value, clipboard:$('#clipboardKey').value, pull:$('#pullKey').value, global:$('#hotkeysGlobal').checked};
      const changed = ['files','clipboard','pull'].some(key => values[key] !== initial[key]);
      if (changed && !$('#shortcutConflictConfirm').checked) throw Error('请确认快捷键可能与其他应用冲突');
      const needsConfirmation = values.global && (!initial.global || changed);
      if (needsConfirmation && !$('#shortcutConfirm').checked) throw Error('请确认全局快捷键的提示');
      values.confirmed = needsConfirmation && $('#shortcutConfirm').checked;
      await saveShortcutCapture('shortcutSettings', {value:JSON.stringify(values)});
    });
  armShortcutCapture();
  for (const input of [$('#filesKey'), $('#clipboardKey'), $('#pullKey')]) {
    input.onkeydown = e => {
      if (e.code === 'Tab' || e.code === 'Escape') return;
      e.preventDefault();
      e.stopPropagation();
      if (!shortcutCaptureReady() || e.repeat || e.isComposing) return;
      const clear = (e.code === 'Backspace' || e.code === 'Delete') && !e.ctrlKey && !e.altKey && !e.shiftKey && !e.metaKey;
      const value = clear ? '' : shortcutFromEvent(e);
      if (!clear && !value) return;
      input.value = value;
    };
  }
}
async function dragSettings() {
  if (!await beginShortcutCapture()) return;
  modal('拖拽快捷键', '<p>按住修饰键并点击鼠标左键或右键，退格或 Delete 清除。</p>' +
    field('dragKey','拖文件打开投递浮窗',s.dragKey,'readonly placeholder="例如 Ctrl+Shift+MouseLeft"') +
    check('dragEnabled','启用拖拽快捷键',s.dragEnabled), '保存', async () => {
      await saveShortcutCapture('dragSettings', {value:$('#dragKey').value, flag:$('#dragEnabled').checked});
    });
  armShortcutCapture();
  const input = $('#dragKey');
  function finish(value, enabled) {
    input.value = value;
    $('#dragEnabled').checked = enabled;
  }
  input.onkeydown = e => {
    if (['Tab','Escape'].includes(e.code)) return;
    e.preventDefault();
    e.stopPropagation();
    if (shortcutCaptureReady() && !e.repeat && !e.ctrlKey && !e.altKey && !e.shiftKey && !e.metaKey && ['Backspace','Delete'].includes(e.code)) finish('', false);
  };
  input.oncontextmenu = e => e.preventDefault();
  input.onmousedown = e => {
    const mods = [e.ctrlKey && 'Ctrl', e.shiftKey && 'Shift', e.altKey && 'Alt'].filter(Boolean);
    if (shortcutCaptureReady() && !e.metaKey && mods.length && [0,2].includes(e.button)) {
      e.preventDefault();
      finish([...mods, e.button === 0 ? 'MouseLeft' : 'MouseRight'].join('+'), true);
    }
  };
}

const numeric = (id, label, value, min, max) => `<div>${field(id, label, value, `required type="number" min="${min}" ${max ? `max="${max}"` : ""}`)}</div>`;
const retentionHint = '到期自动清理临时缓存、收发记录、文字记录及正文和已失败任务，保留已接收文件和发送原件。容量上限仅限制缓存，公网暂存时间单独设置。';
function limits() {
  modal('缓存与历史', `<div class="fields">
    ${numeric('cacheDays','缓存与传输记录保留天数',s.cacheDays,1,365)}${numeric('cacheMB','缓存上限（MiB）',s.cacheMB,64,102400)}</div>
    <p>${retentionHint}</p><p>可设置 1–365 天。缩短期限会自动清理已过期的内容。</p>`, '保存', () => {
    const cacheDays = $('#cacheDays').valueAsNumber, cacheMB = $('#cacheMB').valueAsNumber;
    return call('limits', {state:'storage', value:JSON.stringify({cacheDays, cacheMB})});
  });
}
async function pair() {
  const snapshot = s;
  const {png, uri} = await call('pairInfo', {version:snapshot.sendGroup});
  if (snapshot.sendGroup !== s.sendGroup) throw Error('设备组已变化，请重新打开配对码');
  const removed = snapshot.removedDevices || [];
  const params = new URL(uri).searchParams, lan = params.get("lan"), url = params.get("url");
  modal("用手机 AirClip 扫码配对", `<p>二维码和配对链接包含共享密钥，请勿分享。</p>
    ${!lan && !url ? '<p class="warn">未检测到局域网 IP，请连接局域网或配置服务器。</p>' : ""}
    <img src="data:image/png;base64,${esc(png)}" alt="配对二维码">
    <div class="actions">${btn("copy", "复制配对链接", "clip", "secondary")}${btn("network", "服务器与密钥")}</div>
    ${removed.length ? `<details><summary>扫码后恢复已移除的手机</summary>
      <p>请核对手机上的完整设备 ID，选择刚扫码的手机。</p>
      <select id="pairedPhone" aria-label="刚扫码的手机"><option value="" disabled selected>选择手机</option>
      ${removed.map((d, i) => `<option value="${i}">${esc(nameOf(d))} · ${esc(d.id)}</option>`).join('')}</select>
      ${btn('restoreScanned', '恢复显示')}</details>` : ''}
    <details><summary>查看配对信息</summary><p class="copy">${esc(s.name)} · ${esc(s.id)}<br>服务器　${esc(url || "纯局域网")}<br>局域网　${esc(lan || "未检测到地址")}<br>TLS 指纹　${esc(params.get("fp"))}</p></details>`);
  if (removed.length) $('[data-action="restoreScanned"]').onclick = e => {
    e.stopPropagation();
    const d = removed[$('#pairedPhone').value];
    if (!d) return report('请选择刚扫码的手机');
    confirmAddition('restoreDevice', d.id, d);
  };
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

let lastContent = "", polling = false, repoll = false, deferHomeHistory = false;
function render() {
  if (page < 0) return;
  const content = [home, transfers, devices, settings][page]();
  if (lastContent === content) return;
  lastContent = content;
  const focused = document.activeElement;
  const root = $('#body'), main = $('main'), top = main.scrollTop;
  const {action, i, toggle, job, received, revision} = focused?.dataset || {};
  const restore = root.contains(focused);
  root.innerHTML = content;
  if (page === 0) $('#homeLogo').replaceWith($('#brandIcon').content.cloneNode(true));
  if (restore) {
    const match = [...root.querySelectorAll('[data-action],[data-i],[data-toggle]')].find(el =>
      el.dataset.action === action && el.dataset.received === received && el.dataset.revision === revision &&
      (i != null && job ? el.dataset.i != null : el.dataset.i === i) && el.dataset.toggle === toggle && el.dataset.job === job);
    match?.focus({preventScroll:true});
  }
  main.scrollTop = top;
  moveDrop();
  const rootElement = document.documentElement;
  if (rootElement.dataset?.startup === 'native') {
    delete rootElement.dataset.startup;
    afterStartupPaint(async () => {
      await call('firstFrame');
      if (deferHomeHistory) {
        deferHomeHistory = false;
        await poll();
      }
    });
  }
}
function afterStartupPaint(reveal) {
  // A task after rAF can run before Chromium has presented any content.
  // Use the paint signal when available. Never block on missing telemetry.
  requestAnimationFrame(() => setTimeout(() => {
    const paints = window.performance?.getEntriesByName?.('first-contentful-paint', 'paint');
    const Observer = window.PerformanceObserver;
    if (paints?.length !== 0 || !Observer?.supportedEntryTypes?.includes('paint')) return reveal();
    let observer, pending = true;
    function ready() {
      if (!pending) return;
      pending = false;
      observer?.disconnect();
      return reveal();
    }
    try {
      observer = new Observer(list => {
        if (list.getEntriesByName('first-contentful-paint').length) ready();
      });
      observer.observe({type:'paint', buffered:true});
    } catch {
      return ready();
    }
    requestAnimationFrame(ready);
  }, 0));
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
  leaveTransfers();
  if (i === 1 || i === 2) lastTab = tab;
  if (i === 3) resetPending();
  render();
}
function show(i, requestedTab, target = null) {
  if (subpage === 'dropPosition') leaveDropPosition()?.catch(report);
  subpage = '';
  settingsTop = 0;
  page = i;
  leaveTransfers();
  noticeTarget = target;
  $("main").scrollTop = 0;
  all("nav button").forEach((b, j) => {
    b.classList.toggle("active", j === page);
    if (j === page) b.setAttribute("aria-current", "page");
    else b.removeAttribute("aria-current");
  });
  const actions = [
    "",
    noticeTarget ? btn('live', '查看全部传输', 'back') : btn("clear", "清除历史", "trash", "danger"),
    tool("refresh", "刷新设备", "refresh") + btn("pair", "扫码配对", "pair", "secondary"),
    "",
  ];
  section.classList.toggle('dashboard', i === 0);
  const header = i === 0 ? '' : `<header><h1>${['首页','传输记录','设备管理','设置'][i]}</h1><div class="actions">${actions[i]}</div></header>`;
  section.innerHTML = header + '<div id="body"></div>';
  lastContent = "";
  if (document.documentElement.dataset?.startup !== 'native') animatePage();
  if (noticeTarget) {
    tab = 0;
    return render();
  }
  if (page === 1) return selectTab(requestedTab ?? (groups().length || s.sendWait || s.sendPreparations?.length || hasTransferNotice() ? 0 : lastTab));
  render();
  if (page === 3) call("system").then((v) => { system = v || {}; render(); });
}
async function poll() {
  if (polling) { repoll = true; return; }
  polling = true;
  try {
    const snapshot = await call("snapshot");
    if (snapshot.historyWarning && snapshot.historyWarning !== s.historyWarning) toast(snapshot.historyWarning);
    // Live transfers need only this snapshot. Don't wait for history preview
    // decryption on a taskbar click. Notice filters still need their records.
    if (page === -1 && document.documentElement?.dataset?.startup === 'native' &&
        (!snapshot.page || snapshot.page === 'home' || snapshot.page === 'live')) deferHomeHistory = true;
    if (snapshot.page && typeof snapshot.page === 'object') deferHomeHistory = false;
    const historyChanged = snapshot.page !== 'live' && !deferHomeHistory && version !== snapshot.version;
    if (historyChanged) {
      const h = await call("history");
      records = h.list || [];
      version = h.version;
    }
    const changed = snapshot.server !== s.server || snapshot.disconnect !== s.disconnect || snapshot.sendGroup !== s.sendGroup;
    if (changed) {
      resetPending();
      showAllReceived = false;
      if (noticeTarget) noticeTarget = {};
    }
    const receiptsChanged = tab === 2 && JSON.stringify(snapshot.lanReceived) !== JSON.stringify(s.lanReceived);
    const selectionChanged = snapshot.target !== s.target || snapshot.listVersion !== s.listVersion || changed;
    s = snapshot;
    if (dlg.open) $('#routeStatus')?.refresh?.();
    if (selectionChanged) moveDrop();
    if (phoneRequest && s.phonePull?.ID === phoneRequest && (s.phonePull.Message || s.phonePull.Choice)) {
      phoneRequest = 0;
      if (s.phonePull.Choice) {
        if (s.page || changed) toast('已取消本次选择，请重新拉取');
        else await pickedPhone(s.phonePull.Choice);
      } else if (!s.phonePull.Silent) toast(s.phonePull.Message);
    }
    appearance();
    $(".count").textContent = hasTransferNotice() ? '!' : groups().length + (s.sendWait ? 1 : 0) + (s.sendPreparations?.length || 0) || '';
    $("footer").innerHTML = `<div class="row" title="${esc(s.name)} · ${serverState()}">${svg("computer")}<div class="caption grow">
      <h3 class="cut">${esc(s.name)}</h3><p class="cut"><i class="dot ${s.online ? "good" : ""}"></i>${serverState()}</p></div></div>`;
    const request = s.page;
    if (request || page === -1) {
      if (dlg.open) dlg.close();
      if (request && typeof request === 'object') {
        show(1, 0, request.SendNotice || {});
        await call('focus');
        return;
      }
      show(({ home: 0, live: 1, devices: 2, settings: 3, pair: 2, network: 3 })[request] ?? 0, 0);
      await call("focus");
      if (request === 'quit') await action('quit');
      if (request === "pair") await pair();
      if (request === 'network') openNetwork();
      if (request === "picker") await call("picker", sendTarget());
      if (request === 'pull') await choosePhone();
    } else if (page !== 1 || !tab || historyChanged || changed || receiptsChanged) render();
  } finally {
    polling = false;
    if (repoll) { repoll = false; poll(); }
  }
}
section.onchange = async (e) => {
  const box = e.target, { i, toggle } = box.dataset;
  if (i != null) {
    const key = box.dataset.job;
    if (box.disabled || !key || !section.contains(box)) return;
    if (box.checked) selection().add(key);
    else selection().delete(key);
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
async function action(a, job, identity) {
  // Ignore stale controls from the previous page or a dismissed modal.
  if (noticeTarget && a !== 'live' && a !== 'menu' && !/^nav[0-3]$/.test(a)) return;
  if (a === 'sendNoticeSettings') return openSendNoticeSettings();
  if (a === 'taskbarSettings') return openTaskbarSettings();
  if (a === 'dismissReceived') {
    const row = receivedRows().slice(0, showAllReceived ? 20 : 3).find(r => r.Key === job && r.Revision === identity);
    if (!row || (tab !== 0 && tab !== 2) || detail) throw Error('接收记录已变化，请刷新后再试');
    await call('dismissReceived', {id: row.Key, value: row.Revision});
    toast('已移除接收记录');
    return poll();
  }
  if (a === 'toggleReceived') { showAllReceived = !showAllReceived; return render(); }
  if (['useWAN','storeWait','cancelWait','sendChoice'].includes(a)) return;
  if (job && a === 'removeLAN') return modal('移除局域网记录？', '<p>移除后无法在本机继续或核对这批任务。不删除原件和已收文件。</p>', '移除', () => call(a, {id: job}), true);
  if (job && (a === 'checkLAN' || a === 'continueLAN' || a === 'resumeLAN')) {
    await call(a, {id: job});
    toast(a === 'checkLAN' ? '正在核对，不会重发文件' : '正在核对原设备和文件，待确认项不会重发');
    return;
  }
  if (job && a === 'discardDraft') return modal('移除未发送任务？', '<p>清除本机待发副本，不删除原文件。</p>', '移除', () => call(a, {id: job}), true);
  if (job && a === 'resumeDraft') {
    await call(a, {id: job});
    toast('正在核对原任务和原设备');
    return poll();
  }
  if (job && ["retry", "dismiss"].includes(a)) {
    if (!identity || !s.tasks?.some(t => t.ID === job && t.FailureID === identity && needsAction(t))) throw Error('任务状态已变化，请刷新后再试');
    await call("resolve", { id: job, state: a, value: identity });
    return poll();
  }
  if (a === "menu") return collapse(!document.body.classList.contains("compact"));
  if (a.startsWith("nav")) return show(+a.slice(3));
  if (a === "live" || a === "recent") return show(1, a === "live" ? 0 : 2);
  if (a.startsWith("tab")) return selectTab(+a.slice(3));
  if (a.startsWith("detail") || a === "back") {
    detail = a === "back" ? "" : liveRows[+a.slice(6)][0].Batch;
    itemSelection.clear();
    return render();
  }
  if (a === 'all' || a === 'clearSelection') {
    const selected = selection();
    selected.clear();
    if (a === 'all') for (const key of selectableKeys()) selected.add(key);
    return render();
  }
  if (["pause", "cancel", "resume"].includes(a)) return control(a);
  if (a === "pending") return loadPending();
  if (a.startsWith("revoke")) {
    const r = pending[+a.slice(6)], version = requestID;
    if (!r || r.inFlight || (r.expires && r.expires * 1000 <= Date.now())) return;
    return modal("撤回待接收文件？", `<p>${esc(r.name)}</p><p>将从服务器移除暂存文件，保留本机原件。</p>`, "撤回", async () => {
      if (version !== requestID) throw Error('列表已变化，请刷新');
      const id = ++requestID;
      const rows = await call("revoke", { value: r.id });
      if (id !== requestID) return;
      pending = rows || [];
      render();
    }, true);
  }
  if (job && (a === 'copyHistoryText' || a === 'removeHistoryText')) {
    if (!records.some(r => r.TextID === job)) return;
    await call(a, {id:job});
    if (a === 'copyHistoryText') toast('已复制全文');
    else await poll();
    return;
  }
  if (a === "clear") {
    const r = await call("review");
    if (!r.count && !r.failed && !r.received && !r.pending) return toast('暂无可清除的记录或失败任务');
    const items = [];
    if (r.count) items.push(`${r.count} 条收发记录及关联的文字正文`);
    else if (r.pending) items.push('待清理的文字正文');
    if (r.received) items.push(`${r.received} 条局域网接收记录`);
    if (r.failed) items.push(`${r.failed} 个失败任务，并放弃这些任务的重试机会`);
    return modal("清除全部历史记录？", `<p>将清除 ${items.join('、')}。</p>
      <p>保留已接收文件、发送原件、进行中和暂停的任务、草稿、待核对的发送记录和待接收项。${r.received ? '移除局域网接收记录不影响该批次的回执和续传数据。' : ''}</p>`, "确认清除", async function confirmClear() {
        try {
          await call("clear", { token: r.token });
          const results = [];
          if (r.count) results.push(`${r.count} 条收发记录`);
          if (r.received) results.push(`${r.received} 条局域网接收记录`);
          if (r.failed) results.push(`${r.failed} 个失败任务`);
          toast(`已清除 ${results.join('、') || '待清理的文字正文'}`);
        } catch (error) {
          if (dlg.open && submit === confirmClear) dlg.close();
          await poll();
          throw error;
        }
      }, true);
  }
  if (a === "close") return dlg.close();
  if (a === "confirm") {
    for (const input of all("dialog input")) if (!input.reportValidity()) return;
    const confirm = submit;
    await confirm();
    if (submit === confirm && dlg.open) dlg.close();
    return poll();
  }
  if (a === 'pullPhone' || a === 'pickSource') return choosePhone(a === 'pickSource');
  if (a === 'cancelPhone') {
    await call('cancelPhone', { version: phoneRequest });
    return poll();
  }
  if (a === "target") return chooseTarget();
  if (a.startsWith('peer')) {
    return editDevice(s.devices[+a.slice(4)]);
  }
  if (a === 'addDevice' || a === 'restoreDevice') return confirmAddition(a, job);
  if (a === 'repair') return repairDevice();
  if (a.startsWith('options')) return deviceOptions(s.devices[+a.slice(7)]);
  if (a.startsWith("device")) return editDevice(s.devices[+a.slice(6)]);
  if (a === "pair") return pair();
  if (a === "keys") return shortcuts();
  if (a === 'dragSettings') return dragSettings();
  if (a === "limits") return limits();
  if (a === 'readVps') return readVps();
  if (a === 'saveVps') return saveVps();
  if (a === 'saveNetwork') return saveNetwork();
  if (a === 'saveThreads') return saveThreads();
  if (a === 'network') return openNetwork();
  if (a === 'source') return chooseDefaultSource();
  if (a === 'rename') return modal('本机名称',field('name','本机名称',s.name,'required'),'保存',
    () => call('settings',{state:'rename',alias:$('#name').value.trim()}));
  if (a === 'directory') return modal('接收位置',field('dir','接收文件保存位置',s.dir,'required') +
    `<div class="actions">${btn('folder','选择目录','folder')}</div><p>更改仅影响后续收件，同名文件自动编号。</p>`, '保存',
    () => call('settings',{state:'directory',address:$('#dir').value.trim()}));
  if (a === 'port') return modal('局域网直连端口', `<div class="fields">${numeric('lanPort','端口',s.lanPort,1,65535)}</div><p>修改后请重启 AirClip。</p>`, '保存',
    () => call('port',{mask:$('#lanPort').valueAsNumber}));
  if (a.startsWith('pref-')) return openSettings(a.slice(5));
  if (a.startsWith('theme-') || a.startsWith('accent-')) return changeAppearance(a);
  if (a === 'copyPair') return copyPair(await call('pairURI'));
  if (a === "reveal" || a === "generate") {
    const input = $('#secret'), editor = $('#editor');
    if (a === "generate") {
      const bytes = crypto.getRandomValues(new Uint8Array(24));
      input.value = btoa(String.fromCharCode(...bytes)).replace(/\+/g, "-").replace(/\//g, "_");
      input.dispatchEvent(new Event('input'));
      input.type = "text";
    } else {
      if (!input.value && !input.dataset.edited) {
        const connection = editor.connection;
        const value = await call('token', {state:'connection', ...connection});
        if (!input.isConnected || input.dataset.edited || editor.connection !== connection) return;
        input.value = value;
      }
      input.type = input.type === "password" ? "text" : "password";
    }
    if (input.isConnected) editor.querySelector('[data-action="reveal"]').innerHTML = svg('eye') + (input.type === 'password' ? '显示密钥' : '隐藏密钥');
    return;
  }
  if (a === "folder") {
    const dir = $('#dir'), p = await call('folder');
    if (p && dir.isConnected && dlg.open) dir.value = p;
    return;
  }
  if (a === "clean") {
    const r = await call("clean");
    return toast(`已清理 ${r.RemovedDirs} 个旧会话，释放 ${bytes(r.FreedBytes)}。保留运行中及最近一小时的缓存`);
  }
  if (a === 'quit') {
    const busy = await call('exitStatus');
    if (busy) return modal('还有传输任务，退出 AirClip？',
      '<p>关闭主窗口不会中断传输。暂停并退出后，再次打开可核对局域网发送记录，旧任务不会自动继续。</p><p>旧版设备和部分通道可能无法续传。已保存的文件会保留。</p>',
      '暂停并退出', () => call('quit', {flag:true}), true, '继续传输');
    return modal('退出 AirClip？', '<p>退出后将停止后台收发和快捷键服务。</p>', '退出', () => call('quit'), true);
  }
  if (a === 'refresh') {
    if (probingDevices) return;
    probingDevices = true;
    toast('正在刷新设备');
    try {
      const result = await call(a, {id: s.target || ''});
      toast(`可见 ${result.visible} 台 · 在线 ${result.online} 台`);
    } finally {
      probingDevices = false;
      await poll();
    }
    return;
  }
  if (a === "picker" || a === "push") return call(a, sendTarget());
  if (a === 'dropzone') {
    const ended = leaveDropPosition();
    if (subpage === 'dropPosition') openSettings('');
    await ended;
    if (!dropEditor) return call(a, {id:s.target || ''});
    return;
  }
  if (["open", "openConfig"].includes(a)) return call(a, { id: s.target || "" });
}
document.onkeydown = e => {
  if (dlg.open || e.isComposing || e.defaultPrevented) return;
  if (e.key === 'Escape' || (e.altKey && e.key === 'ArrowLeft')) {
    if (page === 3 && subpage) openSettings('');
    else if (noticeTarget) show(1, 0);
    else if (page === 1 && detail) action('back');
    else return;
    e.preventDefault();
    return;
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
  if (!button) {
    // Delegate to the native checkbox so a card and a direct click toggle once.
    if (!e.target.closest('input,button,a,label,select,textarea')) {
      e.target.closest('[data-select]')?.querySelector('input[data-i]')?.click();
    }
    return;
  }
  if (button.onclick || button.disabled || button.hasAttribute('aria-busy')) return;
  // Keep keyboard focus while the native bridge is busy.
  button.setAttribute('aria-busy', 'true');
  const data = button.dataset;
  try { await action(data.action, data.job ?? data.received, data.failure ?? data.revision); }
  catch (error) { report(error); }
  finally { button.removeAttribute('aria-busy'); }
};
poll();
setInterval(poll, 650);
