// Installed before the local Mac entry point by TestMacLayout. Only resize,
// capture and diagnostic messages reach the isolated WebView2 test host.
(() => {
  const post = (op, fields) => chrome.webview.postMessage(JSON.stringify({op, ...fields}));
  const request = (op, fields) => new Promise(resolve => {
    window.layoutResume = resolve;
    post(op, fields);
  });
  const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
  const find = selector => document.querySelector(selector);
  const button = op => find(`[data-action="${op}"]`);
  const assert = (ok, message) => { if (!ok) throw Error(message); };
  const issue = error => post('issue', {info: error?.stack || String(error)});
  window.addEventListener('error', e => issue(e.error || e.message));
  const requests = [], modals = [];
  window.webkit = {messageHandlers: {airclip: {postMessage: data => (data.op === 'modal' ? modals : requests).push(data)}}};
  const expect = (op, id = '', value = '') => {
    const result = requests.shift();
    assert(!requests.length && result?.op === op && result.id === id && result.value === value,
      `expected ${op} ${id} ${value}, got ${JSON.stringify(result)}`);
  };
  const click = (action, selector = '') => {
    const root = find('dialog[open]') || document;
    const element = root.querySelector(`[data-action="${action}"]${selector}`);
    assert(element && !element.disabled, `cannot click ${action}`);
    element.click();
  };
  const device = {id: 'phone', name: 'Xiaomi 15 Pro', available: true, platform: 'Android', presence: '局域网在线'};
  const mb = 1024 * 1024;
  const task = {ID: 'job', Name: '海边日落.mov', State: 'running', Peer: device.name, Sending: true,
    Size: 428 * mb, Bytes: 274 * mb, Speed: 32.6 * mb, Route: 'lan', Pausable: true, Cancellable: true};
  const records = ['Screenshot_201645.png', '产品设计稿.pdf', 'IMG_2891.jpg'].map((Name, i) => ({
    ID: `received${i}`, Name, Size: (i + 2.4) * mb, At: new Date(Date.now() - i * 60000).toISOString(),
    Sending: false, Route: 'lan', State: 'success', Peer: device.name, CanOpen: true, CanCopy: true,
  }));
  const model = {
    ready: true, qrReady: true, lanReady: true, defaultTarget: device.id, target: device.id,
    name: '我的 MacBook', dir: '~/Downloads/AirClip', theme: 'light', version: '1.0',
    auto: true, autostart: false, dragEnabled: true, dragKey: 'ctrl+shift', permission: false,
    devices: [device, {...device, id: 'two', name: '平板'}], tasks: [task],
    records: [...records, {...records[0], ID: 'sent', Name: '待重试.zip', State: 'failed', Sending: true, CanRetry: true}],
  };
  const update = overrides => window.airclipUpdate(structuredClone({...model, ...overrides}));
  const initial = devicePixelRatio;
  async function shot(name) {
    await pause(150);
    for (const element of document.querySelectorAll('main,section,.quick,.list,.home,dialog[open],.bar,.row,.task')) {
      if (element.scrollWidth > element.clientWidth + 1) issue(`${name} ${element.className || element.tagName} overflow: ${element.scrollWidth} > ${element.clientWidth}`);
    }
    const main = find('main');
    const info = `${innerWidth}x${innerHeight} @${devicePixelRatio}, scroll ${main.scrollHeight - main.clientHeight}`;
    await request('capture', {name, info});
  }
  async function exercise() {
    expect('ready');
    update();
    assert(find('.logo').naturalWidth && find('#drop'), 'missing brand or drop zone');
    for (const [width, height, scale] of [[1040,700,1],[680,510,1],[1040,700,1.5],[680,510,1.5],[680,510,2]]) {
      await request('resize', {width, height, zoom: scale / initial});
      await pause(180);
      assert(Math.abs(innerWidth - width / scale) < 2, 'wrong scale');
      const suffix = width + '-' + (scale * 100);
      click('nav0');
      const [left, right] = document.querySelectorAll('.home > div');
      assert((right.offsetLeft > left.offsetLeft) === (innerWidth >= 660), 'wrong home layout');
      await shot('mac-home-' + suffix);
      click('nav1'); click('tab1'); await shot('mac-sent-' + suffix);
      click('nav2'); await shot('mac-devices-' + suffix);
      click('nav3'); await shot('mac-settings-' + suffix);
    }
    await request('resize', {width: 1040, height: 700, zoom: 1 / initial});
    await pause(180);
    click('nav0');
    update({theme: 'dark'});
    assert(document.documentElement.classList.contains('dark'), 'dark mode');
    await shot('mac-dark');
    update();
    for (const action of ['pair','refresh','open','directory','dropzone','push','picker']) {
      click(action); expect(action, ['push','picker'].includes(action) ? device.id : '');
    }
    window.airclipDrag(true); assert(!find('#drag').hidden && find('#drag').textContent.includes(device.id), 'drag overlay'); window.airclipDrag(false);
    click('target'); click('select'); expect('select', 'two');
    await pause(60);
    assert(modals.map(m => m.value).join() === 'true,false', 'modal drag protection');
    click('target'); click('default', '[data-id=two]'); expect('default', 'two');
    click('default', '[data-id=""]'); expect('default'); click('close');
    click('live');
    const pauseButton = button('pause');
    update({tasks: [{Bytes: 300 * mb, ...Object.fromEntries(Object.entries(task).filter(([key]) => key !== 'Bytes').reverse())}]});
    assert(pauseButton === button('pause') && find('.track').getAttribute('aria-valuenow') === '70', 'progress update replaced controls');
    click('pause'); expect('pause', 'job');
    update({tasks: [{...task, State: 'paused'}]}); click('resume'); expect('resume', 'job');
    click('cancel'); click('close'); assert(!requests.length, 'cancel without confirmation');
    click('cancel'); click('confirmCancel'); expect('cancel', 'job');
    click('tab1'); click('retry'); expect('retry', 'sent');
    click('tab2');
    assert(document.querySelectorAll('.record').length === 3 && !button('retry'), 'wrong record filter');
    for (const action of ['copy','openFile','reveal']) { click(action); expect(action, 'received0'); }
    click('clear'); expect('clear');
    click('nav2'); click('import'); expect('import');
    click('nav3'); click('permission'); expect('permission');
    find('[data-toggle=auto]').click(); expect('auto', '', 'false');
    find('[data-toggle=dragEnabled]').click(); expect('dragEnabled', '', 'false');
    find('[data-toggle=autostart]').click(); expect('autostart', '', 'true');
    click('theme', '[data-value=dark]'); expect('theme', '', 'dark');
    click('keys'); find('#ctrl').click(); find('#shift').click(); click('saveKeys');
    assert(find('dialog[open] #hint').innerText && !requests.length, 'empty modifier accepted');
    find('#cmd').click(); update({tasks: []}); click('saveKeys'); expect('dragKey', '', 'cmd');
    update({approval: true, permission: true}); click('loginSettings'); expect('loginSettings');
    assert(!button('permission'), 'stale permission');
    click('nav0');
    update({devices: [], tasks: [], records: [], qrReady: false});
    assert(button('picker').disabled && button('push').disabled && !button('pair'), 'offline actions');
    await shot('mac-empty');
    update({ready:false, error:true, message:'服务中断', notice:1}); click('restart'); expect('restart');
    const hostile = '<img id="unsafe">'.repeat(18);
    update({name: hostile, devices: [{...device, name: hostile}], tasks: [{...task, Name: hostile}],
      records: [{...records[0], Name: hostile}], dir: hostile});
    assert(!find('#unsafe') && find('.target').innerText.includes('<img'), 'unsafe markup');
    await shot('mac-long-names');
  }
  window.addEventListener('load', () => exercise().catch(issue).finally(() => post('done')));
})();
