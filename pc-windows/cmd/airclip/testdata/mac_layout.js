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
  async function checkSettingsInteraction() {
    const state = {theme:'light', accent:'indigo', batchMode:'atomic', filesKey:'Ctrl+Option+S', clipboardKey:'Ctrl+5'};
    update(state);
    const checkFocus = selector => assert(document.activeElement === find(selector),
      `lost focus on ${selector} to ${document.activeElement.tagName} ${document.activeElement.dataset.action || ''}`);
    const activate = selector => {
      const element = find(selector);
      element.focus();
      checkFocus(selector);
      element.click();
    };
    const closeTo = async selector => {
      const closed = new Promise(resolve => find('dialog').addEventListener('close', resolve, {once:true}));
      activate('dialog [data-action=close]');
      await closed;
      checkFocus(selector);
    };
    for (const [op,value] of [['accent','teal'],['theme','dark'],['batchMode','immediate']]) {
      const selector = `[data-action=${op}][data-value=${value}]`;
      activate(selector); expect(op,'',value);
      state[op] = value;
      update(state);
      assert(find(selector).ariaPressed === 'true' && document.querySelectorAll(`[data-action=${op}][aria-pressed=true]`).length === 1, `selection ${op}`);
      assert(document.documentElement.classList.contains('dark') === (state.theme === 'dark'), 'theme mismatch');
      checkFocus(selector);
    }
    activate('[data-action=limits]');
    await closeTo('[data-action=limits]');
    assert(!requests.length && !find('[data-toggle=pullPermission]'), 'obsolete pull permission or command');
    const choose = (id, value) => {
      const node = find('#' + id);
      node.focus(); node.value = value;
      assert(node.value === value, `missing choice ${value}`);
      node.dispatchEvent(new Event('change', {bubbles:true}));
    };
    activate('[data-action=editSendKeys]');
    assert(find('#filesKeyModifiers').value === 'Ctrl+Option' && find('#filesKey').value === 'S', 'wrong Finder binding');
    choose('clipboardKey', 'F8');
    click('save-clipboardKey'); expect('sendKey','clipboardKey','Ctrl+F8');
    choose('clipboardKey', 'F9');
    window.airclipKeyResult('clipboardKey', '');
    assert(find('#clipboardKeyStatus').innerText.includes('尚未保存'), 'late receipt overwrote edit feedback');
    update({...state,tasks:[]});
    checkFocus('#clipboardKey');
    click('save-clipboardKey'); expect('sendKey','clipboardKey','Ctrl+F9');
    window.airclipKeyResult('clipboardKey', '');
    state.clipboardKey = 'Ctrl+F9'; update(state);
    assert(find('#clipboardKeyStatus').innerText.includes('已保存'), 'missing save feedback');
    await closeTo('[data-action=editSendKeys]');
    const conflict = '访达选中项：Ctrl+Option+S 已被占用或系统不允许注册，请更换。';
    update({...state,keysError:conflict});
    click('editSendKeys');
    assert(find('dialog').innerText.includes(conflict), 'missing initial registration error');
    await shot('mac-settings-key-conflict');
    choose('clipboardKeyModifiers','');
    activate('dialog [data-action=save-clipboardKey]'); expect('sendKey','clipboardKey','');
    window.airclipKeyResult('clipboardKey', '');
    state.clipboardKey = '';
    update({...state,keysError:conflict});
    await shot('mac-settings-key-result');
    assert(find('dialog[open]').innerText.includes(conflict) && find('#clipboardKeyStatus').innerText.includes('已保存'), 'missing Finder conflict or clipboard receipt');
    click('close'); click('editSendKeys');
    assert(find('dialog').innerText.includes(conflict) && !find('#clipboardKeyModifiers').value, 'reopening lost error or disable state');
    choose('filesKeyModifiers','');
    click('save-filesKey'); expect('sendKey','filesKey','');
    window.airclipKeyResult('filesKey', '');
    update({...state, filesKey:''});
    assert(!find('dialog[open]').innerText.includes(conflict) && find('#filesKeyStatus').innerText.includes('已保存'), 'stale Finder conflict');
    click('close'); update();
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
      click('nav1');
      update({tasks:[{...task, Batch:'two', Total:2}, {...task, Batch:'two', Total:2, ID:'other'}]});
      await shot('mac-live-' + suffix);
      click('detail'); await shot('mac-detail-' + suffix);
      update(); click('tab1'); await shot('mac-sent-' + suffix);
      click('nav2'); await shot('mac-devices-' + suffix);
      click('nav3'); await shot('mac-settings-' + suffix);
    }
    await request('resize', {width: 1040, height: 700, zoom: 1 / initial});
    await pause(180);
    click('nav0');
    update({theme: 'dark'});
    assert(document.documentElement.classList.contains('dark'), 'dark mode');
    await shot('mac-dark');
    const reason = '通道策略未启用局域网，请在对方设备上启用局域网直连';
    update({devices:[{...device,mask:0,blockedReason:reason}]});
    assert(find('.connection').innerText.includes(reason) && find('.channel').innerText.includes('无可用通道'), 'masked LAN advertised as usable');
    click('nav2'); assert(find('.peer').innerText.includes('无可用通道'), 'device policy hidden'); click('nav0');
    update({devices:[{...device,mask:1,blockedReason:''}]});
    assert(find('.channel').innerText.includes('局域网直连') && !find('.connection').innerText.includes(reason), 'restored policy not rendered');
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
    click('retry'); expect('retry', 'sent');
    click('dismiss'); click('close'); assert(!requests.length, 'dismiss without confirmation');
    click('dismiss'); click('confirmDismiss'); expect('dismiss', 'sent');
    const finished = {...task, ID:'done', Batch:'set', Total:3, State:'done', Size:100, Bytes:100, Speed:0};
    const first = {...task, ID:'first', Batch:'set', Total:3, Size:100, Bytes:20};
    const second = {...first, ID:'second', Bytes:30};
    const remote = {...task, ID:'remote', State:'paused', RemotePaused:true, Pausable:false};
    const both = {...remote, LocalPaused:true, Pausable:true};
    update({tasks:[both]});
    assert(find('.task').innerText.includes('双方已暂停') && button('resume').title === '解除本机暂停', 'local pause obscured');
    update({tasks:[{...both, Bytes:1}]});
    assert(find('.task').innerText.includes('双方已暂停'), 'pause state lost on progress tick');
    click('resume'); expect('resume','remote');
    click('bulkResume'); expect('resume','',JSON.stringify({ids:['remote'],whole:true}));
    update({tasks:[remote]}); click('bulkResume');
    assert(!requests.length && !button('resume'), 'remote pause released locally');
    const carrier = {...first, Sending:false, WholePaused:true};
    update({tasks:[carrier]}); click('detail'); click('bulkResume');
    assert(!requests.length, 'detail released whole batch');
    click('back'); click('bulkResume'); expect('resume','',JSON.stringify({ids:['first'],whole:true}));
    const batch = [finished, first, second, remote];
    const expectGroup = (op, ids, whole) => expect(op, '', JSON.stringify({ids, whole}));
    update({tasks:batch});
    assert(document.querySelectorAll('.task').length === 2 && find('.track').getAttribute('aria-valuenow') === '50', 'batch summary');
    click('bulkPause'); click('bulkCancel'); assert(!requests.length && !find('dialog[open]'), 'empty selection accepted');
    find('[data-task=set]').click();
    update({tasks:[finished, first, {...second, Bytes:60}, remote]});
    assert(find('[data-task=set]').checked && find('.track').getAttribute('aria-valuenow') === '60', 'batch tick lost selection');
    click('bulkPause'); expectGroup('pause', ['first','second'], true);
    update({tasks:[finished, {...first, State:'paused'}, second, remote]});
    click('bulkResume'); expectGroup('resume', ['first'], true);
    click('detail');
    assert(document.querySelectorAll('.task').length === 3 && find('[data-task=done]').disabled, 'detail includes wrong rows');
    find('[data-task=second]').click(); click('bulkPause'); expectGroup('pause', ['second'], false);
    click('all'); click('bulkCancel'); click('close'); assert(!requests.length, 'bulk cancel without confirmation');
    click('bulkCancel'); update({tasks:[remote]}); click('confirmBulkCancel'); expectGroup('cancel', ['first','second'], false);
    assert(!button('back') && !button('resume') && !find('[data-task=remote]').checked, 'stale detail or remote control');
    update({tasks:batch}); click('detail'); click('back'); click('all'); click('bulkCancel'); click('confirmBulkCancel');
    expectGroup('cancel', ['first','second','remote'], true);
    update({tasks:[], records:[{...records[0], State:'failed', Note:'<b id="unsafe">failed</b>'}]});
    assert(!button('retry') && button('dismiss') && !find('#unsafe'), 'unsafe receive failure');
    update({page:'record:received1'});
    assert(button('tab2').ariaPressed === 'true' && find('.record[aria-current]').innerText.includes(records[1].Name), 'notification receipt');
    update({page:'record:sent'});
    assert(button('tab1').ariaPressed === 'true' && find('.record[aria-current]').innerText.includes('待重试'), 'notification sent');
    update({page:'record:removed'});
    assert(button('tab0').ariaPressed === 'true' && !find('.record[aria-current]'), 'deleted notification target');
    click('nav0'); update({page:'transfers'}); assert(button('tab0').ariaPressed === 'true', 'transfers navigation');
    click('tab1'); click('retry'); expect('retry', 'sent');
    update({records:[{...model.records[3], Route:''}]});
    assert(find('.record').innerText.includes('未连接') && !find('.record').innerText.includes('局域网'), 'invented route for a timeout');
    update({records:[{...records[0],Route:'',CanCopy:false,ClipboardFailed:true,Note:'请对方重发'}]}); click('tab2');
    assert(find('.record').innerText.includes('未知通道') && find('.record').innerText.includes('请对方重发') && !button('copy'), 'unrecoverable text offered a copy action');
    update();
    click('tab2');
    assert(document.querySelectorAll('.record').length === 3 && !button('retry'), 'wrong record filter');
    for (const action of ['copy','openFile','reveal']) { click(action); expect(action, 'received0'); }
    click('clear'); expect('clear');
    click('nav2'); click('import'); expect('import');
    click('rename');
    for (const value of ['  ', '名'.repeat(49)]) {
      find('#deviceName').value = value; click('saveName');
      assert(find('dialog[open] #hint').innerText && !requests.length, 'invalid name accepted');
    }
    find('#deviceName').value = '  书房电脑  '; click('saveName'); expect('rename', '', '书房电脑');
    click('pairURI'); expect('pairURI');
    assert(!document.body.innerText.includes('airclip://'), 'pairing secret on page');
    const offline = {...device, available: false, presence: '离线', alias: '我的手机'};
    const other = {...device, id: 'two'}, hidden = {...device, id: 'hidden', hidden: true};
    const stale = {...offline, id: 'stale', alias: ''};
    update({devices: [offline, other, hidden, stale]});
    assert(!find('section [data-id=hidden]') && !find('section [data-id=stale]') && !find('section [data-id=phone]'), 'old devices clutter list');
    click('showArchived');
    click('manageDevice', '[data-id=phone]');
    assert(find('#deviceName').value === offline.alias, 'alias not editable');
    find('#deviceName').value = ''; click('saveName'); expect('alias', 'phone');
    click('manageDevice', '[data-id=two]'); find('#deviceName').value = '备用手机';
    click('saveName'); expect('alias', 'two', '备用手机');
    click('manageDevice', '[data-id=phone]'); click('pin'); expect('pin', 'phone');
    click('manageDevice', '[data-id=phone]'); click('hide'); click('close');
    assert(!requests.length, 'hide without confirmation');
    click('manageDevice', '[data-id=phone]'); click('hide'); click('confirmDevice'); expect('hide', 'phone');
    click('restore'); expect('restore', 'hidden');
    click('manageDevice', '[data-id=stale]'); click('remove'); click('confirmDevice'); expect('remove', 'stale');
    click('manageDevice', '[data-id=stale]'); click('remove');
    update({devices: [offline, other, hidden, {...stale, available: true}]});
    click('confirmDevice'); assert(!requests.length, 'removed a newly online device');
    update({devices: [offline, other, hidden, stale]});
    click('nav0');
    assert(find('.target').innerText.includes(offline.alias) && find('.connection').innerText.includes('15 秒'), 'offline target hint');
    click('picker'); expect('picker', 'phone'); click('push'); expect('push', 'phone');
    window.airclipDrag(true);
    assert(find('#drag').innerText.includes(offline.alias) && find('#drag').innerText.includes('phone'), 'drag target lost alias or ID');
    window.airclipDrag(false);
    click('target');
    assert(!find('dialog [data-id=hidden]') && !find('dialog [data-id=stale]'), 'unavailable candidate');
    update({devices: [other, {...stale, keep: true}, hidden], target: hidden.id, defaultTarget: ''});
    assert(button('picker').disabled && button('push').disabled, 'hidden target was replaced');
    click('select', '[data-id=stale]'); expect('select', 'stale');
    click('nav2'); click('manageDevice', '[data-id=stale]'); click('unpin'); expect('unpin', 'stale');
    update({ready: false, qrReady: false});
    assert(!button('pairURI') && button('rename').disabled, 'pairing enabled while unavailable');
    update();
    click('nav3'); click('permission'); expect('permission');
    find('[data-toggle=auto]').click(); expect('auto', '', 'false');
    update({waitID:'w1', waitingFor:'<img id="unsafe">', activePort:1234, lanPort:4567, cacheDays:7, cacheMB:2048});
    assert(!find('#unsafe') && find('.wait').innerText.includes('15 秒'), 'unsafe wait panel');
    click('cancelWait'); expect('cancelWait','w1');
    for (const op of ['open','directory','configuration','clean']) {click(op);expect(op);}
    click('limits');
    for (const [key,min,max] of [['lanPort',1,65535],['cacheDays',1,365],['cacheMB',64,102400]]) {
      for (const value of [min-1,max+1,1.2,'']) {
        find('#'+key).value=value;click('saveLimits');
        assert(find('#hint').innerText && !requests.length,'bad limits accepted');
      }
      find('#'+key).value=max;
    }
    click('saveLimits');expect('limits','',JSON.stringify({lanPort:65535,cacheDays:365,cacheMB:102400}));
    for (const legacy of [undefined, false, true]) {
      update({allowFilePull:legacy, auto:false});
      assert(!find('[data-toggle=pullPermission]') && !button('confirmPull') && !find('dialog[open]') && !requests.length, 'legacy pull permission restored');
      assert(!find('[data-toggle=auto]').checked && find('main').innerText.includes('普通文件'), 'sharing scope missing with auto-copy off');
    }
    click('batchMode','[data-value=immediate]');expect('batchMode','','immediate');
    click('singleImageMode','[data-value=file]');expect('singleImageMode','','file');
    const status = () => ['--ok','--warn','--danger'].map(k => getComputedStyle(document.documentElement).getPropertyValue(k)).join();
    for (const theme of ['light','dark','system']) {
      const colors=new Set();
      for (const accent of ['indigo','violet','teal','green','rose','amber']) {
        const before = status();
        click('accent',`[data-value=${accent}]`);expect('accent','',accent);
        const active = document.querySelectorAll('[data-action=accent][aria-pressed=true]');
        assert(active.length === 1 && active[0].dataset.value === accent && getComputedStyle(active[0].querySelector('svg')).visibility === 'visible', 'accent feedback before host reply');
        assert(before === status(), 'accent changed status colors');
        update({theme,accent});
        colors.add(getComputedStyle(document.documentElement).getPropertyValue('--accent'));
      }
      assert(colors.size===6,'missing accent');
    }
    update();
    find('[data-toggle=dragEnabled]').click(); expect('dragEnabled', '', 'false');
    find('[data-toggle=autostart]').click(); expect('autostart', '', 'true');
    click('theme', '[data-value=dark]'); expect('theme', '', 'dark');
    click('keys'); find('#ctrl').click(); find('#shift').click(); click('saveKeys');
    assert(find('dialog[open] #hint').innerText && !requests.length, 'empty modifier accepted');
    find('#cmd').click(); update({tasks: []}); click('saveKeys'); expect('dragKey', '', 'cmd');
    await checkSettingsInteraction();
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
