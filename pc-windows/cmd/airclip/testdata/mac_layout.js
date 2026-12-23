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
      `expected ${op} ${id}, got ${result?.op}`);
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
  const network = {deviceID:'mac-' + 'a'.repeat(48), serverURL:'https://example.invalid/path', hasToken:true,
    status:'已连接', connected:true, disconnected:false, sendLANOnly:true, relayMaxThreads:6, session:'101', groupEpoch:'8'};
  const model = {
    network,
    historyRevision:'42', ready: true, qrReady: true, lanReady: true, defaultTarget: device.id, target: device.id,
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
  const seen = new Set();
  const receive = (op, id = '', session = network.session) => {
    const request = requests.shift();
    assert(!requests.length && request?.op === op && request.id === id && request.session === session &&
      request.groupEpoch === network.groupEpoch && request.requestID && !seen.has(request.requestID), `bad ${op} request`);
    seen.add(request.requestID);
    const reply = fields => window.airclipNetworkResult({op, requestID:request.requestID, session, groupEpoch:network.groupEpoch, error:'', ...fields});
    return {reply,value:request.value};
  };
  async function checkNetworkInteraction() {
    const dialog = find('dialog'), main = find('main');
    update(); click('nav3');
    click('copyID'); expect('copyID',network.deviceID);
    for (const op of ['about','quit']) { click(op); expect(op); }
    click('jump','[data-id="4"]');
    assert(document.activeElement === find('#group4') && main.scrollTop > 0, 'settings jump failed');
    update({network:{...network,status:'已连接，通道同步失败，将自动重试'}});
    assert(document.activeElement === find('#group4') && button('editServer').innerText.includes('同步失败'), 'lost anchor focus or sync warning');
    find('[data-toggle=lanOnly]').click();
    const lan = receive('lanOnly');
    assert(lan.value === 'false' && find('[data-toggle=lanOnly]').checked, 'optimistic LAN toggle');
    lan.reply({error:'保存失败'});
    assert(find('#toast').textContent.includes('保存失败'), 'missing host error');
    click('disconnect'); receive('disconnect');
    update({network:{...network,disconnected:true,session:'102'}});
    click('editVps'); assert(!dialog.open && !requests.length, 'disconnected VPS');
    click('reconnect'); receive('reconnect','','102');
    update(); click('threads');
    const slider = find('#threads');
    assert(slider.min === '1' && slider.max === '12' && slider.value === '6', 'wrong thread range');
    slider.value = 12; slider.dispatchEvent(new Event('input'));
    click('saveThreads'); const threads = receive('threads');
    assert(threads.value === '12', 'thread count'); threads.reply();
    click('editServer');
    const url = find('#serverURL'), secret = find('#secret');
    assert(url.value === network.serverURL && !secret.value && secret.type === 'password', 'bad server form');
    await shot('mac-connection');
    const top = main.scrollTop;
    url.focus(); url.dispatchEvent(new CompositionEvent('compositionstart'));
    url.value = 'https://example.invalid/测试'; url.setSelectionRange(10,12);
    update({network:{...network,status:'重连中',connected:false},tasks:[]});
    assert(document.activeElement === url && url.value.endsWith('测试') && url.selectionStart === 10 && main.scrollTop === top, 'snapshot interrupted editing');
    url.dispatchEvent(new CompositionEvent('compositionend'));
    for (const invalid of ['ftp://x','http:///path','https://me@example.invalid','http://x?a=1','http://x#part','http://x:0','https://x:']) {
      url.value = invalid; click('saveServer'); assert(!requests.length && find('#hint').textContent, 'invalid endpoint');
    }
    url.value = network.serverURL;
    click('showToken'); const late = receive('showToken');
    secret.value = 'typed'; secret.dispatchEvent(new Event('input'));
    late.reply({token:'ignored'}); assert(secret.value === 'typed', 'token overwrote user input');
    window.airclipClearSecrets();
    click('showToken'); receive('showToken').reply({token:'sample'});
    assert(secret.value === 'sample' && secret.type === 'text', 'reveal missing');
    click('showToken'); assert(secret.type === 'password', 'hide missing');
    click('saveServer'); const saved = receive('server');
    assert(JSON.parse(saved.value).token === '', 'read-only secret sent');
    saved.reply({error:'写入失败'});
    assert(dialog.open && !url.disabled && find('#hint').textContent === '写入失败', 'lost failed edit');
    click('generateToken'); receive('generateToken').reply({token:'proposal',generated:true});
    assert(secret.value === 'proposal' && !requests.length, 'generated token saved without consent');
    click('saveServer'); const change = receive('server');
    const fields = JSON.parse(change.value);
    assert(fields.serverURL === network.serverURL && fields.token === 'proposal' && fields.disconnected === false, 'bad server payload');
    update({network:{...network,groupEpoch:'9',session:'103'}});
    assert(!dialog.open && !secret.value, 'group change retained secrets');
    change.reply({groupEpoch:'9',session:'103'});
    assert(find('#toast').textContent === '连接设置已保存', 'session change lost server save feedback');
    update(); click('editServer'); click('showToken'); const old = receive('showToken');
    click('close'); click('editServer'); old.reply({token:'ignored'});
    assert(!find('#secret').value, 'closed form accepted old result');
    click('close'); click('editVps');
    assert(find('#mb').disabled && find('#hours').disabled && button('vpsSet').disabled, 'writing before read');
    click('vpsGet'); const stale = receive('vpsGet');
    update({network:{...network,disconnected:true,session:'102'}}); update(); click('editVps');
    stale.reply({mb:100,hours:10}); assert(button('vpsSet').disabled, 'stale read accepted');
    const values = {mb:100,hours:2,totalBytes:1024*mb};
    click('vpsGet'); receive('vpsGet').reply(values);
    assert(find('#mb').value === '100' && find('#hours').value === '2' && find('#vpsInfo').innerText.includes('总容量'), 'missing VPS limits');
    await shot('mac-server-limits');
    for (const [m,h] of [[49,1],[50.5,1],[50,0],[50,1.5],[50,2562048],[8796093022208,1]]) {
      find('#mb').value=m; find('#hours').value=h; click('vpsSet');
      assert(!requests.length && find('#hint').textContent, 'bad limits');
    }
    find('#mb').value=50; find('#hours').value=1; click('vpsSet'); const write = receive('vpsSet');
    assert(write.value === JSON.stringify({mb:50,hours:1}), 'wrong server limits');
    write.reply(values); assert(dialog.open && button('vpsSet').disabled, 'ignored server mismatch');
    click('vpsGet'); receive('vpsGet').reply(values);
    click('vpsSet'); receive('vpsSet').reply(values); assert(!dialog.open, 'matching VPS response');
    await checkPolicyInteraction();
  }
  async function checkPolicyInteraction() {
    const peer = {...device,id:'peer-123456',available:false,lanOnline:false,serverOnline:true,policyMask:0,mask:1};
    const state = {devices:[peer, {...device,id:'peer-654321',mask:0,policyMask:6,pending:true}],target:peer.id};
    update(state); click('nav0');
    assert(find('.presence').innerText.includes('仅服务器在线') && find('.connection').innerText.includes('15 秒'), 'server misreported as LAN');
    click('picker'); expect('picker',peer.id);
    update({...state,lanReady:false});
    assert(find('.presence').innerText.includes('仅服务器在线') && button('picker').disabled && button('push').disabled &&
      find('.channel').innerText.includes('无可用通道'), 'server-only device misreported without discovery');
    const direct = {...peer,mask:0,policyMask:2,canDirect:true};
    update({...state,lanReady:false,devices:[direct]});
    assert(find('.presence').innerText.includes('仅服务器在线') && find('.channel').innerText.includes('尝试 P2P 直连') &&
      find('.connection').innerText.includes('不会自动中转') && !requests.length, 'P2P advertised as LAN or auto relay');
    click('picker'); expect('picker',peer.id); click('push'); expect('push',peer.id);
    click('nav2'); assert(find('.peer').innerText.includes('可尝试 P2P 直连') && !find('.peer').innerText.includes('无可用通道'), 'P2P peer shown as blocked'); click('nav0');
    update({...state,devices:[{...direct,mask:1,policyMask:7,canStore:true}]});
    assert(find('.channel').innerText.includes('P2P 直连') && !button('storeWait'), 'LAN discovery or storage displaced P2P');
    update({...state,devices:[{...direct,serverOnline:false}]});
    assert(button('picker').disabled && button('push').disabled, 'off-server P2P was offered');
    update({...state,devices:[{...direct,lanOnline:true,available:true,mask:1,policyMask:3}]});
    assert(find('.channel').innerText.includes('局域网直连') && !find('.channel').innerText.includes('P2P'), 'P2P displaced live LAN');
    update({...state,devices:[{...direct,lanOnline:true}]});
    assert(find('.channel').innerText.includes('P2P 直连'), 'masked live LAN displaced P2P');
    const eligible = {...peer,serverOnline:false,mask:0,policyMask:4,canStore:true};
    update({...state,lanReady:false,devices:[eligible],waitID:'storage-pending',waitingFor:eligible.name});
    assert(find('.channel').innerText.includes('需手动选择') && find('.connection').innerText.includes('15 秒') &&
      !button('storeWait') && !requests.length, 'manual storage confused with automatic relay or web consent');
    click('cancelWait'); expect('cancelWait','storage-pending');
    click('picker'); expect('picker',peer.id); click('push'); expect('push',peer.id);
    update({...state,devices:[{...eligible,mask:1,policyMask:5}]});
    assert(find('.channel').innerText.includes('局域网直连') && find('.connection').innerText.includes('可选公网暂存'), 'lost LAN wait path');
    update({...state,ready:false,devices:[eligible]});
    assert(button('picker').disabled && button('push').disabled, 'storage bypassed helper readiness');
    const manual = {...peer,address:'10.77.0.2:18443',lanOnline:true,available:true};
    update({...state,lanReady:false,devices:[manual]});
    assert(find('.presence').innerText.includes('局域网在线') && find('.channel').innerText.includes('局域网直连'), 'manual LAN hidden');
    click('picker'); expect('picker',peer.id); click('push'); expect('push',peer.id);
    update({...state,lanReady:false,devices:[{...manual,mask:0,available:false}]});
    assert(button('picker').disabled && button('push').disabled, 'manual address bypassed policy');
    update(state); click('nav2');
    assert(find('section').innerText.includes('待同步') && find('section').innerText.includes('无可用通道'), 'pending or blocked device missing');
    click('manageDevice','[data-id=peer-123456]');
    assert(!find('dialog [data-action=remove]'), 'removed server-online device');
    click('manual');
    for (const address of ['host:1','127.0.0.1:0','10.0.0.1:65536','999.0.0.1:10','::1:100']) {
      find('#address').value = address; click('saveAddress'); assert(!requests.length && find('#hint').textContent, 'invalid manual address');
    }
    const address = '[::1]:18088';
    find('#address').value = address; click('saveAddress');
    const save = receive('address',peer.id); assert(save.value === JSON.stringify({address}), 'missing IPv6 address'); save.reply();
    click('nav3');
    const open = () => click('policy','[data-id=peer-123456]');
    const set = mask => { for (let i=0;i<3;i++) find('#channel'+i).checked = !!(mask & (1<<i)); };
    open();
    assert(find('#channel0').checked && !find('#channel1').checked && !find('#channel2').checked, 'default policy wrong');
    set(0); click('savePolicy'); assert(!requests.length, 'empty policy');
    for (let mask=1;mask<=7;mask++) {
      if (mask>1) open();
      set(mask); click('savePolicy'); const policy = receive('route',peer.id);
      assert(policy.value === JSON.stringify({mask}), 'wrong policy or clobbered manual address'); policy.reply();
    }
    update({...state,network:{...network,serverURL:''}});
    assert(!button('disconnect') && !button('reconnect'), 'invalid disconnect without server');
    open(); set(6); click('savePolicy');
    assert(!requests.length && find('#hint').textContent.includes('局域网'), 'LAN removed without server'); click('close');
    const conflict = {...peer,policyMask:3,conflict:4};
    update({devices:[conflict]}); open();
    const summary = find('.policy-summary').innerText;
    assert(summary.includes('本机') && summary.includes('对方') && summary.includes('中转'), 'missing conflict choices');
    await shot('mac-policy-conflict');
    click('useRemote'); click('useLocal'); assert(find('#channel0').checked && !find('#channel2').checked, 'wrong local preset');
    click('useRemote'); click('savePolicy'); const answer = receive('resolve',peer.id);
    assert(answer.value === JSON.stringify({mask:4}), 'wrong conflict resolution'); answer.reply();
    open(); update(state); click('savePolicy'); assert(!requests.length && find('#hint').innerText.includes('变化'), 'stale conflict resolved');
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
      const compact = innerWidth <= 720;
      const checkRail = small => {
        const aside = find('aside');
        assert(document.body.classList.contains('compact') === small && button('menu').getAttribute('aria-expanded') === String(!small), 'sidebar state');
        assert(document.querySelectorAll('nav button').length === 4 && (getComputedStyle(find('nav .caption')).display === 'none') === small, 'sidebar navigation');
        assert(aside.scrollWidth <= aside.clientWidth+1 && aside.scrollHeight <= aside.clientHeight+1, `sidebar overflow ${suffix}`);
      };
      click('nav0'); checkRail(compact);
      click('menu'); update({tasks:[]}); checkRail(!compact);
      if (innerWidth < 400) await shot('mac-small-expanded');
      click('menu'); update(); checkRail(compact);
      assert(!requests.length, 'sidebar preference persisted');
      const [left, right] = document.querySelectorAll('.home > div');
      assert((right.offsetLeft > left.offsetLeft) === (innerWidth >= 660), 'wrong home layout');
      await shot('mac-home-' + suffix);
      click('nav1');
      update({tasks:[{...task, Batch:'two', Total:2}, {...task, Batch:'two', Total:2, ID:'other'}]});
      await shot('mac-live-' + suffix);
      click('detail'); await shot('mac-detail-' + suffix);
      update(); click('tab1'); await shot('mac-sent-' + suffix);
      click('nav2'); await shot('mac-devices-' + suffix);
      click('nav3');
      assert(button('editServer') && find('section').innerText.includes(network.deviceID), 'missing server settings or full local ID');
      await shot('mac-settings-' + suffix);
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
    const phone = {...device,canPull:true,canDefaultPull:true,pullKey:'opaque-a'};
    const phones = [phone, {...phone,id:'and-other',pullKey:'opaque-b',available:false,serverOnline:true},
      {...phone,id:'hidden',hidden:true}, {...phone,id:'blocked',canPull:false},
      {...phone,id:'and-pc',platform:'windows',pullKey:'opaque-pc'}, {...phone,id:'away',available:false,keep:true}];
    update({devices:phones,target:''});
    click('choosePhone');
    assert(!requests.length && find('dialog').innerText.includes('前台') &&
      document.querySelectorAll('dialog [data-action=pullPhone]').length === 3, 'pull must include a visible LAN desktop');
    update({devices:phones.filter(d => d.id !== 'and-other'),target:''});
    assert(!find('dialog [data-id=and-other]') && !requests.length, 'stale phone still available');
    update({devices:phones,target:''});
    click('pullPhone','[data-id=and-other]');
    assert(requests[0]?.session === network.session && requests[0]?.groupEpoch === network.groupEpoch &&
      requests[0].pullKey === 'opaque-b' && requests[0].useDefault === false, 'unbound phone request');
    expect('pullPhone','and-other');
    const saved = {devices:phones,target:'and-pc',defaultTarget:'and-pc',defaultPull:phone.id};
    update(saved);
    click('pullDefault');
    assert(requests[0]?.useDefault === true && requests[0].pullKey === phone.pullKey, 'wrong default identity');
    expect('pullPhone',phone.id);
    click('choosePhone');
    assert(!find('dialog').innerHTML.includes('opaque-'), 'phone key in markup');
    click('defaultPull','[data-id=and-other]');
    assert(requests[0]?.expectedPull === phone.id && requests[0].pullKey === 'opaque-b', 'wrong old or new binding');
    expect('defaultPull','and-other');
    click('choosePhone');
    update({...saved,devices:[{...phone,pullChanged:true},phones[1]]});
    assert(!find('dialog').open && !button('pullDefault') && !requests.length, 'changed identity still active');
    click('choosePhone');
    assert(find('dialog').innerText.includes('身份已变化') && !find('dialog [data-id=phone]'), 'identity mismatch not explained');
    click('defaultPull','[data-id=""]');
    assert(requests[0]?.expectedPull === phone.id, 'unbound clear');
    expect('defaultPull');
    update({...saved,phonePullBusy:true});
    assert(button('choosePhone').disabled && button('pullDefault').disabled, 'duplicate pull enabled');
    update({devices:phones}); click('choosePhone');
    update({devices:phones,network:{...network,session:'102'}});
    assert(!find('dialog').open && !requests.length, 'phone chooser survived a different session');
    update();
    const invite = {id:'invite-a',device:'phone',target:'and-123456',batch:'group',kind:'file',name:'<img id="unsafe">.pdf',
      size:2048,index:0,total:3,route:'stream'};
    const invitationState = {tasks:[],records:[],relayInvites:[invite]};
    update(invitationState);
    assert(!requests.length && button('invitations') && !button('receiveRelay'), 'invitation accepted on arrival');
    click('invitations');
    const staleButton = button('receiveRelay');
    assert(!requests.length && staleButton.innerText.includes('接收当前 1 项') && !find('#unsafe') &&
      find('.invitation').innerText.includes('已到 1 / 3 项') && find('.invitation').innerText.includes('2.0 KB') &&
      !find('.task') && !find('.record') && !find('.count').textContent, 'partial invitation blocked or treated as a transfer');
    const revised = {...invite,id:'invite-b'};
    const more = {...invite,id:'invite-c',index:1,name:'design.png'};
    const otherInvite = {...invite,id:'invite-d',target:'and-654321',batch:'other',total:1,kind:'text',name:'剪贴板文本'};
    const revisedState = {...invitationState,relayInvites:[more,revised,otherInvite]};
    update(revisedState);
    staleButton.click();
    assert(!requests.length && document.querySelectorAll('.invitation').length === 2 &&
      button('receiveRelay').innerText.includes('接收当前 2 项') && button('receiveRelay').dataset.id === revised.id &&
      find('.invitation').innerText.includes('123456') && find('.invitation').innerText.includes('design.png'), 'stale or crossed invitation');
    await shot('mac-invitations');
    click('receiveRelay'); button('ignoreRelay').click();
    assert(requests[0]?.session === network.session && requests[0]?.groupEpoch === network.groupEpoch, 'missing invitation session');
    expect('receiveRelay',revised.id);
    click('ignoreRelay','[data-id=invite-d]'); expect('ignoreRelay',otherInvite.id);
    const sentItem = {...invite,id:'sent-a',device:'<img id="unsafe">',total:2,expiresAtMs:Date.now() + 3600000};
    const sentState = {relayInvites:[{...invite,route:'offline',total:1}],outgoingLoaded:true,relayOutgoing:[sentItem,
      {...sentItem,id:'sent-b',index:1,inFlight:true},{...sentItem,id:'expired',expiresAtMs:1}]};
    update(sentState);
    assert(!requests.length && find('.invitation').innerText.includes('离线暂存') && !find('#unsafe') &&
      find('.outgoing').innerText.includes('2.0 KB') && find('.outgoing').innerText.includes('到期') &&
      find('section').innerText.includes('领取中') && document.querySelectorAll('[data-action=revokeRelay]').length === 1,
      'outgoing snapshot leaked markup, auto fetched, or enabled an expired or claimed entry');
    await shot('mac-outgoing');
    click('refreshRelay');
    assert(requests[0]?.session === network.session && requests[0]?.groupEpoch === network.groupEpoch, 'refresh session');
    expect('refreshRelay');
    click('revokeRelay');
    assert(requests[0]?.session === network.session && requests[0]?.groupEpoch === network.groupEpoch, 'revoke session');
    expect('revokeRelay',sentItem.id);
    const oldRevoke = button('revokeRelay');
    update({outgoingLoaded:true,relayOutgoing:[]});
    oldRevoke.click();
    assert(!requests.length && !button('revokeRelay') && find('section').innerText.includes('本次刷新没有'), 'stale revoke handle');
    update({...sentState,network:{...network,connected:false}});
    assert(!button('refreshRelay') && !button('revokeRelay') && !button('receiveRelay') && !button('ignoreRelay') &&
      !requests.length && !find('.outgoing'), 'stale relay controls on disconnect');
    update(); click('nav0');
    click('live');
    const pauseButton = button('pause');
    update({tasks: [{Bytes: 300 * mb, ...Object.fromEntries(Object.entries(task).filter(([key]) => key !== 'Bytes').reverse())}]});
    assert(pauseButton === button('pause') && find('.track').getAttribute('aria-valuenow') === '70', 'progress update replaced controls');
    click('pause'); expect('pause', 'job');
    update({tasks: [{...task, State: 'paused'}]}); click('resume'); expect('resume', 'job');
    click('cancel'); click('close'); assert(!requests.length, 'cancel without confirmation');
    click('cancel'); click('confirmCancel'); expect('cancel', 'job');
    click('retry'); expect('retry', 'sent');
    click('clear','[data-value=one]'); assert(requests[0].historyRevision === '42', 'missing native review revision'); expect('clear', 'sent', 'one');
    const finished = {...task, ID:'done', Batch:'set', Total:3, State:'done', Size:100, Bytes:100, Speed:0};
    const first = {...task, ID:'first', Batch:'set', Total:3, Size:100, Bytes:20};
    const second = {...first, ID:'second', Bytes:30};
    const remote = {...task, ID:'remote', State:'paused', RemotePaused:true, Pausable:false};
    const queued = {...task, State:'queued', Route:'relay', Bytes:task.Size, Note:'已完成', WholePaused:true};
    const stored = {...queued, State:'stored', Route:'offline', LocalPaused:true, RemotePaused:true};
    update({tasks:[queued]});
    const checkWaiting = (status, channel) => {
      const text = find('.task')?.innerText || '';
      assert(find('.count').textContent === '1' && text.includes(status) && text.includes(channel) &&
        !/已完成|已送达|已暂停|100%/.test(text), `incorrect waiting status: ${text}`);
      assert(!button('pause') && !button('resume') && !button('bulkPause') && !button('bulkResume'), 'waiting task pausable');
    };
    checkWaiting('请求已接纳，尚未交付', '公网中转');
    click('cancel'); click('confirmCancel'); expect('cancel', 'job');
    update({tasks:[{...queued, Cancellable:false}]});
    assert(!button('cancel') && !button('bulkCancel'), 'non-cancellable queue');
    update({tasks:[queued]}); click('cancel'); update({tasks:[stored]}); click('confirmCancel');
    assert(!requests.length && !button('cancel') && !button('bulkCancel'), 'stored task cancelled');
    checkWaiting('服务器暂存，等待对端接收', '离线暂存');
    update({tasks:[{...stored, Note:'已送达', Bytes:1}]});
    checkWaiting('服务器暂存，等待对端接收', '离线暂存');
    const waitingBatch = [finished, {...queued, Batch:'set'}, {...stored, ID:'held', Batch:'set'}];
    update({tasks:waitingBatch});
    assert(find('.count').textContent === '2' && !find('.task').innerText.includes('已完成'), 'waiting batch dropped');
    click('all'); click('bulkCancel'); click('confirmBulkCancel'); expect('cancel', '', JSON.stringify({ids:['job'], whole:true}));
    update({tasks:[first, ...waitingBatch]}); click('all'); click('bulkPause');
    expect('pause', '', JSON.stringify({ids:['first'], whole:true}));
    const both = {...remote, LocalPaused:true, Pausable:true};
    update({tasks:[both]});
    assert(find('.task').innerText.includes('双方已暂停') && button('resume').title === '解除本机暂停', 'local pause obscured');
    update({tasks:[{...both, Bytes:1}]});
    assert(find('.task').innerText.includes('双方已暂停'), 'pause state lost on progress tick');
    click('resume'); expect('resume','remote');
    click('all'); click('bulkResume'); expect('resume','',JSON.stringify({ids:['remote'],whole:true}));
    update({tasks:[remote]}); click('bulkResume');
    assert(!requests.length && !button('resume'), 'remote pause released locally');
    const carrier = {...first, Sending:false, WholePaused:true};
    update({tasks:[carrier]}); click('detail'); click('bulkResume');
    assert(!requests.length, 'detail released whole batch');
    click('back'); click('all'); click('bulkResume'); expect('resume','',JSON.stringify({ids:['first'],whole:true}));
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
    click('bulkResume'); assert(!requests.length, 'empty selection resumed other batches');
    find('[data-task=set]').click(); click('bulkResume'); expectGroup('resume', ['first'], true);
    click('detail');
    assert(document.querySelectorAll('.task').length === 3 && find('[data-task=done]').disabled, 'detail includes wrong rows');
    find('[data-task=second]').click(); click('bulkPause'); expectGroup('pause', ['second'], false);
    click('all'); click('bulkCancel'); click('close'); assert(!requests.length, 'bulk cancel without confirmation');
    click('bulkCancel'); update({tasks:[remote]}); click('confirmBulkCancel'); assert(!requests.length, 'stale cancellation accepted');
    assert(!button('back') && !button('resume') && !find('[data-task=remote]').checked, 'stale detail or remote control');
    update({tasks:batch}); click('detail'); click('back'); click('all'); click('bulkCancel'); click('confirmBulkCancel');
    const cancelled = requests.shift();
    assert(cancelled?.op === 'cancel' && cancelled.value === JSON.stringify({ids:['first','second'],whole:true}), 'mixed batch selection');
    expectGroup('cancel', ['remote'], true);
    update({tasks:[], records:[{...records[0], State:'failed', Note:'<b id="unsafe">failed</b>'}]});
    assert(!button('retry') && find('[data-action=clear][data-value=one]') && !find('#unsafe'), 'unsafe receive failure');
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
    click('clear'); expect('clear', '', 'received');
    click('nav2'); click('import'); expect('import');
    click('rename');
    for (const value of ['  ', '名'.repeat(49)]) {
      find('#deviceName').value = value; click('saveName');
      assert(find('dialog[open] #hint').innerText && !requests.length, 'invalid name accepted');
    }
    const saveName = (op, id, value) => {
      const input = find('#deviceName');
      input.value = value; click('saveName');
      const first = receive(op,id);
      assert(first.value === value.trim() && find('dialog[open]') && input.disabled && button('saveName').disabled, 'name closed before receipt');
      first.reply({error:'无法保存设备设置'});
      assert(document.activeElement === input && !input.disabled && input.value === value && find('#hint').innerText.includes('无法保存'), 'name lost after failure');
      click('saveName'); const retry = receive(op,id);
      first.reply(); assert(find('dialog[open]'), 'stale name receipt');
      assert(retry.value === value.trim(), 'retry changed name');
      retry.reply(); assert(!find('dialog[open]'), 'name stayed open after success');
    };
    saveName('rename','','  书房电脑  ');
    click('pairURI'); expect('pairURI');
    assert(!document.body.innerText.includes('airclip://'), 'pairing secret on page');
    const offline = {...device, available: false, presence: '离线', alias: '我的手机'};
    const other = {...device, id: 'two'}, hidden = {...device, id: 'hidden', hidden: true};
    const stale = {...offline, id: 'stale', alias: '', lastSeen:1700000000};
    update({devices: [offline, other, hidden, stale]});
    assert(!find('section [data-id=hidden]') && !find('section [data-id=stale]') && !find('section [data-id=phone]'), 'old devices clutter list');
    click('showArchived');
    assert(find('section [data-id=stale]').closest('.peer').innerText.includes('最后在线：2023') &&
      find('section [data-id=phone]').closest('.peer').innerText.includes('最后在线：未知'), 'offline history missing');
    click('manageDevice', '[data-id=phone]');
    assert(find('#deviceName').value === offline.alias, 'alias not editable');
    saveName('alias','phone','');
    click('manageDevice', '[data-id=two]'); saveName('alias','two','备用手机');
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
    assert(!find('#unsafe') && find('.wait').innerText.includes('15 秒') && !button('storeWait'), 'unsafe wait panel');
    assert(find('main').innerText.includes('超时不会自动上传') && find('main').innerText.includes('P2P 直连，失败不会自动中转'), 'missing storage disclosure');
    click('cancelWait'); expect('cancelWait','w1');
    for (const op of ['open','directory','configuration','clean']) {click(op);expect(op);}
    click('limits');
    for (const [key,min,max] of [['lanPort',1,65535],['cacheDays',1,365],['cacheMB',64,102400]]) {
      for (const value of [min-1,max+1,1.2,'']) {
        find('#'+key).value=value;click('saveLimits');
        assert(find('#hint').innerText && !requests.length && document.activeElement === find('#'+key) &&
          find('#'+key).getAttribute('aria-invalid') === 'true','bad limits accepted or missing focus');
      }
      find('#'+key).value=max;
    }
    const limits = {lanPort:65535,cacheDays:365,cacheMB:102400};
    click('saveLimits'); const failed = receive('limits');
    assert(failed.value === JSON.stringify(limits) && find('dialog[open]') && button('saveLimits').disabled, 'limits closed before receipt');
    update({activePort:1234,lanPort:4567,cacheDays:7,cacheMB:2048});
    failed.reply({error:'无法保存端口与缓存设置'});
    assert(document.activeElement === find('#hint') && !button('saveLimits').disabled &&
      Object.entries(limits).every(([key,value]) => find('#'+key).valueAsNumber === value), 'failed save lost values or focus');
    click('saveLimits'); const retry = receive('limits');
    assert(retry.value === JSON.stringify(limits), 'retry changed limits');
    retry.reply(); assert(!find('dialog[open]') && find('#toast').innerText.includes('重启'), 'limits stayed open or lost restart hint');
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
    await checkNetworkInteraction();
    await request('resize', {width:680,height:510,zoom:2 / initial});
    await pause(180);
    for (const op of ['editServer','editVps','policy','threads']) {
      click(op); await shot('mac-small-' + op.toLowerCase()); click('close');
    }
    await request('resize', {width:1040,height:700,zoom:1 / initial});
    await pause(180);
    update({permission: true, dragEnabled: false, dragListening: false, dragDetected: false});
    assert(find('main').innerText.includes('输入监控已授权 · 拖拽快捷键已关闭') && !button('permission'), 'disabled drag status');
    update({permission: true, dragEnabled: true, dragListening: false, dragDetected: false});
    assert(find('main').innerText.includes('输入监控已授权 · 等待监听启动'), 'waiting drag status');
    update({permission: true, dragEnabled: true, dragListening: true, dragDetected: false});
    assert(find('main').innerText.includes('输入监控已授权 · 正在监听拖拽快捷键'), 'listening drag status');
    update({permission: true, dragEnabled: true, dragListening: true, dragDetected: true});
    assert(find('main').innerText.includes('输入监控已授权 · 本次启动已识别拖拽快捷键'), 'detected drag status');
    update({dragAccepted: true});
    assert(find('main').innerText.includes('投递浮窗已接收文件，发送结果请看记录'), 'accepted drop status');
    update({permission: false, dragEnabled: true, dragListening: false, dragDetected: false, dragAccepted: false});
    assert(button('permission') && !find('main').innerText.includes('输入监控已授权 ·'), 'permission status fallback');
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
