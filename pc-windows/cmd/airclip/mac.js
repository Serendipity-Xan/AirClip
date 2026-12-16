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
function taskRow(t) {
  const {done, size, pct, state} = transferSummary([t]);
  const paused = t.State === 'paused';
  const pause = paused ? command('resume', t.ID, '继续', 'play') : command('pause', t.ID, '暂停', 'pause');
  return `<article class="task">
    <div class="row">${documentIcon(t.Name)}<div class="grow">
      <h3 class="cut" title="${esc(t.Name)}">${esc(t.Name)}</h3>
      <p class="cut">${t.Sending ? '发送至' : '来自'} ${esc(t.Peer)}${page ? ` · ${esc(route(t.Route))}` : ''}</p></div>
      <div class="actions">${t.Pausable ? pause : ''}${t.Cancellable ? command('cancel', t.ID, '取消传输', 'close') : ''}</div></div>
    <div role="progressbar" aria-label="传输进度" aria-valuenow="${pct}" class="track"><i style="width:${pct}%"></i></div>
    <div class="row sub"><strong>${pct}%</strong><span class="grow">${bytes(done)} / ${bytes(size)}</span><span>${state}</span></div>
  </article>`;
}
function recordRow(r, mini = false) {
  const {time, peer} = recordDetails(r, !mini);
  const result = r.State === 'failed' ? '<strong class="danger">失败</strong>' :
    r.State === 'cancelled' ? '已取消' : '已完成';
  const action = (op, label, key) => command(op, r.ID, label, mini ? key : '');
  const controls = (r.CanOpen && !mini ? action('openFile', '打开文件') : '') +
    (r.CanOpen ? action('reveal', '在 Finder 中显示', 'folder') : '') +
    (r.CanCopy ? action('copy', '重新复制', 'copy') : '') +
    (r.CanRetry && !mini ? action('retry', '重试') : '');
  return `<article class="row record">${documentIcon(r.Name)}<div class="grow">
    <h3 class="cut" title="${esc(r.Name)}">${esc(r.Name)}</h3><p class="cut">${peer} · ${bytes(r.Size)}</p>
    ${mini ? '' : `<p>${time} · ${esc(route(r.Route))} · ${result}</p>${r.Note ? `<p>${esc(r.Note)}</p>` : ''}`}</div>
    ${mini ? time : ''}${controls ? `<div class="actions">${controls}</div>` : ''}</article>`;
}
function liveTasks() {
  const jobs = page === 0 ? s.tasks.slice(0, 1) : s.tasks;
  return jobs.map(taskRow).join('') || empty('transfer', '暂无正在传输的任务');
}
function connection(device) {
  const online = device?.available && s.lanReady && s.ready;
  const name = device ? nameOf(device) : s.devices.length ? '选择目标设备' : '尚未配对设备';
  const presence = !s.ready ? (s.error ? '服务已停止' : '正在启动') : !s.lanReady ? '局域网不可用' :
    online ? '局域网在线' : device ? '设备离线' : s.devices.length ? '待选择' : '待配对';
  const hint = !device ? (s.devices.length ? '点击选择接收设备' : '首次使用可扫码配对，已有设备组请导入') :
    (online ? `${s.defaultTarget === device.id ? '默认发送目标' : '当前发送目标'} · 仅局域网` : '请确认两台设备在同一局域网并开启 AirClip');
  return `<div class="connection">
    <div class="bar"><span class="presence ${online ? 'good' : 'sub'}"><i class="dot"></i>${presence}</span>${btn('refresh', '探测', 'radar')}</div>
    <button class="target" data-action="target"><span class="cut" title="${esc(name)}">${esc(name)}</span>${svg('down')}</button>
    <p>${hint}</p>
    <div class="row channel">${svg('route')}<span class="grow">传输通道</span><small>局域网直连</small></div>
  </div>`;
}
function home() {
  const device = s.devices.find(d => d.id === s.target);
  const ready = s.ready && s.lanReady && device?.available;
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
      <div class="grid">${card('picker', 'file', 'good', '选择文件', '支持多选文件')}${card('dropzone', 'upload', 'blue', '拖到这里发送', '从 Finder 拖入')}</div>
      ${heading('剪贴板与收件')}
      <div class="grid">${card('push', 'clip', 'purple', '发送剪贴板', '发送当前剪贴板内容')}${card('open', 'folder', 'accent', '打开接收目录', s.dir)}</div>
    </div><div>
      ${heading('正在传输', btn('live', '查看全部' + (s.tasks.length > 1 ? ` (${s.tasks.length})` : '')))}
      <div id="live" class="list">${liveTasks()}</div>
      ${heading('最近收到', btn('recent', '全部记录'))}
      <div class="list recent">${recent.map(r => recordRow(r, true)).join('') || empty('inbox', '暂无收件')}</div>
      <div class="row location">${svg('folder')}<span class="grow cut" title="${esc(s.dir)}">${esc(s.dir)}</span>${btn('directory', '更改')}</div>
    </div></div>`;
}
function transfers() {
  const head = `<header><h1>传输记录</h1>${s.records.length ? btn('clear', '清空记录', 'trash', 'danger') : ''}</header>
    <div class="tabs" role="group" aria-label="传输状态">${tabs.map((title, i) =>
      `<button data-action="tab${i}" aria-pressed="${tab === i}">${title}</button>`).join('')}</div>`;
  if (tab === 0) return head + `<div id="live" class="list">${liveTasks()}</div>`;
  const records = s.records.filter(r => r.Sending === (tab === 1));
  return head + list(records.map(r => recordRow(r)).join('') || empty('timer', `暂无${tabs[tab]}记录`));
}
function deviceList() {
  const entries = s.devices.map(d => {
    const current = d.id === s.target, preferred = d.id === s.defaultTarget;
    const select = current ? pill('当前', 'accent', 'check') : command('select', d.id, '选择');
    return `<div class="row peer">${tile(deviceIcon(d), d.available ? 'good' : 'sub')}
      <div class="grow"><h3 class="cut" title="${esc(nameOf(d))}">${esc(nameOf(d))}</h3>
      <p>${esc(d.platform || '设备')} · ${esc(d.id.slice(-6))} · ${esc(d.presence || (d.available ? '局域网在线' : '离线'))}</p></div>
      <div class="actions">${select}${command('default', preferred ? '' : d.id, preferred ? '取消默认' : '设为默认')}</div></div>`;
  });
  const missing = s.defaultTarget && !s.devices.some(d => d.id === s.defaultTarget);
  return heading('目标设备', btn('refresh', '重新探测', 'radar')) + list(entries.join('') || empty('devices', '暂未发现设备，请先配对并连接同一局域网')) +
    (missing ? `<div class="bar"><p>未发现默认设备</p>${command('default', '', '取消默认')}</div>` : '');
}
function devices() {
  const pair = s.qrReady ? settingItem('pair', 'pair', 'blue', '扫码配对', '首次使用时，让手机 AirClip 扫描本机二维码') : '';
  return `<header><h1>设备管理</h1></header>` + heading('本机') +
    list(`<div class="row">${tile('computer')}<div class="grow"><h3 class="cut">${esc(s.name)}</h3>
      <p>${s.joined ? '已加入设备组' : '本机设备组'} · ${s.lanReady ? '局域网直连' : '局域网不可用'}</p></div></div>`) +
    deviceList() + heading('添加设备') + list(
      settingItem('import', 'download', 'good', '导入已有设备组', '已在 Windows 配对？请导入原设备组，避免覆盖手机配对') + pair);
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
      toggleItem('auto', 'clip', 'purple', '自动写入剪贴板', s.auto, '收到内容后替换当前剪贴板') +
      settingItem('directory', 'folder', 'accent', '接收目录', s.dir)) +
    heading('悬浮投递', btn('dropzone', '打开投递浮窗', 'window')) + list(
      toggleItem('dragEnabled', 'upload', 'blue', '拖动时显示投递浮窗', s.dragEnabled, '先从 Finder 拖动文件，再按下组合键。浮窗出现后即可松开按键。') +
      settingItem('keys', 'key', 'accent', '触发组合键', keyed) + access) +
    '<p class="note">输入监控用于在拖动期间检测组合键。无需此权限也能手动打开投递浮窗，或直接拖到主窗口、菜单栏图标。</p>' +
    heading('外观') + `<div class="tabs" role="group" aria-label="外观">${appearance}</div>`;
}
function modal(title, content, action, extra = '') {
  dialog.innerHTML = `<div class="bar"><h2 id="title">${title}</h2>${tool('close', '关闭', 'close')}</div>${content}${extra}`;
  dialog.dataset.mode = action;
  enableControls(dialog);
  dialog.showModal();
  post('modal', '', true);
}
dialog.onclose = () => { if (!dialog.open) post('modal', '', false); };
function editKeys() {
  const active = (s.dragKey || 'ctrl+shift').split('+');
  const checks = Object.entries(modifiers).map(([id, title]) => check(id, title, active.includes(id)));
  modal('触发组合键', checks.join(''), 'keys', `<p id="hint" role="alert"></p>${btn('saveKeys', '保存组合键', '', 'primary')}`);
}
function enableControls(root) {
  if (!s.ready) root.querySelectorAll('[data-action=refresh],[data-action=directory],[data-action=open],[data-action=import],[data-action=retry],[data-toggle=auto]').forEach(button => button.disabled = true);
}
function render() {
  const failed = !s.ready && s.error;
  const banner = failed ? `<div class="row error"><span class="grow">${esc(s.message || '服务未运行')}</span>${btn('restart', '重新启动', 'refresh')}</div>` : '';
  section.setAttribute('aria-busy', !s.ready && !s.error);
  section.classList.toggle('dashboard', page === 0);
  section.innerHTML = banner + [home, transfers, devices, settings][page]();
  enableControls(section);
  all('nav button').forEach((b, i) => {
    if (page === i) b.setAttribute('aria-current', 'page');
    else b.removeAttribute('aria-current');
  });
  $('.count').textContent = s.tasks.length || '';
}
function navigate(next, filter = 0) {
  if (dialog.open) dialog.close();
  page = next;
  tab = filter;
  render();
  main.scrollTop = 0;
}
function action({action: op, id, value}) {
  if (!s) return;
  if (/^nav[0-3]$/.test(op)) return navigate(Number(op[3]));
  if (/^tab[0-2]$/.test(op)) return navigate(1, Number(op[3]));
  switch (op) {
    case 'live': return navigate(1);
    case 'recent': return navigate(1, 2);
    case 'close': return dialog.close();
    case 'target':
      if (!s.devices.length) return navigate(2);
      return modal('选择设备', `<div id="targets">${deviceList()}</div>`, 'target', btn('nav2', '管理与配对设备', 'devices'));
    case 'cancel':
      return modal('取消这次传输？', '<p>发送原件和已完成的文件会保留。</p>', 'cancel',
        `<div class="actions">${btn('close', '继续传输')}${command('confirmCancel', id, '取消传输', '', 'danger')}</div>`);
    case 'confirmCancel': dialog.close(); return post('cancel', id);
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
  if (target.dataset.toggle) {
    post(target.dataset.toggle, '', target.checked);
    // The host owns the setting, including approval and permission failures.
    target.checked = !target.checked;
  }
});
document.ondragover = document.ondrop = event => event.preventDefault();
window.airclipDrag = on => {
  const target = s?.devices.find(d => d.id === s.target);
  const overlay = $('#drag');
  overlay.hidden = !on || !target;
  overlay.textContent = overlay.hidden ? '' : `松开发送至 ${nameOf(target)} · ${target.id.slice(-6)}`;
};

// A tick may update speed and progress several times a second. Keep controls,
// scrolling, keyboard focus and any in-progress dialog intact on those ticks.
const systemTheme = matchMedia('(prefers-color-scheme: dark)');
function updateTheme() {
  const theme = s?.theme || 'system';
  document.documentElement.classList.toggle('dark', theme === 'dark' || (theme === 'system' && systemTheme.matches));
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
  updateTheme();
  if (s.message && s.notice !== lastNotice) toast(s.message, s.error);
  lastNotice = s.notice;
  if (s.page === 'settings') return navigate(3);
  if (previous && dialog.open && dialog.dataset.mode === 'target' &&
      ['devices', 'target', 'defaultTarget', 'ready'].some(key => !sameData(previous[key], s[key]))) {
    $('#targets').innerHTML = deviceList();
    enableControls(dialog);
  }
  if (!previous || !sameData(viewData(previous), viewData(s))) return render();
  if (!$('#live') || sameData(previous.tasks, s.tasks)) return;
  all('#live .task').forEach((node, i) => {
    const {done, size, pct, state} = transferSummary([s.tasks[i]]);
    const bar = node.querySelector('.track');
    bar.setAttribute('aria-valuenow', pct);
    bar.firstElementChild.style.width = pct + '%';
    node.querySelector('.sub').innerHTML = `<strong>${pct}%</strong><span class="grow">${bytes(done)} / ${bytes(size)}</span><span>${state}</span>`;
  });
};
post('ready');
