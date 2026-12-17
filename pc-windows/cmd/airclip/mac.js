// The host sends display data only. File URLs, pairing data and pasteboard
// contents stay in the native process. Actions refer to opaque host IDs.
const main = $('main'), section = $('section'), dialog = $('dialog');
const tabs = ['正在传输', '已发送', '已接收'];
const modifiers = {ctrl: 'Control', shift: 'Shift', option: 'Option', cmd: 'Command'};
Object.assign(icons, {
  pause: 'M8 5v14M16 5v14', play: 'M6 4l13 8-13 8Z',
  copy: 'M9 9h12v12H9zM15 5V3H3v12h2', plus: 'M5 12h14M12 5v14',
});
$('nav').innerHTML = navigation(['首页', '传输', '设备', '设置']);
let s, page = 0, tab = 0, lastNotice, toastTimer;
function post(op, id = '', value = '') {
  window.webkit.messageHandlers.airclip.postMessage({op, id, value: String(value)});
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
const isLive = t => t.State === 'running' || t.State === 'paused';
const locallyPaused = t => t.LocalPaused ?? (t.State === 'paused' && !t.RemotePaused);
function canControl(t, op, whole) {
  if (!isLive(t)) return false;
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
  const both = summary.active.filter(x => x.LocalPaused && x.RemotePaused).length;
  if (both) summary.state = both === summary.active.length ? '双方已暂停' : '部分任务双方已暂停';
  return summary;
}
function taskRow(group) {
  const {t, done, size, pct, state, active} = taskSummary(group);
  const many = !detail && t.Batch && (t.Total > 1 || group.length > 1);
  const name = t.Name + (many ? ` 等 ${Math.max(t.Total || 0, group.length)} 个文件` : '');
  const key = rowID(group);
  const select = page ? `<input type="checkbox" data-task="${esc(key)}" aria-label="选择 ${esc(name)}" ${selected.has(key) ? 'checked' : ''} ${active.length ? '' : 'disabled'}>` : '';
  const pause = canControl(t, 'resume', false) ? command('resume', t.ID, t.RemotePaused ? '解除本机暂停' : '继续', 'play') :
    canControl(t, 'pause', false) ? command('pause', t.ID, '暂停', 'pause') : '';
  const controls = many ? command('detail', t.Batch, '详情') : !isLive(t) ? '' :
    pause + (t.Cancellable ? command('cancel', t.ID, '取消传输', 'close') : '');
  return `<article class="task">
    <div class="row">${select}${documentIcon(t.Name)}<div class="grow">
      <h3 class="cut" title="${esc(name)}">${esc(name)}</h3>
      <p class="cut">${t.Sending ? '发送至' : '来自'} ${esc(t.Peer)}${page ? ` · ${esc(route(active[0]?.Route || t.Route))}` : ''}</p></div>
      <div class="actions">${controls}</div></div>
    <div role="progressbar" aria-label="传输进度" aria-valuenow="${pct}" class="track"><i style="width:${pct}%"></i></div>
    <div class="row sub"><strong>${pct}%</strong><span class="grow">${bytes(done)} / ${bytes(size)}</span><span>${state}</span></div>
  </article>`;
}
function recordRow(r, mini = false) {
  const {time, peer} = recordDetails(r, !mini);
  const channel = r.Route ? route(r.Route) : r.State === 'success' ? '未知通道' : '未连接';
  const result = r.ClipboardFailed ? '<strong class="warn">已接收，复制失败</strong>' : r.State === 'failed' ? '<strong class="danger">失败</strong>' :
    r.State === 'cancelled' ? '已取消' : '已完成';
  const action = (op, label, key) => command(op, r.ID, label, mini ? key : '');
  const controls = (r.CanOpen && !mini ? action('openFile', '打开文件') : '') +
    (r.CanOpen ? action('reveal', '在 Finder 中显示', 'folder') : '') +
    (r.CanCopy ? action('copy', '重新复制', 'copy') : '') +
    (r.CanRetry && !mini ? action('retry', '重试') : '') +
    (r.State === 'failed' && !mini ? action('dismiss', '移除') : '');
  return `<article class="row record" ${!mini && highlighted === r.ID ? 'aria-current="true"' : ''}>${documentIcon(r.Name)}<div class="grow">
    <h3 class="cut" title="${esc(r.Name)}">${esc(r.Name)}</h3><p class="cut">${peer} · ${r.Size < 0 ? '大小未知' : bytes(r.Size)}</p>
    ${mini ? '' : `<p>${time} · ${esc(channel)} · ${result}</p>${r.Note ? `<p>${esc(r.Note)}</p>` : ''}`}</div>
    ${mini ? time : ''}${controls ? `<div class="actions">${controls}</div>` : ''}</article>`;
}
function liveTasks() {
  return taskRows().map(taskRow).join('') || empty('transfer', '暂无正在传输的任务');
}
// Only explicitly pinned offline peers belong in quick lists. The current
// destination is resolved separately so an offline send never falls back.
const candidate = d => !d.hidden && (d.available || d.keep);
const currentDevice = () => s.devices.find(d => !d.hidden && d.id === s.target);
function connection(device) {
  const online = device?.available && s.lanReady && s.ready;
  const name = device ? nameOf(device) : s.devices.length ? '选择目标设备' : '尚未配对设备';
  const presence = !s.ready ? (s.error ? '服务已停止' : '正在启动') : !s.lanReady ? '局域网不可用' :
    online ? '局域网在线' : device ? '设备离线' : s.devices.length ? '待选择' : '待配对';
  const blocked = device?.mask === 0 && s.ready && s.lanReady;
  const hint = blocked ? `${esc(device.blockedReason)} · ${esc(device.id.slice(-6))}` : !device ? (s.devices.length ? '点击选择接收设备' : '首次使用可扫码配对，已有设备组请导入') :
    (online ? `${s.defaultTarget === device.id ? '默认发送目标' : '本次发送目标'} · ${esc(device.id.slice(-6))}` :
      s.lanReady && s.ready ? `仅等待此设备上线 · 最多 15 秒 · ${esc(device.id.slice(-6))}` : '请检查局域网连接');
  return `<div class="connection">
    <div class="bar"><span class="presence ${blocked ? 'warn' : online ? 'good' : 'sub'}"><i class="dot"></i>${presence}</span>${btn('refresh', '探测', 'radar')}</div>
    <button class="target" data-action="target"><span class="cut" title="${esc(name)}">${esc(name)}</span>${svg('down')}</button>
    <p>${hint}</p>
    <div class="row channel">${svg('route')}<span class="grow">传输通道</span><small>${blocked ? '无可用通道' : '局域网直连'}</small></div>
  </div>`;
}
function home() {
  const liveCount = s.tasks.filter(isLive).length;
  const device = currentDevice();
  const ready = s.ready && s.lanReady && !!device;
  const recent = s.records.filter(r => !r.Sending && r.State === 'success').slice(0, 3);
  const status = s.ready && s.lanReady ? pill('接收已开启', 'good') : pill(s.ready ? '局域网不可用' : s.error ? '接收已停止' : '正在启动', 'warn');
  const card = (action, icon, tone, title, hint) => {
    const transfer = action === 'picker' || action === 'push';
    const attrs = action === 'dropzone' ? 'id="drop" title="从 Finder 拖入，或点击打开投递浮窗"' : '';
    return `<button class="quick" ${attrs} data-action="${action}" ${transfer ? `data-id="${esc(s.target)}" ${ready ? '' : 'disabled'}` : ''}>
      <span class="${tone}">${svg(icon)}</span><strong>${title}</strong><small class="cut" title="${esc(hint)}">${esc(hint)}</small></button>`;
  };
  return `<header><h1>AirClip</h1><small class="grow cut" title="${esc(s.name)}">${esc(s.name)}</small>${status}</header>
    <div class="home"><div>${connection(device)}
      ${heading('发送文件', btn(s.qrReady ? 'pair' : 'import', s.qrReady ? '扫码配对' : '导入配对', s.qrReady ? 'pair' : 'download'))}
      <div class="grid">${card('picker', 'file', 'good', '选择文件', '多选文件或文件夹（ZIP）')}${card('dropzone', 'upload', 'blue', '拖到这里发送', '从 Finder 拖入')}</div>
      ${heading('剪贴板与收件')}
      <div class="grid">${card('push', 'clip', 'purple', '发送剪贴板', '发送当前剪贴板内容')}${card('open', 'folder', 'accent', '打开接收目录', s.dir)}</div>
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
  return heading(`需要处理 · ${failed.length}`) + `<div class="list task-failures">${failed.map(r =>
    `<article class="row"><div class="grow"><h3 class="cut" title="${esc(r.Name)}">${esc(r.Name)} · ${esc(r.Peer)}</h3>
     <p class="warn">${esc(r.Note || '传输中断')}</p><p>${bytes(r.Bytes || 0)} / ${r.Size < 0 ? '大小未知' : bytes(r.Size)}</p></div>
     <div class="actions">${command('dismiss', r.ID, '移除')}${r.CanRetry ? command('retry', r.ID, '重试') : ''}</div></article>`).join('')}</div>`;
}
function activePanel() {
  const rows = taskRows();
  const failures = detail ? '' : failedTasks();
  if (!rows.length) {
    selected.clear();
    return failures || list(empty('transfer', '暂无正在传输的任务'));
  }
  const keys = new Set(rows.filter(g => g.some(isLive)).map(rowID));
  for (const id of selected) if (!keys.has(id)) selected.delete(id);
  const tools = `<div class="task-tools">${detail ? btn('back', '返回批次') : ''}
    ${btn('all', selected.size === keys.size ? '取消全选' : '全选')}<small>已选 ${selected.size} 项</small>
    ${btn('bulkPause', '暂停')}${btn('bulkResume', selected.size ? '继续' : '全部继续')}${btn('bulkCancel', '取消传输', '', 'danger')}</div>`;
  return failures + tools + `<div id="live" class="list">${rows.map(taskRow).join('')}</div>`;
}
function bulkControl(op) {
  const ids = taskRows().filter(g => selected.has(rowID(g)) || (!selected.size && op === 'resume'))
    .flat().filter(t => canControl(t, op, !detail)).map(t => t.ID);
  if (!ids.length) return toast(!selected.size && op !== 'resume' ? '请先选择任务' : '没有可执行该操作的任务');
  const payload = JSON.stringify({ids, whole: !detail});
  if (op === 'cancel') return modal('取消选中的传输？', '<p>保留发送原件和已完成的文件。</p>', 'cancel',
    `<div class="actions">${btn('close', '继续传输')}<button class="danger" data-action="confirmBulkCancel" data-value="${esc(payload)}">取消传输</button></div>`);
  selected.clear();
  post(op, '', payload);
  render();
}
function transfers() {
  const head = `<header><h1>传输记录</h1>${s.records.length ? btn('clear', '清空记录', 'trash', 'danger') : ''}</header>
    <div class="tabs" role="group" aria-label="传输状态">${tabs.map((title, i) =>
      `<button data-action="tab${i}" aria-pressed="${tab === i}">${title}</button>`).join('')}</div>`;
  if (tab === 0) return head + activePanel();
  const records = s.records.filter(r => r.Sending === (tab === 1));
  return head + list(records.map(r => recordRow(r)).join('') || empty('timer', `暂无${tabs[tab]}记录`));
}
let showArchived = false;
function deviceList(manage = false) {
  const row = d => {
    const current = d.id === s.target, preferred = d.id === s.defaultTarget;
    const select = current ? pill('当前', 'accent', 'check') : command('select', d.id, '选择');
    const actions = d.hidden ? command('restore', d.id, '恢复显示') : select +
      command('default', preferred ? '' : d.id, preferred ? '取消默认' : '设为默认') +
      (manage ? command('manageDevice', d.id, '管理', 'settings') : '');
    return `<div class="row peer">${tile(deviceIcon(d), d.available ? 'good' : 'sub')}
      <div class="grow"><h3 class="cut" title="${esc(nameOf(d))}">${esc(nameOf(d))}</h3>
      <p>${esc(d.platform || '设备')} · ${esc(d.id.slice(-6))} · ${d.hidden ? '已隐藏' : d.available ? (d.mask === 0 ? '在线 · 无可用通道' : '局域网在线') : d.keep ? '离线 · 已保留' : '离线'}</p></div>
      <div class="actions">${actions}</div></div>`;
  };
  const entries = s.devices.filter(candidate), archived = s.devices.filter(d => !candidate(d));
  const manageOld = manage && archived.length ? heading('离线与隐藏', btn('showArchived', showArchived ? '收起' : `管理 (${archived.length})`, 'down')) +
    (showArchived ? list(archived.map(row).join('')) : '') : '';
  const missing = s.defaultTarget && !s.devices.some(d => !d.hidden && d.id === s.defaultTarget);
  return heading('目标设备', btn('refresh', '重新探测', 'radar')) + list(entries.map(row).join('') ||
    empty('devices', archived.length ? '暂无在线设备' : '暂未发现设备，请先配对并连接同一局域网')) + manageOld +
    (missing ? `<div class="bar"><p>未发现默认设备</p>${command('default', '', '取消默认')}</div>` : '');
}
function devices() {
  const pair = s.qrReady ? settingItem('pair', 'pair', 'blue', '扫码配对', '首次使用时，让手机 AirClip 扫描本机二维码') +
    settingItem('pairURI', 'copy', 'purple', '复制本机配对链接', '链接包含设备组密钥，仅分享给自己的设备') : '';
  return `<header><h1>设备管理</h1></header>` + heading('本机') +
    list(`<div class="row">${tile('computer')}<div class="grow"><h3 class="cut">${esc(s.name)}</h3>
      <p>${s.joined ? '已加入设备组' : '本机设备组'} · ${s.lanReady ? '局域网直连' : '局域网不可用'}</p></div>${btn('rename', '改名')}</div>`) +
    deviceList(true) + heading('添加设备') + list(
      settingItem('import', 'download', 'good', '导入已有设备组', '已在 Windows 配对？请导入原设备组，避免覆盖手机配对') + pair);
}
function editDevice(id = '') {
  const d = s.devices.find(d => d.id === id);
  if (id && (!d || d.hidden)) return;
  const options = !d ? '' : `<div class="actions device-options">
    ${command(d.keep ? 'unpin' : 'pin', id, d.keep ? '取消离线保留' : '离线时保留')}
    ${command('hide', id, '隐藏设备', '', 'danger')}
    ${d.available ? '' : command('remove', id, '移除离线记录', '', 'danger')}</div>`;
  const info = d ? `<p>${esc(d.name)} · ${esc(id.slice(-6))}</p>` : '';
  modal(d ? '管理设备' : '本机改名', info +
    field('deviceName', d ? '本机备注' : '设备名称', d ? d.alias || '' : s.name,
      d ? 'placeholder="留空跟随设备名称"' : '') +
    `<p>${d ? '备注仅在此 Mac 上显示' : '更改后，同组设备会看到新名称'}，最多 48 个字符。</p><p id="hint" role="alert"></p>`,
    'device', `<div class="actions">${command('saveName', id, d ? '保存备注' : '保存名称', '', 'primary')}</div>` + options);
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
  modal('端口与缓存', fields + `<p>当前监听端口 ${Number(s.activePort)}。修改端口后请重启 AirClip。</p>`, 'limits',
    `<p id="hint" role="alert"></p>${btn('saveLimits', '保存', '', 'primary')}`);
}
function settings() {
  const keyed = (s.dragKey || 'ctrl+shift').split('+').map(k => modifiers[k]).join(' + ');
  const access = s.permission ? `<div class="row">${tile('check', 'good')}输入监控已授权</div>` :
    settingItem('permission', 'eye', 'purple', '授权输入监控', '在系统设置 › 隐私与安全性 › 输入监控中允许 AirClip，按系统提示重新打开应用');
  const appearance = Object.entries(themes).map(([id, label]) =>
    `<button data-action="theme" data-value="${id}" aria-pressed="${id === s.theme}">${label}</button>`).join('');
  return `<header><h1>设置</h1><small>AirClip ${esc(s.version)}</small></header>` +
    heading('通用') + list(
      toggleItem('autostart', 'startup', 'blue', '登录时启动', s.autostart, '登录 Mac 后自动运行 AirClip') +
      (s.approval ? settingItem('loginSettings', 'settings', 'warn', '批准登录项', '前往系统设置允许 AirClip 登录时启动') : '') +
      toggleItem('auto', 'clip', 'purple', '自动写入剪贴板', s.auto, '仅控制本机收件。同组设备可按通道策略拉取文本、截图和已复制的普通文件（含多选）。')) +
    heading('单张图片写入方式') + modeButtons('singleImageMode', s.singleImageMode || 'bitmap', [['bitmap','图片'],['file','文件引用']]) +
    heading('批量接收写入方式') + modeButtons('batchMode', s.batchMode || 'atomic', [['atomic','整批写入'],['immediate','逐项写入']]) +
    heading('接收与存储') + list(`<div class="row reception">${tile('folder','accent')}<div class="grow"><h3>接收位置</h3><p class="cut">${esc(s.dir)}</p></div>
      <div class="actions">${btn('open', '打开')}${btn('directory', '修改')}</div></div>` +
      settingItem('limits','settings','blue','端口与缓存', `监听 ${s.activePort || '—'}${s.lanPort && s.lanPort !== s.activePort ? ` · 设置 ${s.lanPort}` : ''} · ${s.cacheDays || 7} 天 · ${s.cacheMB || 2048} MiB`) +
      settingItem('clean','trash','warn','清理临时缓存','仅清理一小时前的旧会话，保留已接收文件') +
      settingItem('configuration','folder','sub','打开配置目录', `AirClip ${s.version || ''}`)) +
    heading('快捷发送') + list(settingItem('editSendKeys','key','accent','全局快捷键', s.keysError || `访达选中项 ${s.filesKey || '未设置'} · 剪贴板 ${s.clipboardKey || '未设置'}`)) +
    heading('悬浮投递', btn('dropzone', '打开投递浮窗', 'window')) + list(
      toggleItem('dragEnabled', 'upload', 'blue', '拖动时显示投递浮窗', s.dragEnabled, '拖动时按下组合键，浮窗出现后松开按键。若先按 Control 弹出右键菜单，请先拖动。') +
      settingItem('keys', 'key', 'accent', '触发组合键', keyed) + access) +
    '<p class="note">输入监控用于在拖动期间检测组合键。无需此权限也能手动打开投递浮窗，或直接拖到主窗口、菜单栏图标。</p>' +
    heading('外观') + `<div class="tabs" role="group" aria-label="外观">${appearance}</div>` +
    heading('强调色') + `<div class="tabs options swatches" role="group" aria-label="强调色">${Object.entries(macAccents).map(([key, [name, dark, light]]) =>
      `<button data-action="accent" data-value="${key}" aria-pressed="${key === s.accent}" style="--light:${light};--dark:${dark}"><i aria-hidden="true">${svg('check')}</i>${name}</button>`).join('')}</div>`;
}
// A host update can replace the settings section, including the element
// that showModal() would normally return focus to on close.
function rememberSetting() {
  if (page !== 3 || !section.contains(document.activeElement)) return;
  const {action, toggle, value, id} = document.activeElement.dataset;
  return () => {
    if (page !== 3 || (document.activeElement !== document.body && !dialog.contains(document.activeElement))) return;
    const control = [...section.querySelectorAll('[data-action],[data-toggle]')].find(({dataset: d}) =>
      d.action === action && d.toggle === toggle && d.value === value && d.id === id);
    control?.focus({preventScroll: true});
  };
}
function modal(title, content, action, extra = '') {
  const restore = rememberSetting();
  dialog.onclose = () => {
    if (dialog.open) return;
    restore?.();
    post('modal', '', false);
  };
  dialog.innerHTML = `<div class="bar"><h2 id="title">${title}</h2>${tool('close', '关闭', 'close')}</div>${content}${extra}`;
  dialog.dataset.mode = action;
  enableControls(dialog);
  dialog.showModal();
  post('modal', '', true);
}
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
  const waiting = s.waitID ? `<div class="row wait" role="status"><span class="grow cut">等待 ${esc(s.waitingFor)} 响应 · 最多 15 秒</span>${command('cancelWait', s.waitID, '取消等待')}</div>` : '';
  const restore = rememberSetting();
  section.innerHTML = banner + waiting + [home, transfers, devices, settings][page]();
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
function action({action: op, id, value}) {
  if (!s) return;
  if (/^nav[0-3]$/.test(op)) return navigate(Number(op[3]));
  if (/^tab[0-2]$/.test(op)) return navigate(1, Number(op[3]));
  switch (op) {
    case 'accent':
      if (!Object.hasOwn(macAccents, value)) return;
      s.accent = value;
      updateTheme();
      all('[data-action=accent]').forEach(b => b.setAttribute('aria-pressed', b.dataset.value === value));
      return post('accent', '', value);
    case 'live': return navigate(1);
    case 'recent': return navigate(1, 2);
    case 'close': return dialog.close();
    case 'showArchived': showArchived = !showArchived; return render();
    case 'rename': return editDevice();
    case 'manageDevice': return editDevice(id);
    case 'saveName': {
      const text = $('#deviceName').value.trim();
      if ((!text && !id) || [...text].length > 48 || /[\x00-\x1f\x7f]|airclip:\/\/pair/i.test(text)) {
        $('#hint').textContent = '请检查名称，最多 48 个字符，本机名称不能为空。';
        return;
      }
      dialog.close();
      return post(id ? 'alias' : 'rename', id, text);
    }
    case 'pin': case 'unpin': dialog.close(); return post(op, id);
    case 'hide': case 'remove': return confirmDevice(op, id);
    case 'confirmDevice': {
      const mode = dialog.dataset.mode;
      dialog.close();
      const peer = s.devices.find(d => d.id === id && !d.hidden);
      if (!peer || (mode === 'remove' && peer.available)) return toast('设备状态已变化，请重新确认。', true);
      if (mode === 'hide' || mode === 'remove') post(mode, id);
      return;
    }
    case 'target':
      if (!s.devices.some(candidate)) return navigate(2);
      return modal('选择设备', `<div id="targets">${deviceList()}</div>`, 'target', btn('nav2', '管理与配对设备', 'devices'));
    case 'detail':
    case 'back':
      page = 1;
      tab = 0;
      detail = op === 'back' ? '' : id;
      selected.clear();
      main.scrollTop = 0;
      return render();
    case 'all': {
      const keys = taskRows().filter(g => g.some(isLive)).map(rowID);
      if (selected.size === keys.length) selected.clear();
      else keys.forEach(key => selected.add(key));
      return render();
    }
    case 'bulkPause': return bulkControl('pause');
    case 'bulkResume': return bulkControl('resume');
    case 'bulkCancel': return bulkControl('cancel');
    case 'confirmBulkCancel':
      dialog.close();
      selected.clear();
      post('cancel', '', value);
      return render();
    case 'dismiss':
      return modal('移除失败任务？', '<p>仅移除此条失败记录，发送原件和已完成的文件会保留。</p>', 'dismiss',
        `<div class="actions">${btn('close', '保留')}${command('confirmDismiss', id, '移除', '', 'danger')}</div>`);
    case 'confirmDismiss': dialog.close(); return post('dismiss', id);
    case 'cancel':
      return modal('取消这次传输？', '<p>发送原件和已完成的文件会保留。</p>', 'cancel',
        `<div class="actions">${btn('close', '继续传输')}${command('confirmCancel', id, '取消传输', '', 'danger')}</div>`);
    case 'confirmCancel': dialog.close(); return post('cancel', id);
    case 'limits': return editLimits();
    case 'saveLimits': {
      const data = {};
      for (const [key, label, min, max] of limits) {
        const n = $('#' + key).valueAsNumber;
        if (!Number.isInteger(n) || n < min || n > max) { $('#hint').textContent = `${label}请输入 ${min}–${max} 的整数`; return; }
        data[key] = n;
      }
      dialog.close(); return post('limits', '', JSON.stringify(data));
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
  if (button && !button.disabled) action(button.dataset);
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
    post(target.dataset.toggle, '', target.checked);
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
  if (previous && dialog.open && dialog.dataset.mode === 'target' &&
      ['devices', 'target', 'defaultTarget', 'ready'].some(key => !sameData(previous[key], s[key]))) {
    $('#targets').innerHTML = deviceList();
    enableControls(dialog);
  }
  if (!previous || !sameData(viewData(previous), viewData(s))) return render();
  if (!$('#live') || sameData(previous.tasks, s.tasks)) return;
  const rows = taskRows();
  all('#live .task').forEach((node, i) => {
    const {done, size, pct, state} = taskSummary(rows[i]);
    const bar = node.querySelector('.track');
    bar.setAttribute('aria-valuenow', pct);
    bar.firstElementChild.style.width = pct + '%';
    node.querySelector('.sub').innerHTML = `<strong>${pct}%</strong><span class="grow">${bytes(done)} / ${bytes(size)}</span><span>${state}</span>`;
  });
};
post('ready');
