// File URLs, pairing links and pasteboard contents stay native. Secrets are
// requested explicitly and live only in the open connection editor.
const main = $('main'), section = $('section'), dialog = $('dialog');
const tabs = ['正在传输', '已发送', '已接收'];
const modifiers = {ctrl: 'Control', shift: 'Shift', option: 'Option', cmd: 'Command'};
Object.assign(icons, {
  pause: 'M8 5v14M16 5v14', play: 'M6 4l13 8-13 8Z',
  copy: 'M9 9h12v12H9zM15 5V3H3v12h2', plus: 'M5 12h14M12 5v14',
});
$('nav').innerHTML = navigation(['首页', '传输', '设备', '设置']);
// Manual changes last until the next breakpoint crossing or page reload.
const narrow = matchMedia('(max-width: 720px)');
function collapse(on) {
  document.body.classList.toggle('compact', on);
  const menu = $('#menu');
  menu.title = on ? '展开侧栏' : '折叠侧栏';
  menu.setAttribute('aria-label', menu.title);
  menu.setAttribute('aria-expanded', !on);
}
narrow.onchange = () => collapse(narrow.matches);
collapse(narrow.matches);
let s, page = 0, tab = 0, lastNotice, toastTimer;
function post(op, id = '', value = '', fields = {}) {
  const message = {op, id, value: String(value), ...fields};
  if (fields.requestID || ['receiveRelay','ignoreRelay','refreshRelay','revokeRelay','pullPhone','defaultPull','cancelPhone'].includes(op)) message.session = s.network.session;
  if (s?.network?.groupEpoch) message.groupEpoch = s.network.groupEpoch;
  window.webkit.messageHandlers.airclip.postMessage(message);
}
function toast(text, error) {
  const node = $('#toast');
  clearTimeout(toastTimer);
  node.textContent = text;
  node.classList.toggle('error', !!error);
  toastTimer = setTimeout(() => { node.textContent = ''; }, error ? 6200 : 3000);
}
function command(action, id, label, icon = '', cls = '') {
  return `<button class="${cls}" data-action="${action}" data-id="${esc(id)}" title="${label}" aria-label="${label}">${icon ? svg(icon) : label}</button>`;
}
function documentIcon(name) {
  if (/\.pdf$/i.test(name)) return '<span class="tile pdf">PDF</span>';
  const kind = fileKind(name);
  return tile(kind, {image: 'blue', movie: 'purple', note: 'good', file: 'accent'}[kind]);
}
let detail = '', highlighted = '';
const selected = new Set();
const inTransfer = t => t.State === 'running' || t.State === 'paused';
const isWaiting = t => t.State === 'queued' || t.State === 'stored';
const isLive = t => inTransfer(t) || isWaiting(t);
const selectable = t => inTransfer(t) || canControl(t, 'cancel');
const locallyPaused = t => t.LocalPaused ?? (t.State === 'paused' && !t.RemotePaused);
function canControl(t, op, whole) {
  if (!inTransfer(t)) return op === 'cancel' && t.State === 'queued' && !!t.Cancellable;
  if (op === 'cancel') return t.Cancellable;
  if (op === 'resume') return (t.Pausable && locallyPaused(t)) || (whole && t.WholePaused);
  return t.Pausable && !t.RemotePaused && !locallyPaused(t);
}
const rowID = g => detail ? g[0].ID : g[0].Batch || g[0].ID;
function taskRows() {
  const groups = new Map();
  for (const task of s.tasks) {
    const key = task.Batch || task.ID;
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(task);
  }
  const live = [...groups.values()].filter(g => g.some(isLive));
  if (detail) {
    const batch = live.find(g => g[0].Batch === detail);
    if (batch) return batch.map(t => [t]);
    detail = '';
    selected.clear();
  }
  return page ? live : live.slice(0, 1);
}
function taskSummary(group) {
  const summary = transferSummary(group);
  const waiting = summary.active.filter(isWaiting);
  if (waiting.length) {
    // Bytes may already cover the entire upload without a delivery receipt.
    const stored = waiting.filter(t => t.State === 'stored').length;
    summary.state = waiting.length < summary.active.length ? `${waiting.length} 项等待交付` :
      !stored ? '请求已接纳，尚未交付' : stored === waiting.length ? '服务器暂存，等待对端接收' :
      `${waiting.length - stored} 项排队，${stored} 项暂存待接收`;
    summary.hideProgress = waiting.length === summary.active.length || summary.pct === 100;
    return summary;
  }
  const both = summary.active.filter(x => x.LocalPaused && x.RemotePaused).length;
  if (both) summary.state = both === summary.active.length ? '双方已暂停' : '部分任务双方已暂停';
  return summary;
}
function taskProgress({done, size, pct, state, hideProgress}) {
  if (hideProgress) return `<div class="row sub"><span class="grow">${bytes(done)} / ${bytes(size)}</span><span>${state}</span></div>`;
  return `<div role="progressbar" aria-label="传输进度" aria-valuenow="${pct}" class="track"><i style="width:${pct}%"></i></div>
    <div class="row sub"><strong>${pct}%</strong><span class="grow">${bytes(done)} / ${bytes(size)}</span><span>${state}</span></div>`;
}
function taskRow(group) {
  const summary = taskSummary(group);
  const {t, active} = summary;
  const many = !detail && t.Batch && (t.Total > 1 || group.length > 1);
  const name = t.Name + (many ? ` 等 ${Math.max(t.Total || 0, group.length)} 个文件` : '');
  const key = rowID(group);
  const select = page ? `<input type="checkbox" data-task="${esc(key)}" aria-label="选择 ${esc(name)}" ${selected.has(key) ? 'checked' : ''} ${group.some(selectable) ? '' : 'disabled'}>` : '';
  const pause = canControl(t, 'resume', false) ? command('resume', t.ID, t.RemotePaused ? '解除本机暂停' : '继续', 'play') :
    canControl(t, 'pause', false) ? command('pause', t.ID, '暂停', 'pause') : '';
  const controls = many ? command('detail', t.Batch, '详情') :
    pause + (canControl(t, 'cancel') ? command('cancel', t.ID, '取消传输', 'close') : '');
  return `<article class="task">
    <div class="row">${select}${documentIcon(t.Name)}<div class="grow">
      <h3 class="cut" title="${esc(name)}">${esc(name)}</h3>
      <p class="cut">${t.Sending ? '发送至' : '来自'} ${esc(t.Peer)}${page ? ` · ${esc(route((active[0] || t).Route))}` : ''}</p></div>
      <div class="actions">${controls}</div></div>
    <div class="task-progress">${taskProgress(summary)}</div>
  </article>`;
}
// Keep the scope and native revision on the rendered button. Never resolve
// a delayed click against a different snapshot or the newly selected tab.
function clearButton(scope, label, id = '') {
  return `<button class="danger" data-action="clear" data-id="${esc(id)}" data-value="${scope}" data-revision="${esc(s.historyRevision)}">${label}</button>`;
}
function recordRow(r, mini = false) {
  const {time, peer} = recordDetails(r, !mini);
  const channel = r.Route ? route(r.Route) : r.State === 'success' ? '未知通道' : '未连接';
  const result = r.State === 'responded' ? '已响应拉取' : r.State === 'cancelled' && r.Route === 'offline' && r.Unconfirmed ? '已撤回' : r.Unconfirmed ? '<strong class="warn">交付未确认</strong>' :
    r.ClipboardPreserved ? '已接收，保留本机剪贴板' :
    r.ClipboardFailed ? '<strong class="warn">已接收，复制失败</strong>' : r.State === 'failed' ? '<strong class="danger">失败</strong>' :
    r.State === 'cancelled' ? '已取消' : '已完成';
  const action = (op, label, key) => command(op, r.ID, label, mini ? key : '');
  const controls = (r.CanOpen && !mini ? action('openFile', '打开文件') : '') +
    (r.CanOpen ? action('reveal', '在 Finder 中显示', 'folder') : '') +
    (r.CanCopy ? action('copy', '重新复制', 'copy') : '') +
    (r.CanRetry && !mini ? action('retry', r.CanResume ? '核对并续传' : '重试') : '') +
    (mini ? '' : clearButton('one', '移除此条', r.ID));
  return `<article class="row record" ${!mini && highlighted === r.ID ? 'aria-current="true"' : ''}>${documentIcon(r.Name)}<div class="grow">
    <h3 class="cut" title="${esc(r.Name)}">${esc(r.Name)}</h3><p class="cut">${peer} · ${r.Size < 0 ? '大小未知' : bytes(r.Size)}</p>
    ${mini ? '' : `<p>${time} · ${esc(channel)} · ${result}${r.Batch ? ` · 第 ${Number(r.Index) + 1} / ${Number(r.Total)} 项` : ''}</p>${r.Note ? `<p>${esc(r.Note)}</p>` : ''}`}</div>
    ${mini ? time : ''}${controls ? `<div class="actions">${controls}</div>` : ''}</article>`;
}
function liveTasks() {
  return taskRows().map(taskRow).join('') || empty('transfer', '暂无正在传输的任务');
}
// Only explicitly pinned offline peers belong in quick lists. The current
// destination is resolved separately so an offline send never falls back.
const onLAN = d => d?.lanOnline ?? d?.available;
const onlinePeer = d => onLAN(d) || d.serverOnline;
const canTryLAN = d => d?.mask !== 0 && (s.lanReady || onLAN(d));
// P2P availability is an offer to try a connection. Preserve actual LAN presence.
const preferP2P = d => d?.canDirect === true && d.serverOnline === true && !(onLAN(d) && d.mask !== 0);
const candidate = d => !d.hidden && (onlinePeer(d) || d.keep);
function peerStatus(d) {
  if (d.hidden) return '已隐藏';
  const status = onLAN(d) ? (d.serverOnline ? '局域网与服务器在线' : '局域网在线') : d.serverOnline ? '仅服务器在线' : d.keep ? '离线 · 已保留' : '离线';
  const route = preferP2P(d) ? '可尝试 P2P 直连' : d.mask === 0 && (d.canStore ? '可手动暂存' : '无可用通道');
  return [status, route, d.conflict ? '通道冲突' : d.pending && '待同步'].filter(Boolean).join(' · ');
}
const currentDevice = () => s.devices.find(d => !d.hidden && d.id === s.target);
function connection(device) {
  // A manually configured peer can be reachable even if no local interface
  // is eligible for automatic LAN discovery.
  const online = onLAN(device) && s.ready;
  const name = device ? nameOf(device) : s.devices.length ? '选择发送目标' : '尚未配对设备';
  const presence = !s.ready ? (s.error ? '服务已停止' : '正在启动') :
    online ? '局域网在线' : device?.serverOnline ? '仅服务器在线' : !s.lanReady ? '局域网不可用' :
    device ? '设备离线' : s.devices.length ? '待选择' : '待配对';
  const storage = s.ready && device?.canStore === true;
  const direct = s.ready && preferP2P(device);
  const blocked = device?.mask === 0 && !direct && !storage && s.ready;
  const channel = direct ? '尝试 P2P 直连' : canTryLAN(device) ? '局域网直连' : storage ? '公网暂存（需手动选择）' : '无可用通道';
  const hint = blocked ? `${esc(device.blockedReason)} · ${esc(device.id.slice(-6))}` : !device ? (s.devices.length ? '点击选择接收设备' : '首次使用可扫码配对，已有设备组请导入') :
    direct ? `直连失败不会自动中转 · ${esc(device.id.slice(-6))}` :
    storage && (!online || !canTryLAN(device)) ? `等待 15 秒内可选公网暂存 · ${esc(device.id.slice(-6))}` :
    (online ? `${s.defaultTarget === device.id ? '默认发送目标' : '本次发送目标'} · ${esc(device.id.slice(-6))}` :
      s.lanReady && s.ready ? `仅等待此设备局域网上线 · 最多 15 秒 · ${esc(device.id.slice(-6))}` : '请检查局域网连接');
  return `<div class="connection">
    <div class="bar"><span class="presence ${blocked ? 'warn' : online ? 'good' : 'sub'}"><i class="dot"></i>${presence}</span>${btn('refresh', '探测', 'radar')}</div>
    <button class="target" data-action="target" title="选择发送目标"><span class="cut" title="${esc(name)}">${esc(name)}</span>${svg('down')}</button>
    <p>${hint}</p>
    <div class="row channel">${svg('route')}<span class="grow">传输通道</span><small>${channel}</small></div>
  </div>`;
}
// Bind clicks to the rendered snapshot, not just a reusable device ID. The
// opaque identity stays in memory, never in markup or a button's dataset.
let phoneRevision = 0;
const canPull = d => d?.id && d.id !== s.network?.deviceID && !d.hidden && onlinePeer(d) &&
  (d.platform?.toLowerCase() === 'android' || (['windows','macos'].includes(d.platform?.toLowerCase()) && onLAN(d) && d.mask !== 0)) &&
  d.canPull === true && !d.pullChanged &&
  typeof d.pullKey === 'string' && d.pullKey.length > 0;
