// Embedded before desktop.js. All dynamic values use the shared escape helpers.
const themes = { system: '跟随系统', light: '浅色', dark: '深色' };
const settingTitles = {
  connection: '连接与配对', performance: '传输通道与性能', shortcuts: '剪贴板与快捷方式',
  general: '通用与权限', appearance: '外观与主题', about: '关于 AirClip',
};
let subpage = '', settingsTop = 0, changingAppearance = false;
function openSettings(next) {
  if (!subpage) settingsTop = $('main').scrollTop;
  const previous = subpage;
  subpage = next;
  $('#editor')?.remove();
  section.querySelector('header').innerHTML = next ?
    `<div class="row">${tool('pref-', '返回设置', 'back')}<h1>${settingTitles[next]}</h1></div>` : '<h1>设置</h1>';
  render();
  if (next === 'connection' || next === 'performance') mountEditor(next);
  $('main').scrollTop = next ? 0 : settingsTop;
  const focus = next ? 'pref-' : 'pref-' + previous;
  section.querySelector(`[data-action="${focus}"]`)?.focus({preventScroll:true});
  animatePage();
}
function settingItem(action, icon, tone, title, value, extra = '') {
  return `<button data-action="${action}" class="row">${tile(icon,tone)}<span class="grow"><span class="cut">${esc(title)}</span>
    <small class="cut" title="${esc(value)}">${esc(value)}</small></span>${extra}${svg('right')}</button>`;
}
function toggleItem(id, icon, tone, label, checked, hint) {
  return `<label class="row">${tile(icon,tone)}<span class="grow">${label}<small>${esc(hint)}</small></span>
    <input type="checkbox" class="switch" role="switch" data-toggle="${id}" ${checked == null ? 'disabled' : checked ? 'checked' : ''}></label>`;
}
function settingsIndex() {
  const entry = (key, icon, tone, value, extra) => settingItem('pref-' + key, icon, tone, settingTitles[key], value, extra);
  return heading('核心连接') + list(
    entry('connection', 'pair', 'accent', `${serverState()} · ${s.name}`) +
    entry('performance', 'route', 'good', `${s.disconnect ? '已断开服务器' : s.lanOnly ? '默认仅局域网' : '按设备选择通道'} · 中转并发上限 ${s.relayThreads} 线程`)) +
    heading('功能与体验') + list(
    entry('shortcuts', 'key', 'purple', `发送剪贴板${s.clipboardKey ? ' ' + s.clipboardKey : ''} · 拖拽与投递浮窗`) +
    entry('general', 'settings', 'blue', '开机启动、接收位置与缓存') +
    entry('appearance', 'palette', 'accent', `${themes[s.theme || 'dark']} · ${accents[accentKey()][0]}`, '<i class="sample"></i>')) +
    `<div class="standalone">${list(settingItem('nav2','devices','accent','设备管理',`别名与离线发送 · ${visible().length} 台设备`))}</div>` +
    heading('信息') + list(entry('about','bolt','warn',`v${appVersion} · Windows 客户端`));
}
function connectionSettings() {
  return heading('快速配对') + `<div class="panel"><h3>连接手机</h3><p>打开手机 AirClip 扫码，或在手机上导入配对链接。二维码和链接内含共享密钥，请勿分享。</p>
    <div class="grid wide">${btn('pair','显示二维码','pair','primary')}${btn('copyPair','复制配对链接','clip','secondary')}</div></div>` +
    heading('本机信息',pill(serverState(),s.online ? 'good' : 'sub')) + list(
      settingItem('local','computer','accent',s.name,`设备 ID · ${s.id}`) +
      settingItem('target','devices','good','默认发送目标',s.target ? (target() ? nameOf(target()) : s.target.slice(-6)) : '自动选择 · 优先局域网'));
}
function performanceSettings() {
  const peers = s.devices.map((d,i) => d.hidden ? '' : settingItem('device'+i,deviceIcon(d),d.conflict ? 'warn' : 'good',
    nameOf(d), `${maskName(d.mask)} · ${syncText(d)}`)).join('');
  return heading('双向传输通道') + list((peers || settingItem('pair','pair','accent','扫码配对','配对后可为每台设备分别设置通道')) +
    toggleItem('lanOnly','wifi','good','默认仅通过局域网发送',s.lanOnly,'仅适用于未单独设置通道的设备') +
    toggleItem('disconnect','cloud','blue','完全断开服务器',s.disconnect,'停止服务器同步、P2P 和中转，局域网仍可交换通道设置'));
}
// The live device list is replaced on snapshots, while these native controls
// stay mounted for the lifetime of a subpage, including during IME composition.
function mountEditor(next) {
  const editor = document.createElement('div');
  editor.id = 'editor';
  section.append(editor);
  if (next === 'connection') {
    editor.innerHTML = heading('服务器与共享密钥') + `<div class="panel">
      <div class="fields"><div>${field('endpoint','服务器地址',s.server,'placeholder="留空时仅使用局域网"')}</div>
      <div>${field('secret','共享密钥','','type="password" placeholder="留空保持原值"')}</div></div>
      <div class="actions"><p>更换密钥后，其他设备也需要更新。</p>${btn('reveal','显示密钥','eye')}${btn('generate','随机生成')}</div>
      ${check('offlineOnly','完全断开服务器',s.disconnect,'关闭服务器连接，仅通过局域网直连。')}
      ${btn('saveNetwork','保存连接设置','check','primary wide')}</div>`;
    $('#secret').oninput = e => e.target.dataset.edited = '1';
    return;
  }
  editor.innerHTML = heading('VPS 离线暂存', btn('readVps','读取设置','refresh','small')) + `<div class="panel">
    <div class="fields">${numeric('hours','保留时间（小时）','',1)}${numeric('mb','单文件上限（MB）','',50)}</div>
    <div class="actions"><p id="vpsHint">读取服务器设置后可修改。缩短保留时间可能清理已过期的文件。</p>${btn('saveVps','应用到 VPS','','tonal')}</div></div>` +
    heading('并发与性能') + `<div class="panel"><div class="row"><label class="grow" for="threads">公网大文件并发上限</label>
    <output for="threads" id="threadValue"></output></div>
    <input type="range" id="threads" min="1" max="12" step="1" value="${esc(s.relayThreads)}">
    <div class="actions"><p>按文件大小自动调整，建议上限为 6 个线程。</p>${btn('saveThreads','保存到本机','','primary')}</div></div>`;
  const slider = $('#threads');
  slider.oninput = () => $('#threadValue').textContent = slider.value + ' 个线程';
  slider.oninput();
  setVpsEditable(false);
}
function setVpsEditable(enabled) {
  for (const el of all('#hours,#mb,[data-action="saveVps"]')) el.disabled = !enabled;
}
async function readVps() {
  if (!s.server || s.disconnect) return config(true);
  const editor = $('#editor'), server = s.server;
  const result = await call('vps');
  if (!editor.isConnected || s.server !== server) return;
  editor.dataset.server = server;
  $('#hours').value = result.hours;
  $('#mb').value = result.mb;
  $('#vpsHint').textContent = '对方离线时，小于上限的文件可暂存。缩短保留时间可能清理已过期的文件。';
  setVpsEditable(true);
}
async function saveVps() {
  if (!s.server || s.disconnect || $('#editor').dataset.server !== s.server) throw Error('服务器已变更或断开，请重新读取设置');
  if (!$('#hours').reportValidity() || !$('#mb').reportValidity()) return;
  await call('vps', { value: $('#mb').value, address: $('#hours').value });
  toast('暂存设置已应用到 VPS');
}
async function saveThreads() {
  const {cacheDays, cacheMB, lanPort} = s;
  await call('limits', {value: JSON.stringify({cacheDays, cacheMB, lanPort, relayThreads: $('#threads').valueAsNumber})});
  toast('并发上限已保存到本机');
  await poll();
}
async function saveNetwork() {
  const input = $('#secret');
  await call('settings', {state:'network',value:$('#endpoint').value.trim(),flag:$('#offlineOnly').checked,
    token: input.dataset.edited ? input.value.trim() : ''});
  if (input.isConnected) {
    input.value = '';
    input.type = 'password';
    delete input.dataset.edited;
    $('#editor [data-action="reveal"]').innerHTML = svg('eye') + '显示密钥';
  }
  toast('连接设置已保存');
  await poll();
}
function shortcutSettings() {
  return `<div class="row panel">${tile('clip','purple')}<p>用快捷键发送选中的文件或当前剪贴板，也可以将文件拖到首页或投递浮窗。发送前请确认默认接收设备。</p></div>` +
    heading('桌面快捷方式') + list(
      settingItem('keys','key','accent','快捷键与拖拽',`文件 ${s.filesKey || '未启用'} · 剪贴板 ${s.clipboardKey || '未启用'}`) +
      settingItem('dropzone','window','purple','打开投递浮窗',s.dragEnabled ? `拖拽快捷键 · ${s.dragKey}` : '拖入文件即可发送') +
      toggleItem('sendTo','send','blue','添加到右键「发送到」菜单',system.sendTo,'从资源管理器直接发送选中的文件')) +
    heading('接收时写入剪贴板') + list(
      toggleItem('atomic','layers','good','整批收齐后写入剪贴板',s.atomic,'关闭后每个文件到达时立即写入') +
      toggleItem('bitmap','image','blue','单张图片优先写入位图',s.bitmap,'关闭后按文件写入'));
}
function generalSettings() {
  return heading('系统集成') + list(
    toggleItem('autostart','startup','good','开机启动',system.autostart,'登录 Windows 后自动运行 AirClip') +
    toggleItem('sendTo','send','blue','添加到右键「发送到」菜单',system.sendTo,'从资源管理器直接发送选中的文件')) +
    heading('接收与存储') + list(
    settingItem('local','computer','accent','本机名称与接收位置',s.name) +
    settingItem('open','folder','good','打开接收位置',s.dir) +
    settingItem('limits','layers','purple','缓存与端口设置',`保留 ${s.cacheDays} 天 · 缓存上限 ${s.cacheMB} MiB`) +
    settingItem('clean','trash','warn','清理临时缓存','保留已接收文件'));
}
function appearanceSettings() {
  const modes = Object.entries(themes).map(([key,label],i) => {
    const on = key === (s.theme || 'dark');
    return `<button data-action="theme-${key}" class="${on ? 'active' : ''}" aria-pressed="${on}">${svg(['computer','sun','theme'][i])}${label}</button>`;
  });
  const colors = Object.entries(accents).map(([key,[label,color]]) => {
    const on = key === accentKey();
    return `<button data-action="accent-${key}" aria-pressed="${on}"><i style="--color:${color}">${on ? svg('check') : ''}</i>${label}</button>`;
  });
  return heading('深浅外观') + `<div class="panel"><div class="row tabs" role="group" aria-label="深浅外观">${modes.join('')}</div></div>` +
    heading('主题强调色') + `<div class="panel swatches" role="group" aria-label="主题强调色">${colors.join('')}</div>`;
}
async function changeAppearance(action) {
  if (changingAppearance) return;
  changingAppearance = true;
  try {
    const [kind, key] = action.split('-');
    await call('appearance', { value: kind === 'theme' ? key : s.theme || 'dark', state: kind === 'accent' ? key : '' });
    await poll();
  } finally { changingAppearance = false; }
}
function aboutSettings() {
  return `<div class="panel row">${tile('bolt','warn')}<div><h2>AirClip</h2><small>v${appVersion} · Windows</small></div></div>` +
    heading('应用') + list(settingItem('openConfig','file','accent','配置文件所在目录',s.configPath) +
    settingItem('quit','startup','danger','退出 AirClip','停止后台收发和快捷键服务'));
}
function settings() {
  const view = { connection: connectionSettings, performance: performanceSettings, shortcuts: shortcutSettings,
    general: generalSettings, appearance: appearanceSettings, about: aboutSettings }[subpage] || settingsIndex;
  return `<div class="settings">${view()}</div>`;
}
