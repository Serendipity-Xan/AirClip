// Embedded before desktop.js. All dynamic values use the shared escape helpers.
const settingTitles = {
  devices: '本机与设备', network: '网络与传输', clipboard: '剪贴板', dropPosition: '投递浮窗',
  shortcuts: '快捷键与系统', storage: '存储与历史', appearance: '通知与外观', about: '关于',
};
let subpage = '', settingsTop = 0, changingAppearance = false;
function openSettings(next) {
  if (!subpage) settingsTop = $('main').scrollTop;
  const previous = subpage;
  if (previous === 'dropPosition') leaveDropPosition()?.catch(report);
  subpage = next;
  $('#editor')?.remove();
  section.querySelector('header').innerHTML = next ?
    `<div class="row">${tool('pref-', '返回设置', 'back')}<h1>${settingTitles[next]}</h1></div>` : '<h1>设置</h1>';
  render();
  if (next === 'network') mountEditor();
  $('main').scrollTop = next ? 0 : settingsTop;
  if (next === 'dropPosition') mountDropPosition();
  const focus = next ? 'pref-' : 'pref-' + previous;
  section.querySelector(`[data-action="${focus}"]`)?.focus({preventScroll:true});
  animatePage();
}
function deviceSummary(id) {
  if (!id) return '多台时询问';
  const d = s.devices.find(p => !p.hidden && p.id === id);
  if (!d) return '未发现 · ' + id.slice(-6);
  return homePeerName(d, s.devices);
}
function settingsIndex() {
  const entry = (key, icon, tone, value, extra) => settingItem('pref-' + key, icon, tone, settingTitles[key], value, extra);
  const clipboard = s.autoCopy === false ? '自动写入已关闭' : `${s.atomic ? '整批' : '逐个'}自动写入`;
  const keys = s.clipboardKey ? '发送剪贴板 ' + s.clipboardKey : '发送剪贴板快捷键未启用';
  const startup = system.autostart == null ? '' : ` · 开机启动${system.autostart ? '已开启' : '已关闭'}`;
  return list(
    entry('devices','devices','accent',`${s.name} · ${s.target ? '默认发送至 ' + deviceSummary(s.target) : '多台设备时询问发送目标'}`) +
    entry('network','route','good',`${serverState()} · ${s.lanOnly ? '默认仅局域网' : '按设备选择通道'} · 并发上限 ${s.relayThreads}`) +
    entry('clipboard','clip','purple',`${clipboard} · 单张图片按${s.bitmap ? '位图' : '文件'}写入`) +
    entry('dropPosition','window','blue',dropPositionSummary())) +
    `<div class="standalone">${list(
    entry('shortcuts','key','accent',keys + startup) +
    entry('storage','folder','good',`缓存与记录保留 ${s.cacheDays} 天 · 缓存上限 ${s.cacheMB} MiB`) +
    entry('appearance','palette','purple',`${themes[s.theme || 'dark']} · ${accents[accentKey()][0]} · ${sendNoticeSelection().enabled ? sendNoticeSummary() : '发送通知已关闭'}`, '<i class="sample"></i>') +
    entry('about','bolt','warn',`v${appVersion} · Windows 客户端`))}</div>`;
}
function deviceSettings() {
  return heading('快速配对') + `<div class="panel"><h3>连接手机</h3><p>打开手机 AirClip 扫码，或在手机上导入配对链接。二维码和链接内含共享密钥，请勿分享。</p>
    <div class="grid wide">${btn('pair','显示二维码','pair','primary')}${btn('copyPair','复制配对链接','clip','secondary')}</div></div>` +
    heading('设备与默认选择') + list(
      settingItem('rename','computer','accent','本机名称',s.name) +
      settingItem('nav2','devices','blue','设备管理',`${visible().length} 台可见设备 · 备注、隐藏与移除`) +
      settingItem('target','send','good','默认发送目标',deviceSummary(s.target)) +
      settingItem('source','clip','purple','默认拉取来源',deviceSummary(s.pullSource)));
}
function networkSettings() {
  const peers = s.devices.map((d,i) => d.hidden ? '' : settingItem('device'+i,deviceIcon(d),d.conflict ? 'warn' : 'good',
    homePeerName(d, s.devices), routeSummary(d))).join('');
  return heading('连接',pill(serverState(),s.online ? 'good' : 'sub')) + list(
    toggleItem('disconnect','cloud','blue','完全断开服务器',s.disconnect,'停止服务器同步、P2P 和中转，局域网仍可交换通道设置') +
    toggleItem('lanOnly','wifi','good','默认仅通过局域网发送',s.lanOnly,'仅适用于未单独设置通道的设备') +
    settingItem('port','route','accent','局域网直连端口',String(s.lanPort))) +
    heading('双向传输通道') + list(peers || settingItem('pair','pair','accent','扫码配对','配对后可为每台设备分别设置通道'));
}
// The live device list is replaced on snapshots, while these native controls
// stay mounted for the lifetime of a subpage, including during IME composition.
function mountEditor() {
  const editor = document.createElement('div');
  editor.id = 'editor';
  section.append(editor);
  editor.connection = {version:s.sendGroup, address:s.server};
  editor.innerHTML = heading('服务器与共享密钥') + `<div class="panel">
      <div class="fields"><div>${field('endpoint','服务器地址',s.server,'placeholder="留空时仅使用局域网"')}</div>
      <div>${field('secret','共享密钥','','type="password" placeholder="留空保持原值"')}</div></div>
      <p id="invalidServer" class="warn" ${s.serverInvalid ? '' : 'hidden'}>服务器地址无效。请使用包含主机的 HTTP 或 HTTPS 地址，端口范围为 1–65535，可包含反代路径。请移除用户信息、查询和片段。</p>
      <div class="actions"><p>更换密钥后，其他设备也需要更新。</p>${btn('reveal','显示密钥','eye')}${btn('generate','随机生成')}</div>
      ${btn('saveNetwork','保存连接设置','check','primary wide')}</div>` +
    heading('VPS 离线暂存', btn('readVps','读取设置','refresh','small')) + `<div class="panel">
    <div class="fields">${numeric('hours','保留时间（小时）','',1)}${numeric('mb','单文件上限（MB）','',50)}</div>
    <div class="actions"><p id="vpsHint">读取服务器设置后可修改。缩短保留时间可能清理已过期的文件。</p>${btn('saveVps','应用到 VPS','','tonal')}</div></div>` +
    heading('并发与性能') + `<div class="panel"><div class="row"><label class="grow" for="threads">公网大文件并发上限</label>
    <output for="threads" id="threadValue"></output></div>
    <input type="range" id="threads" min="1" max="12" step="1" value="${esc(s.relayThreads)}">
    <div class="actions"><p>按文件大小自动调整，建议上限为 6 个线程。</p>${btn('saveThreads','保存到本机','','primary')}</div></div>`;
  $('#secret').oninput = e => {
    e.target.dataset.edited = '1';
    editor.secretRevision = (editor.secretRevision || 0) + 1;
  };
  const slider = $('#threads');
  slider.oninput = () => $('#threadValue').textContent = slider.value + ' 个线程';
  slider.oninput();
  setVpsEditable(false);
}
function setVpsEditable(enabled) {
  for (const el of all('#hours,#mb,[data-action="saveVps"]')) el.disabled = !enabled;
}
async function readVps() {
  if (!publicRoutes(s)) {
    $('#endpoint').focus();
    return toast('请先配置并启用服务器');
  }
  const editor = $('#editor'), id = s.server, version = s.sendGroup;
  const hours = $('#hours'), mb = $('#mb');
  const beforeHours = hours.value, beforeMB = mb.value;
  const result = await call('vps', {state:'bound', id, version});
  if (!editor.isConnected || s.server !== id || s.disconnect || s.sendGroup !== version) return;
  if (hours.value !== beforeHours || mb.value !== beforeMB) return toast('已保留正在编辑的暂存设置');
  editor.vps = {state:'bound', id, version};
  hours.value = result.hours;
  mb.value = result.mb;
  $('#vpsHint').textContent = '对方离线时，小于上限的文件可暂存。缩短保留时间可能清理已过期的文件。';
  setVpsEditable(true);
}
async function saveVps() {
  const binding = $('#editor').vps;
  if (!publicRoutes(s) || binding?.id !== s.server || binding?.version !== s.sendGroup) throw Error('服务器已变更或断开，请重新读取设置');
  if (!$('#hours').reportValidity() || !$('#mb').reportValidity()) return;
  await call('vps', { ...binding, value: $('#mb').value, address: $('#hours').value });
  toast('暂存设置已应用到 VPS');
}
async function saveThreads() {
  await call('threads', {mask:$('#threads').valueAsNumber});
  toast('并发上限已保存到本机');
  await poll();
}
async function saveNetwork() {
  const editor = $('#editor'), input = $('#secret'), endpoint = $('#endpoint');
  const value = endpoint.value, secret = input.value;
  const key = editor.secretRevision || 0;
  const saved = await call('settings', {state:'connection', ...editor.connection, value,
    token: input.dataset.edited ? secret.trim() : ''});
  if (editor.isConnected) {
    editor.connection = saved;
    $('#invalidServer').hidden = true;
    if (endpoint.value === value) endpoint.value = saved.address;
  }
  if (input.isConnected && input.value === secret && (editor.secretRevision || 0) === key) {
    input.value = '';
    input.type = 'password';
    delete input.dataset.edited;
    $('#editor [data-action="reveal"]').innerHTML = svg('eye') + '显示密钥';
  }
  toast('连接设置已保存');
  await poll();
}
function clipboardSettings() {
  return heading('接收时写入剪贴板') + list(
      toggleItem('autoCopy','clip','purple','自动写入剪贴板',s.autoCopy !== false,'关闭后仅保存收件，仍可主动拉取和手动复制') +
      toggleItem('atomic','layers','good','整批收齐后写入剪贴板',s.atomic,'关闭后每个文件到达时立即写入') +
      toggleItem('bitmap','image','blue','单张图片优先写入位图',s.bitmap,'关闭后按文件写入'));
}
const dropEdges = {top:'顶部', bottom:'底部', left:'左侧', right:'右侧'};
function dropPositionSummary() {
  const p = s.dropPosition || {edge:'top', percent:50};
  return `${dropEdges[p.edge]} · ${p.percent === 50 ? '居中' : p.percent + '%'} · ${s.dragEnabled ? s.dragKey : '拖拽快捷键未启用'}`;
}
// This markup is deliberately independent of snapshots. render() keeps the
// same slider (and pointer capture) while live status and preferences arrive.
function dropPositionSettings() {
  const edges = Object.entries(dropEdges).map(([edge,label]) => `<button data-edge="${edge}">${label}</button>`).join('');
  return list(settingItem('dropzone','window','accent','打开投递浮窗','结束预览，拖入文件即可发送') +
    settingItem('dragSettings','key','purple','拖拽快捷键','按住组合键拖拽文件时显示浮窗')) +
    heading('位置与实时预览') + `<fieldset class="panel drop-position" aria-label="投递浮窗位置" disabled>
    <div role="group" aria-label="屏幕边缘" class="drop-edges">${edges}</div>
    <div class="bar"><label for="dropPercent" id="dropAxis"></label><output for="dropPercent" id="dropValue"></output></div>
    <div class="drop-range"><button id="dropMinus" class="tonal"></button>
    <input type="range" id="dropPercent" min="0" max="100" step="1" aria-describedby="dropHint">
    <button id="dropPlus" class="tonal"></button></div>
    <div class="actions"><p id="dropHint"></p><button id="dropCenter" class="secondary">恢复居中</button></div>
    </fieldset><p class="drop-tip">预览跟随鼠标所在屏幕，预览期间不接收文件。调整自动保存，切换边缘后从中点开始。</p>`;
}
let dropEditor;
function leaveDropPosition() {
  if (!dropEditor) return;
  dropEditor = null;
  return call('dropPreview', {state:'end'}).then(p => {
    if (p && !dropEditor) { s.dropPosition = p; render(); }
  });
}
async function mountDropPosition() {
  const editor = dropEditor = $('.drop-position');
  try {
    const initial = await call('dropPreview', {state:'begin'});
    if (editor !== dropEditor) return;
    const slider = $('#dropPercent'), minus = $('#dropMinus'), plus = $('#dropPlus');
    const buttons = all('[data-edge]');
    let {edge, percent} = initial;
    function paint() {
      const vertical = edge === 'left' || edge === 'right';
      for (const b of buttons) b.setAttribute('aria-pressed', String(b.dataset.edge === edge));
      $('#dropAxis').textContent = vertical ? '垂直位置' : '水平位置';
      $('#dropHint').textContent = vertical ? '从上到下 · 每次微调 1%' : '从左到右 · 每次微调 1%';
      slider.value = percent;
      $('#dropValue').textContent = percent + '%';
      minus.textContent = vertical ? '↑' : '←';
      plus.textContent = vertical ? '↓' : '→';
      minus.setAttribute('aria-label', vertical ? '上移 1%' : '左移 1%');
      plus.setAttribute('aria-label', vertical ? '下移 1%' : '右移 1%');
      minus.disabled = percent === 0;
      plus.disabled = percent === 100;
    }
    function update(next, value, state = 'step') {
      if (editor !== dropEditor) return;
      percent = next === edge ? Math.max(0, Math.min(100, value)) : 50;
      edge = next;
      paint();
      call('dropPreview', {state, value:edge, mask:percent}).catch(report);
    }
    for (const b of buttons) b.onclick = () => update(b.dataset.edge, percent);
    minus.onclick = () => update(edge, percent - 1);
    plus.onclick = () => update(edge, percent + 1);
    $('#dropCenter').onclick = () => update(edge, 50);
    slider.oninput = () => update(edge, slider.valueAsNumber, 'move');
    slider.onchange = () => {
      if (editor === dropEditor) call('dropPreview', {state:'save'}).catch(report);
    };
    paint();
    editor.disabled = false;
  } catch (error) { if (editor === dropEditor) report(error); }
}
const sendNoticeEvents = {start:'开始发送', failure:'失败或中断', success:'发送成功'};
function sendNoticeSelection() {
  const defaults = {enabled:true, start:false, failure:true, success:true, sound:true};
  for (const key of Object.keys(defaults)) {
    const value = s.sendNotices?.[key];
    if (typeof value === 'boolean') defaults[key] = value;
  }
  return defaults;
}
function sendNoticeSummary() {
  const prefs = sendNoticeSelection();
  if (!prefs.enabled) return '已关闭';
  const events = Object.keys(sendNoticeEvents).filter(key => prefs[key]).map(key => sendNoticeEvents[key]);
  return events.length ? events.join('、') + (prefs.sound ? ' · 有声' : ' · 静音') : '未选择通知场景';
}
function openSendNoticeSettings() {
  const prefs = sendNoticeSelection();
  const events = Object.entries(sendNoticeEvents).map(([key, label]) =>
    `<label class="check"><span class="grow">${label}</span><input id="notice-${key}" type="checkbox" ${prefs[key] ? 'checked' : ''}></label>`);
  modal('发送通知',
    check('notice-enabled','启用发送通知',prefs.enabled,'关闭后保留以下选择，不影响接收通知。') +
    heading('通知场景') + events.join('') +
    check('notice-sound','提示音',prefs.sound,'所有已选场景共用，遵循 Windows 静音和勿扰设置。关闭声音不影响弹窗。仅支持点击定位的系统通知可打开原任务。'),
    '保存', () => {
      const values = {};
      for (const [key, input] of Object.entries(inputs)) values[key] = input.checked;
      return call('sendNoticeSettings', {value:JSON.stringify(values)});
    });
  const inputs = Object.fromEntries(Object.keys(prefs).map(key => [key, $('#notice-' + key)]));
  function updateEnabled() {
    for (const key of [...Object.keys(sendNoticeEvents), 'sound']) inputs[key].disabled = !inputs.enabled.checked;
  }
  inputs.enabled.onchange = updateEnabled;
  updateEnabled();
}
function shortcutSettings() {
  return list(
    settingItem('keys','key','accent','键盘快捷键',`文件 ${s.filesKey || '未启用'} · 剪贴板 ${s.clipboardKey || '未启用'} · 拉取 ${s.pullKey || '未启用'} · ${s.hotkeysGlobal ? '全局' : '仅窗口内'}`) +
    toggleItem('autostart','startup','good','开机启动',system.autostart,'登录 Windows 后自动运行 AirClip') +
    toggleItem('sendTo','send','blue','添加到右键「发送到」菜单',system.sendTo,'从资源管理器直接发送选中的文件'));
}
function storageSettings() {
  return heading('接收文件') + list(
    settingItem('directory','folder','accent','接收位置',s.dir) +
    settingItem('open','folder','good','打开接收位置','在文件资源管理器中查看')) +
    heading('自动清理') + list(
    settingItem('limits','layers','purple','缓存与传输记录保留天数',`${s.cacheDays} 天 · 缓存上限 ${s.cacheMB} MiB`) +
    settingItem('clean','trash','warn','清理临时缓存','保留运行中及最近一小时的缓存')) +
    `<p class="drop-tip">${retentionHint}</p>`;
}
const taskbarScopes = {all:'全部', send:'仅发送', receive:'仅接收'};
const taskbarOrange = '#FF8A1F';
const taskbarHex = /^#[0-9a-fA-F]{6}$/;
function taskbarSelection() {
  const scope = typeof s.taskbarScope === 'string' && Object.hasOwn(taskbarScopes, s.taskbarScope) ? s.taskbarScope : 'all';
  const color = typeof s.taskbarColor === 'string' && taskbarHex.test(s.taskbarColor) ? s.taskbarColor.toUpperCase() : taskbarOrange;
  return {scope, color};
}
function appearanceSettings() {
  const {scope, color} = taskbarSelection();
  const modes = Object.entries(themes).map(([key,label],i) => {
    const on = key === (s.theme || 'dark');
    return `<button data-action="theme-${key}" class="${on ? 'active' : ''}" aria-pressed="${on}">${svg(['computer','sun','theme'][i])}${label}</button>`;
  });
  const colors = Object.entries(accents).map(([key,[label,color]]) => {
    const on = key === accentKey();
    return `<button data-action="accent-${key}" aria-pressed="${on}"><i style="--color:${color}">${on ? svg('check') : ''}</i>${label}</button>`;
  });
  return list(settingItem('sendNoticeSettings','send','accent','发送通知',sendNoticeSummary())) +
    heading('深浅外观') + `<div class="panel"><div class="row tabs" role="group" aria-label="深浅外观">${modes.join('')}</div></div>` +
    heading('主题强调色') + `<div class="panel swatches" role="group" aria-label="主题强调色">${colors.join('')}</div>` +
    heading('Windows 任务栏') + list(settingItem('taskbarSettings','transfer','warn','任务栏传输进度',
      `${taskbarScopes[scope]} · ${color}`, `<i class="sample" style="--seed:${color}"></i>`));
}
function openTaskbarSettings() {
  const initial = taskbarSelection();
  const presets = {橙色:taskbarOrange, 蓝色:'#4285FF', 青色:'#00C8D7', 绿色:'#22C55E', 紫色:'#A879FF', 红色:'#FF5266'};
  const choices = Object.entries(taskbarScopes).map(([key, label]) => `<option value="${key}">${label}</option>`);
  const swatches = Object.entries(presets).map(([label, color]) =>
    `<button type="button" data-taskbar-color="${color}" title="${label}" aria-label="${label}" style="--swatch:${color}"></button>`);
  modal('任务栏传输进度', `<div class="taskbar-settings">
    <div class="row"><span id="taskbarPreview" aria-hidden="true"></span>
      <div class="grow"><h3>图标预览 · 65%</h3><p>进度按传输字节计算。点击任务栏图标始终查看全部收发任务。</p></div></div>
    <div class="bar"><label for="taskbarScope">显示范围</label></div>
    <select id="taskbarScope">${choices.join('')}</select>
    ${heading('进度环颜色', '<button type="button" class="small" id="taskbarReset">恢复默认</button>')}
    <div class="taskbar-presets" role="group" aria-label="预设颜色">${swatches.join('')}</div>
    <div class="row"><label for="taskbarColor" class="grow">自定义颜色</label>
      <output for="taskbarColor" id="taskbarHex"></output><input type="color" id="taskbarColor"></div>
  </div>`, '保存', () => {
    const scope = range.value, color = picker.value.toUpperCase();
    if (!Object.hasOwn(taskbarScopes, scope) || !taskbarHex.test(color)) throw Error('请选择有效的显示范围和颜色');
    return call('taskbarSettings', {value:scope, state:color});
  });
  const range = $('#taskbarScope'), picker = $('#taskbarColor'), ring = $('#taskbarPreview');
  const hex = $('#taskbarHex'), buttons = all('.taskbar-presets [data-taskbar-color]');
  ring.append($('#brandIcon').content.cloneNode(true));
  function preview() {
    const color = picker.value.toUpperCase();
    ring.style.setProperty('--taskbar-color', color);
    hex.textContent = color;
    for (const button of buttons) button.setAttribute('aria-pressed', String(button.dataset.taskbarColor === color));
  }
  function setColor(color) {
    picker.value = color;
    preview();
  }
  picker.oninput = preview;
  for (const button of buttons) button.onclick = () => setColor(button.dataset.taskbarColor);
  $('#taskbarReset').onclick = () => {
    range.value = 'all';
    setColor(taskbarOrange);
  };
  range.value = initial.scope;
  setColor(initial.color);
}
async function changeAppearance(action) {
  if (changingAppearance) return;
  changingAppearance = true;
  try {
    const [kind, key] = action.split('-');
    await call('appearance', { value: kind === 'theme' ? key : '', state: kind === 'accent' ? key : '' });
    await poll();
  } finally { changingAppearance = false; }
}
function aboutSettings() {
  return `<div class="panel row">${tile('bolt','warn')}<div><h2>AirClip</h2><small>v${appVersion} · Windows</small></div></div>` +
    heading('应用') + list(settingItem('openConfig','file','accent','配置文件所在目录',s.configPath) +
    settingItem('quit','startup','danger','退出 AirClip','停止后台收发和快捷键服务'));
}
function settings() {
  const view = {devices:deviceSettings, network:networkSettings, clipboard:clipboardSettings, dropPosition:dropPositionSettings,
    shortcuts:shortcutSettings, storage:storageSettings, appearance:appearanceSettings, about:aboutSettings}[subpage] || settingsIndex;
  return `<div class="settings">${view()}</div>`;
}