const savedPhone = () => s.devices.find(d => d.id === s.defaultPull && !d.hidden);
function pullHint(phone) {
  if (!s.defaultPull) return '选择来源设备';
  if (phone?.pullChanged) return '默认设备身份已变化';
  if (phone && !onlinePeer(phone)) return `默认设备已离线 · ${nameOf(phone)}`;
  return canPull(phone) ? `默认 · ${nameOf(phone)}` : '默认设备不可用';
}
function phoneChoices() {
  const button = (op, id, label, cls = '') =>
    `<button class="${cls}" data-action="${op}" data-id="${esc(id)}" data-value="${phoneRevision}">${label}</button>`;
  const saved = savedPhone();
  const warning = s.defaultPull && !canPull(saved) ? `<p class="warn" role="status">${esc(pullHint(saved))}。${saved?.pullChanged ?
    '如需继续使用这台设备，请清除默认来源，核对身份后再选择。' : '不会自动改用其他设备。可临时选择，或清除默认来源。'}</p>` : '';
  const rows = s.devices.filter(canPull).map(d => `<div class="row peer">${tile(deviceIcon(d), 'accent')}
    <div class="grow"><h3 class="cut" title="${esc(nameOf(d))}">${esc(nameOf(d))}</h3>
    <p>${esc(d.id.slice(-6))} · ${peerStatus(d)}</p></div>
    <div class="actions">${d.id === s.defaultPull ? pill('默认来源', 'accent', 'check') :
      d.canDefaultPull ? button('defaultPull', d.id, '设为默认来源') : '<small title="来源未提供可绑定的设备指纹">仅限单次</small>'}
      ${button('pullPhone', d.id, '拉取一次', 'primary')}</div></div>`);
  return '<p>电脑仅通过局域网拉取。Android 请保持 AirClip 在前台并确认。拉取一次不会更改默认来源。</p><p>可拉取文本、图片或单个不超过 25 MiB 的文件。多文件或超限请在对方设备主动发送。</p>' +
    warning + heading('拉取来源', s.defaultPull ? button('defaultPull', '', '清除默认来源') : '') +
    list(rows.join('') || empty('devices', '暂无可用来源，请检查设备网络和传输通道'));
}
function home() {
  const liveCount = s.tasks.filter(isLive).length;
  const device = currentDevice();
  const ready = s.ready && !!device && (canTryLAN(device) || preferP2P(device) || device.canStore === true);
  const recent = s.records.filter(r => !r.Sending && r.State === 'success').slice(0, 3);
  const status = s.ready && s.lanReady ? pill('接收已开启', 'good') : pill(s.ready ? '自动发现不可用' : s.error ? '接收已停止' : '正在启动', 'warn');
  const phone = savedPhone();
  const pullDisabled = !networkReady() || s.phonePullBusy ? 'disabled' : '';
  const choose = s.phonePullBusy && s.pullRequest ? command('cancelPhone', s.pullRequest, '取消拉取') :
    `<button data-action="choosePhone" ${pullDisabled}>${s.defaultPull ? '临时选择设备' : '选择拉取来源'}${svg('down')}</button>`;
  const card = (action, icon, tone, title, hint) => {
    const transfer = action === 'picker' || action === 'push';
    const attrs = action === 'dropzone' ? 'id="drop" title="从 Finder 拖入，或点击打开投递浮窗"' :
      action === 'pullDefault' ? `data-value="${phoneRevision}" ${pullDisabled}` : action === 'choosePhone' ? pullDisabled : '';
    return `<button class="quick" ${attrs} data-action="${action}" ${transfer ? `data-id="${esc(s.target)}" ${ready ? '' : 'disabled'}` : ''}>
      <span class="${tone}">${svg(icon)}</span><strong>${title}</strong><small class="cut" title="${esc(hint)}">${esc(hint)}</small></button>`;
  };
  return `<header><h1>AirClip</h1><small class="grow cut" title="${esc(s.name)}">${esc(s.name)}</small>${status}</header>
    <div class="home"><div>${connection(device)}
      ${heading('发送文件', btn(s.qrReady ? 'pair' : 'import', s.qrReady ? '扫码配对' : '导入配对', s.qrReady ? 'pair' : 'download'))}
      <div class="grid">${card('picker', 'file', 'good', '选择文件', '多选文件或文件夹（ZIP）')}${card('dropzone', 'upload', 'blue', '拖到这里发送', '从 Finder 拖入')}</div>
      ${heading('剪贴板', choose)}
      <div class="grid">${card('push', 'clip', 'purple', '发送剪贴板', '发送当前剪贴板内容')}
        ${card(canPull(phone) ? 'pullDefault' : 'choosePhone', 'download', 'accent', s.phonePullBusy ? '正在拉取…' : '拉取剪贴板', s.phonePullBusy ? '等待来源设备响应' : pullHint(phone))}</div>
    </div><div>
      ${heading('正在传输', btn('live', '查看全部' + (liveCount > 1 ? ` (${liveCount})` : '')))}
      <div id="live" class="list">${liveTasks()}</div>
      ${heading('最近收到', btn('recent', '全部记录'))}
      <div class="list recent">${recent.map(r => recordRow(r, true)).join('') || empty('inbox', '暂无收件')}</div>
      <div class="row location">${svg('folder')}<span class="grow cut" title="${esc(s.dir)}">${esc(s.dir)}</span>${btn('open', '打开')}${btn('directory', '修改')}</div>
    </div></div>`;
}
function failedTasks() {
  const failed = s.records.filter(r => r.State === 'failed');
  if (!failed.length) return '';
  return heading(`需要处理 · ${failed.length}`, clearButton('failed', `清除失败记录 (${failed.length})`)) + `<div class="list task-failures">${failed.map(r =>
    `<article class="row"><div class="grow"><h3 class="cut" title="${esc(r.Name)}">${esc(r.Name)} · ${esc(r.Peer)}</h3>
     <p class="warn">${esc(r.Note || '传输中断')}</p><p>${bytes(r.Bytes || 0)} / ${r.Size < 0 ? '大小未知' : bytes(r.Size)}</p></div>
     <div class="actions">${clearButton('one', '移除此条', r.ID)}${r.CanRetry ? command('retry', r.ID, r.CanResume ? '核对并续传' : '重试') : ''}</div></article>`).join('')}</div>`;
}
const relayConnected = () => s.ready && s.network?.connected && !s.network.disconnected;
function inviteGroups() {
  if (!relayConnected()) return [];
  const groups = new Map();
  for (const item of s.relayInvites || []) {
    const key = JSON.stringify([item.target, item.batch || '', item.batch ? '' : item.id]);
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(item);
  }
  return [...groups.values()].map(items => items.sort((a,b) => a.index - b.index))
    .sort((a,b) => Number(a[0].route === 'offline') - Number(b[0].route === 'offline'));
}
function relayContent(item) {
  const kind = item.kind === 'text' ? '文本' : item.kind === 'image' ? '图片' : '文件';
  const size = item.size >= 0 ? bytes(item.size) : '大小未知';
  return `<p>${kind} · ${size}${item.name ? ` · <bdi>${esc(item.name)}</bdi>` : ''}</p>`;
}
const relayPeer = item => s.devices.find(d => d.id === item.target)?.alias || item.device || '未知设备';
const canRevoke = item => !item.inFlight && (!item.expiresAtMs || item.expiresAtMs > Date.now());
function outgoingRow(item) {
  const expiry = item.expiresAtMs > 0 ? `${new Date(item.expiresAtMs).toLocaleString('zh-CN')} 到期` : '到期时间未知';
  const position = item.total > 1 ? `第 ${item.index + 1} / ${item.total} 项 · ` : '';
  return `<article class="row outgoing"><div class="grow"><h3 title="${esc(item.target)}">发往 <bdi>${esc(relayPeer(item))}</bdi> · <bdi>${esc(item.target.slice(-6))}</bdi></h3>
    ${relayContent(item)}<p>${position}${esc(expiry)}</p></div>
    ${canRevoke(item) ? command('revokeRelay',item.id,'撤回…','','danger') : `<small>${item.inFlight ? '领取中' : '已过期，请刷新'}</small>`}</article>`;
}
function relayPanel() {
  if (!relayConnected()) return '';
  const groups = inviteGroups();
  const outgoing = s.relayOutgoing || [];
  const title = groups.some(group => group[0].route !== 'offline') ? '待收 · 在线邀请请尽快确认' : '待收与暂存';
  const refresh = heading(title,btn('refreshRelay','刷新待收与发出','refresh'));
  const incoming = groups.length ? `<div class="list task-failures">${groups.map(invitationRow).join('')}</div>` : '';
  const sent = outgoing.length ? heading(`我发出的暂存 · ${outgoing.length} 项`) +
    `<div class="list task-failures">${outgoing.map(outgoingRow).join('')}</div>` : '';
  const hint = !s.outgoingLoaded && !outgoing.length ? '手动刷新可查看服务器待收内容和我发出的暂存。' :
    !incoming && !sent ? '本次刷新没有待收或发出的暂存内容。' : '';
  return refresh + incoming + sent + (hint ? `<p class="note">${hint}</p>` : '');
}
function invitationRow(items) {
  const first = items[0], count = items.length;
  const sender = relayPeer(first);
  const details = items.map(relayContent).join('');
  const total = Math.max(count, Number(first.total) || 0);
  const scope = total > count ? `已到 ${count} / ${total} 项，后续邀请需另行确认` : `共 ${count} 项`;
  return `<article class="row invitation"><div class="grow">
    <div class="row"><div class="grow">
      <h3 title="${esc(first.target)}">来自 <bdi>${esc(sender)}</bdi> · <bdi>${esc(first.target.slice(-6))}</bdi></h3>
      <p>${esc(route(first.route || 'relay'))} · ${scope}</p></div>
      <div class="actions">${command('ignoreRelay', first.id, `忽略当前 ${count} 项`)}
        ${command('receiveRelay', first.id, `接收当前 ${count} 项`, '', 'primary')}</div>
    </div>${details}</div></article>`;
}
function activePanel() {
  const rows = taskRows();
  const failures = detail ? '' : failedTasks();
  if (!rows.length) {
    selected.clear();
    return failures || list(empty('transfer', '暂无正在传输的任务'));
  }
  const keys = new Set(rows.filter(g => g.some(selectable)).map(rowID));
  for (const id of selected) if (!keys.has(id)) selected.delete(id);
  const targets = rows.filter(g => !selected.size || selected.has(rowID(g))).flat();
  const tools = `<div class="task-tools">${detail ? btn('back', '返回批次') : ''}
    ${keys.size ? btn('all', selected.size === keys.size ? '取消全选' : '全选') + `<small>已选 ${selected.size} 项</small>` : ''}
    ${targets.some(inTransfer) ? btn('bulkPause', '暂停') + btn('bulkResume', '继续') : ''}
    ${targets.some(t => canControl(t, 'cancel')) ? btn('bulkCancel', '取消传输', '', 'danger') : ''}</div>`;
  return failures + tools + `<div id="live" class="list">${rows.map(taskRow).join('')}</div>`;
}
// One helper command per explicitly selected batch, even for Select All.
// Inside details, IDs denote individual tasks and never expand to siblings.
function sendSelections(op, selections) {
  selected.clear();
  for (const selection of selections) post(op, '', JSON.stringify(selection));
  render();
}
function bulkControl(op) {
  const rows = taskRows();
  if (!selected.size) return toast('请先选择任务');
  const whole = !detail;
  const selections = rows.filter(g => selected.has(rowID(g))).map(g => ({
    ids: g.filter(t => canControl(t, op, whole)).map(t => t.ID), whole,
  })).filter(group => group.ids.length);
  if (!selections.length) return toast('没有可执行该操作的任务');
  if (op === 'cancel') {
    const count = selections.reduce((sum, g) => sum + g.ids.length, 0);
    return modal('取消选中的传输？', `<p>取消${whole ? '所选批次中' : ''}可取消的 ${count} 项，保留发送原件和已完成的文件。</p>`, 'cancel',
      `<div class="actions">${btn('close', '继续传输')}<button class="danger" data-action="confirmBulkCancel" data-value="${esc(JSON.stringify(selections))}">取消传输</button></div>`);
  }
  sendSelections(op, selections);
}
function historyRows(records) {
  const groups = new Map();
  for (const r of records) {
    const key = r.Batch || r.ID;
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(r);
  }
  return [...groups.values()].map(group => {
    const first = group[0];
    const header = first.Batch ? `<div class="row"><strong class="grow">批次 · 现有 ${group.length} 条记录</strong>${clearButton('batch', '清除此批记录', first.ID)}</div>` : '';
    return header + group.map(r => recordRow(r)).join('');
  }).join('');
}
function transfers() {
  const records = tab ? s.records.filter(r => r.Sending === (tab === 1)) : s.records;
  const scope = ['all', 'sent', 'received'][tab];
  const label = ['全部收发', '发送', '接收'][tab];
  const clear = records.length ? clearButton(scope, `清除${label}记录 (${records.length})`) : '';
  const head = `<header><h1>传输记录</h1>${clear}</header>
    <div class="tabs" role="group" aria-label="传输状态">${tabs.map((title, i) =>
      `<button data-action="tab${i}" aria-pressed="${tab === i}">${title}</button>`).join('')}</div>`;
  if (tab === 0) return head + relayPanel() + activePanel();
  return head + list(historyRows(records) || empty('timer', `暂无${tabs[tab]}记录`));
}
const seenTime = new Intl.DateTimeFormat('zh-CN', {year:'numeric', month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit', hour12:false});
function lastOnline(seconds) {
  if (!Number.isSafeInteger(seconds) || seconds < 946684800 || seconds > Date.now() / 1000 + 300) return '未知';
  return seenTime.format(new Date(seconds * 1000));
}
let showArchived = false;
function deviceList(manage = false) {
  const row = d => {
    const current = d.id === s.target, preferred = d.id === s.defaultTarget;
    const select = current ? pill('当前目标', 'accent', 'check') : command('select', d.id, '选为目标');
    const actions = d.hidden ? command('restore', d.id, '恢复显示') : select +
      command('default', preferred ? '' : d.id, preferred ? '取消默认发送' : '设为默认发送') +
      (manage ? command('manageDevice', d.id, '管理', 'settings') : '');
    return `<div class="row peer">${tile(deviceIcon(d), onLAN(d) ? 'good' : d.serverOnline ? 'blue' : 'sub')}
      <div class="grow"><h3 class="cut" title="${esc(nameOf(d))}">${esc(nameOf(d))}</h3>
      <p>${esc(d.platform || '设备')} · ${esc(d.id.slice(-6))} · ${peerStatus(d)}</p>
      <p>最后在线：${lastOnline(d.lastSeen)}</p></div>
      <div class="actions">${actions}</div></div>`;
  };
  const entries = s.devices.filter(candidate), archived = s.devices.filter(d => !candidate(d));
  const manageOld = manage && archived.length ? heading('离线与隐藏', btn('showArchived', showArchived ? '收起' : `管理 (${archived.length})`, 'down')) +
    (showArchived ? list(archived.map(row).join('')) : '') : '';
  const missing = s.defaultTarget && !s.devices.some(d => !d.hidden && d.id === s.defaultTarget);
  return heading('发送目标', btn('refresh', '重新探测', 'radar')) + list(entries.map(row).join('') ||
    empty('devices', archived.length ? '暂无在线设备' : '暂未发现设备，请先配对并连接同一局域网')) + manageOld +
    (missing ? `<div class="bar"><p>未发现默认发送目标</p>${command('default', '', '取消默认发送')}</div>` : '');
}
function devices() {
  const pair = s.qrReady ? settingItem('pair', 'pair', 'blue', '扫码配对', '首次使用时，让手机 AirClip 扫描本机二维码') +
    settingItem('pairURI', 'copy', 'purple', '复制本机配对链接', '链接包含设备组密钥，仅分享给自己的设备') : '';
  return `<header><h1>设备管理</h1></header>` + heading('本机') +
    list(`<div class="row">${tile('computer')}<div class="grow"><h3 class="cut">${esc(s.name)}</h3>
      <p>${s.joined ? '已加入设备组' : '本机设备组'} · ${s.lanReady ? '局域网直连' : '自动发现不可用'}</p></div>${btn('rename', '改名')}</div>` + identity(s.network?.deviceID)) +
    deviceList(true) + heading('添加设备') + list(
      settingItem('import', 'download', 'good', '导入已有设备组', '已在 Windows 配对？请导入原设备组，避免覆盖手机配对') + pair);
}
function editDevice(id = '') {
  const d = s.devices.find(d => d.id === id);
  if (id && (!d || d.hidden)) return;
  const options = !d ? '' : `<div class="actions device-options">
    ${networkReady() ? command('policy', id, d.conflict ? '裁决通道冲突' : '传输通道') + command('manual', id, '手动地址') : ''}
    ${command(d.keep ? 'unpin' : 'pin', id, d.keep ? '取消离线保留' : '离线时保留')}
    ${command('hide', id, '隐藏设备', '', 'danger')}
    ${onlinePeer(d) ? '' : command('remove', id, '移除离线记录', '', 'danger')}</div>`;
  const info = d ? `<p>${esc(d.name)}</p>${identity(id, true)}` : '';
  modal(d ? '管理设备' : '本机改名', info +
    field('deviceName', d ? '本机备注' : '设备名称', d ? d.alias || '' : s.name,
      d ? 'placeholder="留空跟随设备名称"' : '') +
    `<p>${d ? '备注仅在此 Mac 上显示' : '更改后，同组设备会看到新名称'}，最多 48 个字符。</p><p id="hint" role="alert"></p>`,
    'device', `<div class="actions">${command('saveName', id, d ? '保存备注' : '保存名称', '', 'primary')}</div>` + options);
  editor = {mode:'device', peer:d};
  $('#deviceName').select();
}
function confirmDevice(op, id) {
  const d = s.devices.find(d => d.id === id && !d.hidden);
  if (!d) return dialog.close();
  const label = op === 'hide' ? '隐藏设备' : '移除离线记录';
  const hint = op === 'hide' ? '隐藏后，本机会拒绝与它新建传输，也会拒绝它读取剪贴板。它仍属于设备组，可在「离线与隐藏」中恢复。' :
    '将清除此设备在本机的记录和偏好。它仍属于设备组，再次上线时可重新发现。';
  modal(`${label}？`, `<p>${esc(nameOf(d))} · ${esc(id.slice(-6))}</p><p>${hint}</p>`, op,
    `<div class="actions">${btn('close', '取消')}${command('confirmDevice', id, label, '', 'danger')}</div>`);
}
const macAccents = {
  indigo: ['靛青蓝', '#b9c3ff', '#465aa9'], violet: ['极光紫', '#cebdff', '#6648b9'],
  teal: ['青碧色', '#80d5c9', '#006b61'], green: ['翡翠绿', '#83d9aa', '#116d48'],
  rose: ['玫瑰红', '#ffb2be', '#a92a47'], amber: ['琥珀橙', '#ffb86b', '#8c5000'],
};
function modeButtons(op, current, pairs) {
  return `<div class="tabs options">${pairs.map(([value, label]) =>
    `<button data-action="${op}" data-value="${value}" aria-pressed="${current === value}">${label}</button>`).join('')}</div>`;
}
const limits = [['lanPort', '局域网端口', 1, 65535], ['cacheDays', '保留天数', 1, 365], ['cacheMB', '缓存容量（MiB）', 64, 102400]];
function editLimits() {
  const fields = limits.map(([key, title, min, max]) => `<label class="limit">${title} · ${min}–${max}
    <input id="${key}" type="number" min="${min}" max="${max}" value="${Number(s[key])}" required></label>`).join('');
  openEditor('端口与缓存', 'limits', fields + `<p>当前监听端口 ${Number(s.activePort)}。修改端口后请重启 AirClip。</p>`, 'saveLimits','保存');
}
function identity(id, peer = false) {
  return id ? `<div class="row identity"><div class="grow"><small>${peer ? '设备' : '本机'} ID</small><p>${esc(id)}</p></div>${command('copyID', id, '复制 ID')}</div>` : '';
}
const groups = ['连接与配对','传输通道与性能','剪贴板与快捷方式','通用与权限','外观与主题','关于 AirClip'];
const channels = ['局域网直连', 'P2P 直连', '公网中转'];
const maskName = mask => channels.filter((_, i) => mask & (1 << i)).join('、') || '跟随默认设置';
const networkReady = () => s.ready && s.network?.session && s.network.groupEpoch;
function networkSettings() {
  if (!networkReady()) return '';
  const n = s.network;
  const status = !n.serverURL ? '仅局域网' : n.disconnected ? '已完全断开' : n.status || (n.connected ? '已连接' : '未连接');
  return settingItem('editServer','server',n.connected ? 'good' : 'blue','服务器与共享密钥',
    [status, n.serverURL, n.hasToken ? '已设置密钥' : '未设置密钥'].filter(Boolean).join(' · ')) +
    (!n.serverURL ? '' : n.disconnected ? settingItem('reconnect','cloud','blue','恢复服务器连接','使用已保存的地址和密钥') :
      settingItem('disconnect','cloud','warn','完全断开服务器','保留配置，停止服务器同步和重连，局域网仍可使用'));
}
function performanceSettings() {
  if (!networkReady()) return '<p class="note">本机服务就绪后可编辑通道与限额。</p>';
  const n = s.network;
  const peers = s.devices.filter(d => !d.hidden).map(d =>
    `<button class="row" data-action="policy" data-id="${esc(d.id)}">${tile(deviceIcon(d),d.conflict ? 'warn' : 'good')}
     <span class="grow"><span class="cut">${esc(nameOf(d))} · ${esc(d.id.slice(-6))}</span>
     <small class="${d.conflict ? 'warn' : ''}">${maskName(d.policyMask)} · ${peerStatus(d)}</small></span>${svg('right')}</button>`).join('');
  return list(toggleItem('lanOnly','wifi','good','默认仅通过局域网发送',n.sendLANOnly,'仅适用于未单独设置通道的设备') + peers) +
    '<p class="note">通道设置双向同步。Mac 优先通过局域网直连，策略允许时可尝试 P2P 直连，失败不会自动中转。等待时主动选择公网暂存将上传本批内容，在线优先中转，离线暂存。超时不会自动上传。请在传输页确认在线收件，手动刷新待收与发出的暂存内容。</p>' +
    list(settingItem('editVps','inbox','blue','服务器暂存限额', n.serverURL && !n.disconnected ? '读取或修改单文件上限与保留时间' : '请先配置并恢复服务器连接') +
      settingItem('threads','layers','purple','公网大文件并发上限', `${n.relayMaxThreads || 6} 个线程 · 仅保存在本机`));
}
const group = index => `<h2 tabindex="-1" id="group${index}" class="group-title">${groups[index]}</h2>`;
function settings() {
  const keyed = (s.dragKey || 'ctrl+shift').split('+').map(k => modifiers[k]).join(' + ');
  const dragStatus = !s.dragEnabled ? '拖拽快捷键已关闭' : !s.dragListening ? '等待监听启动' :
    s.dragAccepted ? '投递浮窗已接收文件，发送结果请看记录' :
    s.dragDetected ? '本次启动已识别拖拽快捷键' : '正在监听拖拽快捷键';
  const access = s.permission ? `<div class="row">${tile('check', 'good')}输入监控已授权 · ${dragStatus}</div>` :
    settingItem('permission', 'eye', 'purple', '授权输入监控', '在系统设置 › 隐私与安全性 › 输入监控中允许 AirClip，按系统提示重新打开应用');
  const appearance = Object.entries(themes).map(([id, label]) =>
    `<button data-action="theme" data-value="${id}" aria-pressed="${id === s.theme}">${label}</button>`).join('');
  return `<header><h1>设置</h1><small>AirClip ${esc(s.version)}</small></header>` +
    `<div class="group-links">${groups.map((name,i) => command('jump', String(i), name)).join('')}</div>` +
    group(0) + list(identity(s.network?.deviceID) + settingItem('nav2','devices','accent','设备管理与配对',s.name) + networkSettings()) +
    group(1) + performanceSettings() + group(2) + list(
      toggleItem('auto', 'clip', 'purple', '自动写入剪贴板', s.auto, '仅控制本机收件。同组设备可按通道策略拉取文本、截图和已复制的普通文件（含多选）。')) +
    heading('单张图片写入方式') + modeButtons('singleImageMode', s.singleImageMode || 'bitmap', [['bitmap','图片'],['file','文件引用']]) +
    heading('批量接收写入方式') + modeButtons('batchMode', s.batchMode || 'atomic', [['atomic','整批写入'],['immediate','逐项写入']]) +
    heading('快捷发送') + list(settingItem('editSendKeys','key','accent','全局快捷键', s.keysError || `访达选中项 ${s.filesKey || '未设置'} · 剪贴板 ${s.clipboardKey || '未设置'}`)) +
    group(3) + list(toggleItem('autostart', 'startup', 'blue', '登录时启动', s.autostart, '登录 Mac 后仅驻留菜单栏') +
      (s.approval ? settingItem('loginSettings', 'settings', 'warn', '批准登录项', '前往系统设置允许 AirClip 登录时启动') : '')) +
    heading('接收与存储') + list(`<div class="row reception">${tile('folder','accent')}<div class="grow"><h3>接收位置</h3><p class="cut">${esc(s.dir)}</p></div>
      <div class="actions">${btn('open', '打开')}${btn('directory', '修改')}</div></div>` +
      settingItem('limits','settings','blue','端口与缓存', `监听 ${s.activePort || '—'}${s.lanPort && s.lanPort !== s.activePort ? ` · 设置 ${s.lanPort}` : ''} · ${s.cacheDays || 7} 天 · ${s.cacheMB || 2048} MiB`) +
      settingItem('clean','trash','warn','清理临时缓存','仅清理一小时前的旧会话，保留已接收文件')) +
    heading('悬浮投递', btn('dropzone', '打开投递浮窗', 'window')) + list(
      toggleItem('dragEnabled', 'upload', 'blue', '拖动时显示投递浮窗', s.dragEnabled, '先拖动文件，再按组合键。浮窗出现后松开按键，保持拖动，移到设备上松手。') +
      settingItem('keys', 'key', 'accent', '触发组合键', keyed) + access) +
    '<p class="note">输入监控用于在拖动期间检测组合键。无需此权限也能手动打开投递浮窗，或直接拖到主窗口、菜单栏图标。</p>' +
    group(4) + `<div class="tabs" role="group" aria-label="外观">${appearance}</div>` +
    heading('强调色') + `<div class="tabs options swatches" role="group" aria-label="强调色">${Object.entries(macAccents).map(([key, [name, dark, light]]) =>
      `<button data-action="accent" data-value="${key}" aria-pressed="${key === s.accent}" style="--light:${light};--dark:${dark}"><i aria-hidden="true">${svg('check')}</i>${name}</button>`).join('')}</div>` +
    group(5) + list(settingItem('about','bolt','accent','关于 AirClip', `macOS · ${s.version || ''}`) +
      settingItem('configuration','folder','sub','打开配置目录','查看本机配置') +
      settingItem('quit','startup','danger','退出 AirClip','停止后台收发和快捷键服务'));
}
// A host update can replace the settings section, including the element
// that showModal() would normally return focus to on close.
function rememberSetting() {
  if (page !== 3 || !section.contains(document.activeElement)) return;
  const {action, toggle, value, id} = document.activeElement.dataset;
  const anchor = document.activeElement.id;
  return () => {
    if (page !== 3 || (document.activeElement !== document.body && !dialog.contains(document.activeElement))) return;
    const control = anchor ? document.getElementById(anchor) : [...section.querySelectorAll('[data-action],[data-toggle]')].find(({dataset: d}) =>
      d.action === action && d.toggle === toggle && d.value === value && d.id === id);
    (control || (action === 'disconnect' && $('[data-action=reconnect]')) ||
      (action === 'reconnect' && $('[data-action=disconnect]')) || null)?.focus({preventScroll: true});
  };
}
function modal(title, content, action, extra = '') {
  const restore = rememberSetting();
  editor = null;
  dialog.onclose = () => {
    if (dialog.open) return;
    if (editor?.mode === 'server') window.airclipClearSecrets();
    editor = null;
    restore?.();
    post('modal', '', false);
  };
  dialog.innerHTML = `<div class="bar"><h2 id="title">${title}</h2>${tool('close', '关闭', 'close')}</div>${content}${extra}`;
  dialog.dataset.mode = action;
  enableControls(dialog);
  dialog.showModal();
  post('modal', '', true);
}
// Editors live outside the refreshed section. Match replies to both the
// request and the original session, even if a server URL is reused.
let editor, requestSerial = 0, sessionSave;
const changes = new Map();
function openEditor(title, mode, content, save, label, peer) {
  modal(title, content, mode, `<p id="hint" role="alert"></p>${btn(save, label, '', 'primary')}`);
  editor = {mode, peer};
}
function clearFieldError() {
  for (const input of all('dialog input[aria-invalid]')) {
    input.removeAttribute('aria-invalid');
    input.removeAttribute('aria-describedby');
  }
  $('#hint').textContent = '';
}
function fieldError(text, field) {
  clearFieldError();
  const hint = $('#hint');
  hint.textContent = text;
  hint.tabIndex = -1;
  const input = all('dialog input').find(el => el.id === field && !el.disabled);
  if (input) {
    input.setAttribute('aria-invalid','true');
    input.setAttribute('aria-describedby','hint');
  }
  (input || hint).focus();
}
function requestNetwork(op, id = '', value = '', inline = false) {
  if (!networkReady()) {
    if (!inline && dialog.open) fieldError('本机服务尚未就绪，请稍后重试。');
    return;
  }
  const requestID = `${Date.now()}-${++requestSerial}`;
  if (inline) changes.set(requestID, op);
  else {
    if (!editor || !dialog.open || editor.pending) return;
    editor.pending = {requestID, op};
    clearFieldError();
    if (op === 'vpsGet') $('#vpsInfo').textContent = '正在读取…';
    else if (op !== 'showToken' && op !== 'generateToken') {
      all('dialog input,dialog button:not([data-action=close])').forEach(el => el.disabled = true);
    }
  }
  post(op, id, typeof value === 'object' ? JSON.stringify(value) : value, {requestID});
}
function setTokenVisible(visible) {
  $('#secret').type = visible ? 'text' : 'password';
  $('[data-action=showToken]').textContent = visible ? '隐藏密钥' : '显示密钥';
}
window.airclipClearSecrets = () => {
  if (!$('#secret')) return;
  $('#secret').value = '';
  delete $('#secret').dataset.edited;
  setTokenVisible(false);
  if (editor?.mode === 'server' && editor.pending?.op !== 'server') editor.pending = null;
};
function editServer() {
  sessionSave = null;
  openEditor('服务器与共享密钥', 'server',
    field('serverURL','服务器地址',s.network.serverURL,'placeholder="留空时仅使用局域网" spellcheck="false"') +
    field('secret','共享密钥','','type="password" placeholder="留空保持原值" spellcheck="false"') +
    `<div class="actions inline">${btn('showToken','显示密钥')}${btn('generateToken','随机生成')}</div>
     <p>新密钥保存后才会生效。更换密钥将切换设备组，其他设备也需更新。</p>` +
    check('disconnected','完全断开服务器',s.network.disconnected,'保留配置，局域网仍可使用。'), 'saveServer','保存连接设置');
  $('#secret').oninput = e => {
    e.target.dataset.edited = '1';
    editor.pending = null;
  };
}
function validServer(url) {
  if (!url) return true;
  const host = /^https?:\/\/([^/]+)/i.exec(url)?.[1];
  if (!host || host.includes('@') || host.endsWith(':') || /[?#\\\s]/.test(url)) return false;
  try {
    const parsed = new URL(url);
    return !!parsed.hostname && parsed.port !== '0';
  } catch { return false; }
}
function saveServer() {
  const serverURL = $('#serverURL').value.trim(), secret = $('#secret');
  if (!validServer(serverURL)) return $('#hint').textContent = '请输入 HTTP 或 HTTPS 服务器地址，可含子路径，不含账号、查询或片段。';
  const token = secret.dataset.edited ? secret.value.trim() : '';
  requestNetwork('server', '', {serverURL, token, disconnected:$('#disconnected').checked});
}
function editVps() {
  if (!s.network.serverURL || s.network.disconnected) return toast('请先配置并恢复服务器连接。', true);
  openEditor('服务器暂存限额', 'vps', `<p>${esc(s.network.serverURL)}</p>
    <div class="actions inline">${btn('vpsGet','读取设置','refresh')}</div><p id="vpsInfo" role="status">读取服务器设置后可修改。</p>` +
    field('mb','单文件上限（MB）','','type="number" min="50" step="1" disabled') +
    field('hours','保留时间（小时）','','type="number" min="1" step="1" disabled') +
    '<p>缩短保留时间可能清理已过期的文件。</p>', 'vpsSet','应用到服务器');
  $('[data-action=vpsSet]').disabled = true;
}
function saveVps() {
  if (!editor?.read || !s.network.serverURL || s.network.disconnected) return;
  const mb = $('#mb').valueAsNumber, hours = $('#hours').valueAsNumber;
  // Go stores the limit in bytes and the retention as a time.Duration (ns).
  if (!Number.isSafeInteger(mb) || mb < 50 || mb > 8796093022207) return $('#hint').textContent = '单文件上限须为至少 50 MB 的有效整数。';
  if (!Number.isSafeInteger(hours) || hours < 1 || hours > 2562047) return $('#hint').textContent = '保留时间须为至少 1 小时的有效整数。';
  editor.expected = {mb, hours};
  requestNetwork('vpsSet','',editor.expected);
}
function editThreads() {
  openEditor('公网大文件并发上限','threads', field('threads','并发线程数',s.network.relayMaxThreads || 6,
    'type="range" min="1" max="12" step="1"') + '<output for="threads" id="threadValue"></output><p>建议上限为 6 个线程。当前 Mac 仅保存设置。</p>', 'saveThreads','保存到本机');
  const slider = $('#threads');
  slider.oninput = () => $('#threadValue').textContent = slider.value + ' 个线程';
  slider.oninput();
}
function editPeer(mode, id) {
  const d = s.devices.find(d => d.id === id && !d.hidden);
  if (!d || !networkReady()) return;
  const info = `<p>${esc(nameOf(d))} · ${esc(id)}</p>`;
  if (mode === 'manual') return openEditor('手动地址',mode,info +
    field('address','对方的局域网 IP 和端口',d.address,'placeholder="10.0.0.2:18443" spellcheck="false"') +
    '<p>仅保存在本机，留空清除。连接时仍会核对设备指纹。</p>', 'saveAddress','保存地址',d);
  const mask = d.policyMask || (s.network.sendLANOnly ? 1 : 7);
  const summary = d.conflict ? `<p class="warn policy-summary">本机使用${maskName(mask)}，对方使用${maskName(d.conflict)}。</p>
    <div class="actions inline">${btn('useLocal','采用本机设置')}${btn('useRemote','采用对方设置')}</div>` :
    `<p class="policy-summary">${d.policyMask ? d.pending ? '本机已生效 · 待同步' : '已单独设置' : '当前跟随默认设置'}</p>`;
  openEditor(d.conflict ? '裁决通道冲突' : '双向传输通道',mode,info + summary +
    channels.map((name,i) => check('channel' + i,name,mask & (1 << i))).join('') +
    '<p>保存后按所选通道双向同步。Mac 优先使用局域网直连，可尝试 P2P 直连。勾选公网中转后，仍需在等待时手动选择公网暂存才会上传本批内容，在线优先中转，离线暂存。</p>',
    'savePolicy', d.conflict ? '确认并同步' : '保存通道',d);
}
function validAddress(address) {
  if (!address) return true;
  const pair = /^(\[[^\]]+\]|(?:\d{1,3}\.){3}\d{1,3}):(\d+)$/.exec(address);
  if (!pair || +pair[2] < 1 || +pair[2] > 65535) return false;
  const host = pair[1];
  if (!host.startsWith('[')) return host.split('.').every(n => String(+n) === n && +n <= 255);
  try { return new URL(`http://${host.replace(/%[^\]]+\]/,']')}`).hostname.startsWith('['); } catch { return false; }
}
function savePeer() {
  const d = editor.peer, current = s.devices.find(peer => peer.id === d.id && !peer.hidden);
  const manual = editor.mode === 'manual';
  const fields = manual ? ['address'] : ['policyMask','conflict'];
  if (!current || fields.some(k => current[k] !== d[k])) return $('#hint').textContent = '设备设置已变化，请重新打开。';
  if (manual) {
    const address = $('#address').value.trim();
    if (!validAddress(address)) return $('#hint').textContent = '请输入有效 IP 和端口，例如 10.0.0.2:18443 或 [::1]:18443。';
    return requestNetwork('address',d.id,{address});
  }
  const mask = channels.reduce((mask,_,i) => mask | (+$('#channel' + i).checked << i),0);
  if (!mask) return $('#hint').textContent = '请至少保留一个通道。';
  if (!s.network.serverURL && !(mask & 1)) return $('#hint').textContent = '未配置服务器时须保留局域网直连。';
  requestNetwork(d.conflict ? 'resolve' : 'route',d.id,{mask});
}
window.airclipNetworkResult = result => {
  const {op, requestID, error, token, mb, hours} = result;
  // Swift publishes a changed connection before acknowledging the save.
  // Its editor is already closed, but the matching success still matters.
  if (requestID && sessionSave?.requestID === requestID && sessionSave.op === op) {
    sessionSave = null;
    if (!error && !dialog.open && result.session === s.network?.session && result.groupEpoch === s.network?.groupEpoch) {
      toast(op === 'rename' ? '设备名称已保存' : '连接设置已保存');
    }
    return;
  }
  if (changes.has(requestID) && changes.get(requestID) === op) {
    changes.delete(requestID);
    if (error) toast(error,true);
    return;
  }
  if (!dialog.open || !editor?.pending || editor.pending.requestID !== requestID || editor.pending.op !== op ||
      result.session !== s.network.session || result.groupEpoch !== s.network.groupEpoch) return;
  editor.pending = null;
  if (error) {
    all('dialog input,dialog button').forEach(el => el.disabled = false);
    if (editor.mode === 'vps') {
      editor.read = false;
      all('#mb,#hours,[data-action=vpsSet]').forEach(el => el.disabled = true);
      $('#vpsInfo').textContent = '请重新读取服务器设置。';
    }
    return fieldError(error, op === 'rename' || op === 'alias' ? 'deviceName' : '');
  }
  if (op === 'showToken' || op === 'generateToken') {
    $('#secret').value = token || '';
    $('#secret').dataset.edited = op === 'generateToken' ? '1' : '';
    return setTokenVisible(true);
  }
  if (op === 'vpsGet') {
    editor.read = true;
    $('#mb').value = mb;
    $('#hours').value = hours;
    $('#vpsInfo').textContent = result.totalBytes > 0 ? `服务器总容量 ${bytes(result.totalBytes)}` : '已读取服务器设置。';
    all('#mb,#hours,[data-action=vpsSet]').forEach(el => el.disabled = false);
    return;
  }
  if (op === 'vpsSet' && (editor.expected.mb !== mb || editor.expected.hours !== hours)) {
    editor.read = false;
    $('[data-action=vpsGet]').disabled = false;
    return $('#hint').textContent = '服务器返回值与提交值不一致，请重新读取。';
  }
  if (op === 'server') window.airclipClearSecrets();
  const restart = op === 'limits' && $('#lanPort').valueAsNumber !== s.activePort;
  dialog.close();
  toast(op === 'vpsSet' ? '服务器限额已更新' : restart ? '设置已保存，端口更改将在重启 AirClip 后生效' : '设置已保存');
};
function editSendKeys() {
  const flags = ['Ctrl', 'Shift', 'Option', 'Cmd'];
  const combinations = Array.from({length: 15}, (_, i) =>
    flags.filter((_, bit) => ((i + 1) & (1 << bit))).join('+')).filter(key => key !== 'Shift');
  const keys = [...'ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789', ...Array.from({length: 12}, (_, i) => `F${i + 1}`)];
  const options = (choices, selected) => choices.map(name =>
    `<option value="${name}"${selected === name ? ' selected' : ''}>${name || '停用'}</option>`).join('');
  function row(id, title, current, suggested) {
    const parts = (current || '').split('+');
    const key = parts.pop() || suggested;
    return `<h3>${title}</h3><div class="row">
      <select id="${id}Modifiers" aria-label="${title}的修饰键">${options(['', ...combinations], parts.join('+'))}</select>
      <select id="${id}" aria-label="${title}的主键">${options(keys, key)}</select>
      ${btn('save-' + id, '保存', '', 'primary')}</div><p role="status" id="${id}Status"></p>`;
  }
  modal('全局发送快捷键', '<p>关窗后仍有效，按下即发送到当前设备。按美式键盘键位选择，修饰键选「停用」即可关闭。</p>' +
    row('filesKey', '发送 Finder 选中的文件', s.filesKey, 'S') +
    '<p>首次使用请允许自动化访问 Finder。未选中文件时不会发送剪贴板。</p>' +
    row('clipboardKey', '发送剪贴板', s.clipboardKey, 'V'), 'sendKeys',
    `<p role="alert" id="keyError">${esc(s.keysError || '')}</p>`);
}
// The snapshot owns outstanding conflicts. A receipt only describes one row.
function showKeyErrors() {
  let summary = s.keysError || '';
  for (const id of ['filesKey', 'clipboardKey']) {
    const error = $('#' + id + 'Status').dataset.error;
    if (error) summary = summary.replace(error, ''); // already shown inline
  }
  const alert = $('#keyError');
  if (alert.textContent !== summary.trim()) alert.textContent = summary.trim();
}
function keyStatus(id, text, pending = false, error = '') {
  const status = $('#' + id + 'Status');
  status.dataset.pending = pending ? 'true' : '';
  status.dataset.error = error;
  status.textContent = text;
  showKeyErrors();
}
window.airclipKeyResult = (id, error) => {
  if (!dialog.open || dialog.dataset.mode !== 'sendKeys' || !$('#' + id + 'Status')?.dataset.pending) return;
  keyStatus(id, error || '已保存，立即生效', false, error);
};
function editKeys() {
  const active = (s.dragKey || 'ctrl+shift').split('+');
  const checks = Object.entries(modifiers).map(([id, title]) => check(id, title, active.includes(id)));
  modal('触发组合键', checks.join(''), 'keys', `<p id="hint" role="alert"></p>${btn('saveKeys', '保存组合键', '', 'primary')}`);
}
function enableControls(root) {
  if (!s.ready) root.querySelectorAll('[data-action=rename],[data-action=pairURI],[data-action=manageDevice],[data-action=restore],[data-action=select],[data-action=default]').forEach(b => b.disabled = true);
  if (!s.ready) root.querySelectorAll('[data-action=refresh],[data-action=directory],[data-action=open],[data-action=import],[data-action=retry],[data-toggle=auto],[data-action=clean],[data-action=limits],[data-action=batchMode],[data-action=singleImageMode]').forEach(button => button.disabled = true);
}
function render() {
  const failed = !s.ready && s.error;
  const banner = failed ? `<div class="row error"><span class="grow">${esc(s.message || '服务未运行')}</span>${btn('restart', '重新启动', 'refresh')}</div>` : '';
  section.setAttribute('aria-busy', !s.ready && !s.error);
  section.classList.toggle('dashboard', page === 0);
  const checking = s.dropCheckID ? `<div class="row wait" role="status"><span class="grow cut">正在检查文件</span>${command('cancelDropCheck', s.dropCheckID, '取消检查')}</div>` : '';
  const waiting = s.waitID ? `<div class="row wait" role="status"><span class="grow cut">等待 ${esc(s.waitingFor)} 响应 · 最多 15 秒</span>${command('cancelWait', s.waitID, '取消等待')}</div>` : '';
  const restore = rememberSetting();
  const scroll = main.scrollTop;
  const invitation = (page !== 1 || tab !== 0) && inviteGroups().length ?
    `<div class="row wait" role="status"><span class="grow">有待收内容，请尽快确认</span>${btn('invitations', '查看收件', 'inbox')}</div>` : '';
  section.innerHTML = banner + invitation + checking + waiting + [home, transfers, devices, settings][page]();
  main.scrollTop = scroll;
  enableControls(section);
  restore?.();
  all('nav button').forEach((b, i) => {
    if (page === i) b.setAttribute('aria-current', 'page');
    else b.removeAttribute('aria-current');
  });
  $('.count').textContent = s.tasks.filter(isLive).length || '';
}
function navigate(next, filter = 0, record = '') {
  if (dialog.open) dialog.close();
  if (next !== 2) showArchived = false;
  page = next;
  tab = filter;
  highlighted = record;
  detail = '';
  selected.clear();
  render();
  main.scrollTop = 0;
}
function action({action: op, id, value, revision}) {
  if (!s) return;
  if (/^nav[0-3]$/.test(op)) return navigate(Number(op[3]));
  if (/^tab[0-2]$/.test(op)) return navigate(1, Number(op[3]));
  switch (op) {
    case 'menu': return collapse(!document.body.classList.contains('compact'));
    case 'jump': {
      const title = $('#group' + id);
      title.focus({preventScroll:true});
      return title.scrollIntoView({block:'start'});
    }
    case 'editServer': return editServer();
    case 'showToken': {
      const secret = $('#secret');
      if (editor.pending?.op === 'generateToken') editor.pending = null;
      if (secret.value || secret.type === 'text') return setTokenVisible(secret.type !== 'text');
      return requestNetwork(op);
    }
    case 'generateToken':
      if (editor.pending?.op === 'showToken') editor.pending = null;
      return requestNetwork(op);
    case 'saveServer': return saveServer();
    case 'disconnect': case 'reconnect': return requestNetwork(op,'','',true);
    case 'threads': return editThreads();
    case 'saveThreads': return requestNetwork('threads','',$('#threads').value);
    case 'editVps': return editVps();
    case 'vpsGet':
      editor.read = false;
      all('#mb,#hours,[data-action=vpsSet]').forEach(el => el.disabled = true);
      return requestNetwork(op);
    case 'vpsSet': return saveVps();
    case 'manual': case 'policy': return editPeer(op,id);
    case 'useLocal': case 'useRemote': {
      const mask = op === 'useLocal' ? editor.peer.policyMask : editor.peer.conflict;
      return channels.forEach((_,i) => $('#channel' + i).checked = !!(mask & (1 << i)));
    }
    case 'saveAddress': case 'savePolicy': return savePeer();
    case 'accent':
      if (!Object.hasOwn(macAccents, value)) return;
      s.accent = value;
      updateTheme();
      all('[data-action=accent]').forEach(b => b.setAttribute('aria-pressed', b.dataset.value === value));
      return post('accent', '', value);
    case 'invitations': case 'live': return navigate(1);
    case 'refreshRelay':
      if (page === 1 && tab === 0 && relayConnected()) post(op);
      return;
    case 'revokeRelay':
      if (page !== 1 || tab !== 0 || !relayConnected() || !s.relayOutgoing?.some(item => item.id === id && canRevoke(item))) {
        return toast('暂存已变化或过期，请刷新。');
      }
      return post(op, id); // Opens a native confirmation for this handle only.
    case 'receiveRelay': case 'ignoreRelay': {
      if (page !== 1 || tab !== 0 || !inviteGroups().some(group => group[0].id === id)) {
        return toast('邀请已变化，请查看当前收件。');
      }
      return post(op, id);
    }
    case 'recent': return navigate(1, 2);
    case 'close':
      if (editor?.mode === 'server') window.airclipClearSecrets();
      return dialog.close();
    case 'showArchived': showArchived = !showArchived; return render();
    case 'rename': return editDevice();
    case 'manageDevice': return editDevice(id);
    case 'saveName': {
      const text = $('#deviceName').value.trim();
      if ((!text && !id) || [...text].length > 48 || /[\x00-\x1f\x7f]|airclip:\/\/pair/i.test(text)) {
        return fieldError('请检查名称，最多 48 个字符，本机名称不能为空。','deviceName');
      }
      return requestNetwork(id ? 'alias' : 'rename', id, text);
    }
    case 'pin': case 'unpin': dialog.close(); return post(op, id);
    case 'hide': case 'remove': return confirmDevice(op, id);
    case 'confirmDevice': {
      const mode = dialog.dataset.mode;
      dialog.close();
      const peer = s.devices.find(d => d.id === id && !d.hidden);
      if (!peer || (mode === 'remove' && onlinePeer(peer))) return toast('设备状态已变化，请重新确认。', true);
      if (mode === 'hide' || mode === 'remove') post(mode, id);
      return;
    }
    case 'cancelPhone':
      if (networkReady() && s.phonePullBusy && id && id === s.pullRequest) post(op, id);
      return;
    case 'choosePhone':
      if (!dialog.open && networkReady() && !s.phonePullBusy) {
        modal('拉取剪贴板', `<div id="phoneChoices">${phoneChoices()}</div>`, 'phone', btn('refresh', '重新探测', 'radar'));
      }
      return;
    case 'pullDefault':
    case 'pullPhone':
    case 'defaultPull': {
      if (!networkReady() || s.phonePullBusy || value !== String(phoneRevision)) return;
      const useDefault = op === 'pullDefault';
      if (useDefault ? dialog.open || page !== 0 : !dialog.open || dialog.dataset.mode !== 'phone') return;
      const phone = useDefault ? savedPhone() : s.devices.find(d => d.id === id);
      if (op === 'defaultPull') {
        const expectedPull = s.defaultPull || '';
        if (id === expectedPull || (id !== '' && (!canPull(phone) || !phone.canDefaultPull))) return;
        dialog.close();
        return post(op, id, '', {expectedPull, pullKey: id ? phone.pullKey : ''});
      }
      if (!canPull(phone)) return;
      if (!useDefault) dialog.close();
      return post('pullPhone', phone.id, '', {pullKey: phone.pullKey, useDefault});
    }
    case 'target':
      if (!s.devices.some(candidate)) return navigate(2);
      return modal('选择发送目标', `<div id="targets">${deviceList()}</div>`, 'target', btn('nav2', '管理与配对设备', 'devices'));
    case 'detail':
    case 'back':
      page = 1;
      tab = 0;
      detail = op === 'back' ? '' : id;
      selected.clear();
      main.scrollTop = 0;
      return render();
    case 'all': {
      const keys = taskRows().filter(g => g.some(selectable)).map(rowID);
      if (selected.size === keys.length) selected.clear();
      else keys.forEach(key => selected.add(key));
      return render();
    }
    case 'bulkPause': return bulkControl('pause');
    case 'bulkResume': return bulkControl('resume');
    case 'bulkCancel': return bulkControl('cancel');
    case 'confirmBulkCancel': {
      dialog.close();
      const selections = JSON.parse(value);
      if (selections.some(g => g.ids.some(id => !s.tasks.some(t => t.ID === id && canControl(t, 'cancel'))))) {
        return toast('任务状态已变化，请重新选择');
      }
      return sendSelections('cancel', selections);
    }
    case 'clear': return post('clear', id, value, {historyRevision:revision});
    case 'cancel':
      return modal('取消这次传输？', '<p>发送原件和已完成的文件会保留。</p>', 'cancel',
        `<div class="actions">${btn('close', '继续传输')}${command('confirmCancel', id, '取消传输', '', 'danger')}</div>`);
    case 'confirmCancel':
      dialog.close();
      if (!s.tasks.some(t => t.ID === id && canControl(t, 'cancel'))) return toast('任务状态已变化，无法取消');
      return post('cancel', id);
    case 'limits': return editLimits();
    case 'saveLimits': {
      const data = {};
      for (const [key, label, min, max] of limits) {
        const n = $('#' + key).valueAsNumber;
        if (!Number.isInteger(n) || n < min || n > max) return fieldError(`${label}请输入 ${min}–${max} 的整数`,key);
        data[key] = n;
      }
      return requestNetwork('limits', '', data);
    }
    case 'editSendKeys': return editSendKeys();
    case 'save-filesKey':
    case 'save-clipboardKey': {
      const binding = op.slice(5);
      const prefix = $('#' + binding + 'Modifiers').value;
      const key = prefix ? prefix + '+' + $('#' + binding).value : '';
      keyStatus(binding, '正在保存…', true);
      return post('sendKey', binding, key);
    }
    case 'keys': return editKeys();
    case 'saveKeys': {
      const keys = Object.keys(modifiers).filter(k => $('#' + k).checked);
      if (!keys.length) { $('#hint').textContent = '请至少选择一个修饰键'; return; }
      dialog.close();
      return post('dragKey', '', keys.join('+'));
    }
    case 'select': if (dialog.open) dialog.close(); break;
  }
  post(op, id, value);
}
document.addEventListener('click', event => {
  const button = event.target.closest('button[data-action]');
  if (button && !button.disabled) {
    if (button.matches('[data-action=receiveRelay],[data-action=ignoreRelay]')) {
      button.closest('.invitation')?.querySelectorAll('button').forEach(b => b.disabled = true);
    }
    action(button.dataset);
  }
});
document.addEventListener('change', ({target}) => {
  const binding = /^(filesKey|clipboardKey)(?:Modifiers)?$/.exec(target.id);
  if (binding) keyStatus(binding[1], '尚未保存');
  if (target.dataset.task) {
    if (target.checked) selected.add(target.dataset.task);
    else selected.delete(target.dataset.task);
    return render();
  }
  if (target.dataset.toggle) {
    if (target.dataset.toggle === 'lanOnly') requestNetwork('lanOnly','',target.checked,true);
    else post(target.dataset.toggle, '', target.checked);
    // The host owns the setting, including approval and permission failures.
    target.checked = !target.checked;
  }
});
document.ondragover = document.ondrop = event => event.preventDefault();
window.airclipDrag = on => {
  const target = s && currentDevice();
  const overlay = $('#drag');
  overlay.hidden = !on || !target;
  overlay.textContent = overlay.hidden ? '' : `松开发送至 ${nameOf(target)} · ${target.id.slice(-6)}`;
};

// A tick may update speed and progress several times a second. Keep controls,
// scrolling, keyboard focus and any in-progress dialog intact on those ticks.
const systemTheme = matchMedia('(prefers-color-scheme: dark)');
function updateTheme() {
  const theme = s?.theme || 'system';
  const dark = theme === 'dark' || (theme === 'system' && systemTheme.matches);
  document.documentElement.classList.toggle('dark', dark);
  const colors = Object.hasOwn(macAccents, s?.accent) ? macAccents[s.accent] : macAccents.indigo;
  document.documentElement.style.setProperty('--accent', colors[dark ? 1 : 2]);
}
systemTheme.onchange = updateTheme;
updateTheme();
// Swift dictionaries have no guaranteed key order. Compare fields by name.
function sameData(a, b) {
  if (a === b) return true;
  if (!a || !b || typeof a !== 'object' || typeof b !== 'object') return false;
  const keys = Object.keys(a);
  return keys.length === Object.keys(b).length && keys.every(key => sameData(a[key], b[key]));
}
function viewData(data) {
  const {tasks, records, notice, message, page: request, ...info} = data;
  const jobs = tasks.map(({Bytes, Speed, Note, IdleSeconds, ...identity}) => identity);
  return [info, data.ready ? '' : message, page < 2 ? records : null, page < 2 ? jobs : tasks.length];
}
window.airclipUpdate = snapshot => {
  const previous = s;
  s = {...snapshot, devices: snapshot.devices || [], tasks: snapshot.tasks || [], records: snapshot.records || []};
  const changedGroup = previous?.network?.groupEpoch !== s.network?.groupEpoch;
  const changedSession = changedGroup || ['serverURL','disconnected','session'].some(k => previous?.network?.[k] !== s.network?.[k]);
  const phonesChanged = changedSession || previous?.network?.deviceID !== s.network?.deviceID ||
    ['devices', 'defaultPull', 'phonePullBusy', 'ready'].some(key => !sameData(previous?.[key], s[key]));
  if (phonesChanged) phoneRevision++;
  if (changedSession || !s.ready) {
    changes.clear();
    if (!s.ready) sessionSave = null;
    else if (dialog.open && ['server','rename'].includes(editor?.pending?.op)) sessionSave = editor.pending;
    if (dialog.open && (editor || dialog.dataset.mode === 'phone' || changedGroup && ['device','hide','remove','target'].includes(dialog.dataset.mode))) {
      window.airclipClearSecrets();
      dialog.close();
    }
  }
  if (!Object.hasOwn(macAccents, s.accent)) s.accent = 'indigo';
  updateTheme();
  if (s.message && s.notice !== lastNotice) toast(s.message, s.error);
  lastNotice = s.notice;
  if (s.page === 'settings') return navigate(3);
  if (s.page === 'transfers') return navigate(1);
  if (s.page?.startsWith('record:')) {
    const record = s.records.find(r => r.ID === s.page.slice(7));
    if (!record) {
      navigate(1);
      return toast('未找到这条传输记录，可能已清除');
    }
    navigate(1, record.Sending ? 1 : 2, record.ID);
    return $('.record[aria-current]')?.scrollIntoView({block: 'center'});
  }
  if (dialog.open && dialog.dataset.mode === 'sendKeys' && previous?.keysError !== s.keysError) showKeyErrors();
  if (phonesChanged && dialog.open && dialog.dataset.mode === 'phone') {
    const old = new Map(previous.devices.map(d => [d.id, d]));
    const identityChanged = s.devices.some(d => old.has(d.id) &&
      (old.get(d.id).pullKey !== d.pullKey || old.get(d.id).pullChanged !== d.pullChanged));
    if (!networkReady() || s.phonePullBusy || identityChanged || previous.defaultPull !== s.defaultPull ||
        previous.network.deviceID !== s.network.deviceID) dialog.close();
    else $('#phoneChoices').innerHTML = phoneChoices();
  }
  if (previous && dialog.open && dialog.dataset.mode === 'target' &&
      ['devices', 'target', 'defaultTarget', 'ready'].some(key => !sameData(previous[key], s[key]))) {
    $('#targets').innerHTML = deviceList();
    enableControls(dialog);
  }
  if (!previous || !sameData(viewData(previous), viewData(s))) return render();
  if (!$('#live') || sameData(previous.tasks, s.tasks)) return;
  const rows = taskRows();
  all('#live .task').forEach((node, i) => {
    node.querySelector('.task-progress').innerHTML = taskProgress(taskSummary(rows[i]));
  });
};
post('ready');
