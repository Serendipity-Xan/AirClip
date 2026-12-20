// Installed in the isolated test WebView before desktop.js. No application
// command is forwarded to Go. Only the test runner can resize/capture/finish.
(() => {
  const post = (op, fields = {}) => chrome.webview.postMessage(JSON.stringify({op, ...fields}));
  const request = (op, fields) => new Promise(resolve => {
    window.layoutResume = resolve;
    post(op, fields);
  });
  const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
  const find = selector => document.querySelector(selector);
  let scene = 'startup';
  const issue = info => post('issue', {info: `${scene}: ${info}`});
  const check = (ok, info) => { if (!ok) issue(info); };
  window.addEventListener('error', event => issue(event.error?.stack || event.message));
  window.addEventListener('unhandledrejection', event => issue(event.reason?.stack || event.reason));

  const start = Date.now(), mb = 1024 * 1024;
  const phone = {id: 'android-3c7ad2', name: 'Pixel 9 Pro', platform: 'Android', mask: 7,
    lan: true, online: true, available: true, presence: '局域网在线', source: 'pc-f882a1'};
  const snapshot = {
    name: '工作室电脑', id: 'pc-f882a1', target: phone.id, theme: 'dark', version: 1,
    server: 'https://clip.example.invalid', online: true, disconnect: false,
    dir: 'D:\\Downloads\\AirClip', configPath: 'D:\\AirClip\\config.json',
    filesKey: 'Ctrl+Alt+S', clipboardKey: 'Ctrl+Alt+V', dragKey: 'Alt+MouseLeft', dragEnabled: true,
    atomic: true, bitmap: false, lanOnly: false, lanPort: 18443, cacheDays: 7, cacheMB: 2048, relayThreads: 4,
    devices: [phone,
      {id: 'pad-1b75dc', name: '阅读平板', platform: 'Android', presence: '公网在线', mask: 6, online: true, available: true},
      {id: 'pc-571b92', name: '旅行笔记本', platform: 'Windows', presence: '离线', mask: 7, pending: true, keep: true, available: true}],
    tasks: [{Batch: 'video', ID: 'video:0', Name: '海岸日落 · 4K.mp4', Peer: phone.name,
      Size: 640 * mb, Bytes: 384 * mb, Speed: 32 * mb, State: 'running', Route: 'lan', Sending: true, Total: 1}],
  };
  const names = ['冬日相册.zip', '产品方案.pdf', '山间小路.jpg', '旅行日记.md', '设计稿.png', '现场录音.m4a', '演示文稿.pptx', 'IMG_0532.jpg'];
  const history = Array.from({length: 16}, (_, i) => ({
    Name: names[i % names.length], Peer: i % 5 ? phone.name : '阅读平板', Size: (i + 1) * 395134,
    Sending: i % 2 === 0, At: new Date(start - (i < 10 ? 86400000 : 0) - (16 - i) * 243000).toISOString(),
    Route: ['p2p', 'offline', 'lan', 'lan', 'relay', 'stream', 'stream', 'p2p'][i % 8],
    Fallback: i === 13 ? 'P2P 连接超时，已切换到公网中转' : '',
  }));
  let rect, targetID, captionDark, preview = false;
  snapshot.dropPosition = {edge:'top',percent:50};
  snapshot.sendGroup = 7;
  window.airclip = async (key, q) => {
    check(key === 'test', 'unexpected bridge key');
    switch (q.action) {
      case 'snapshot': return structuredClone(snapshot);
      case 'history': return {list: structuredClone(history), version: snapshot.version};
      case 'rect': rect = q.rect; targetID = q.id; return;
      case 'theme': captionDark = q.flag; return;
      case 'system': return {autostart: true, sendTo: true};
      case 'dropPreview':
        if (q.state === 'begin') preview = true;
        else if (q.state === 'end') preview = false;
        else {
          check(preview, 'preview command outside editor');
          if (q.state !== 'save') snapshot.dropPosition = {edge:q.value,percent:q.mask};
        }
        return structuredClone(snapshot.dropPosition);
      case 'vps': return {mb: 1024, hours: 24};
      case 'pending': return [{id: 'demo', name: '资料归档.zip', expires: Math.floor(start / 1000) + 86400}, {id:'busy', name:'正在接收.zip', inFlight:true}];
      case 'default': snapshot.target = q.id; return;
      case 'appearance': if (q.value) snapshot.theme = q.value; return;
      case 'focus': return;
      default: issue(`unexpected action ${q.action}`);
    }
  };

  // Compare the most recent bridge command with the actual painted drop
  // zone. Do not call moveDrop here: stale positions after reflow must fail.
  function verifyDrop(required = false) {
    const drop = find('#drop');
    let expected = [0, 0, 0, 0];
    if (page === 0 && !find('dialog[open]')) {
      check(drop, 'missing drop target');
      if (!drop) return;
      const r = drop.getBoundingClientRect(), main = find('main').getBoundingClientRect();
      const x = Math.max(main.left, r.left, 0), y = Math.max(main.top, r.top, 0);
      expected = [x, y, Math.max(0, Math.min(main.right, r.right, innerWidth) - x),
        Math.max(0, Math.min(main.bottom, r.bottom, innerHeight) - y)].map(v => Math.round(v * devicePixelRatio));
      check(targetID === snapshot.target, `drop recipient ${targetID}`);
    }
    if (required) check(expected[2] > 0 && expected[3] > 0, 'drop target not visible');
    const hidden = r => r && (!r[2] || !r[3]);
    check(rect && ((hidden(expected) && hidden(rect)) || expected.every((v, i) => Math.abs(v - rect[i]) <= 1)),
      `drop rect ${rect} expected ${expected}`);
  }
  const settle = () => wait(350);
  async function shot(name, expectedPage, text = '') {
    scene = name;
    await settle();
    const main = find('main');
    check(page === expectedPage && main.innerText.trim(), `wrong or empty page ${page}`);
    check(main.textContent.includes(text), `missing ${text}`);
    check(captionDark === (snapshot.theme === 'dark') && document.documentElement.classList.contains('light') === !captionDark,
      `wrong theme ${snapshot.theme}`);
    check(find(`nav [data-action="nav${expectedPage}"]`)?.matches('.active,[aria-current="page"]'), 'navigation selection');
    for (const el of document.querySelectorAll('html,body,main,section,dialog[open]')) {
      check(el.scrollWidth <= el.clientWidth + 1, `${el.tagName} overflow ${el.scrollWidth} > ${el.clientWidth}`);
    }
    verifyDrop();
    const info = `${innerWidth}×${innerHeight} @${devicePixelRatio.toFixed(2)}, scroll ${main.scrollTop}/${main.scrollHeight-main.clientHeight}, drop ${rect}`;
    await request('capture', {name, info});
  }
  const initialScale = devicePixelRatio;
  async function resize(width, height, scale = 1) {
    scene = `resize ${width}×${height} @${scale}`;
    await request('resize', {width, height, zoom: scale / initialScale});
    await settle();
    check(Math.abs(innerWidth - width / scale) <= 2 && Math.abs(innerHeight - height / scale) <= 2, `viewport ${innerWidth}x${innerHeight}`);
    check(Math.abs(devicePixelRatio - scale) < 0.02, `effective pixel ratio ${devicePixelRatio}`);
    check(document.body.classList.contains('compact') === (innerWidth <= 720), 'sidebar breakpoint');
    verifyDrop();
  }
  // Click the real controls and validate the requests, including negative cases
  // where a dialog must not send anything until the user confirms.
  async function interactions() {
    const host = window.airclip, before = structuredClone(snapshot), calls = [];
    const pad = {...phone, id: 'pad-987654', name: '测试平板', mask: 5, conflict: 2};
    const job = (id, props = {}) => ({ID: id, Batch: id.split(':')[0], Name: id + '.txt', Peer: pad.name,
      State: 'running', Route: 'lan', Sending: true, Total: 1, Size: 100, Bytes: 40, ...props});
    const click = async (action, expected = null) => {
      const root = find('dialog[open]') || document;
      const button = root.querySelector(`[data-action="${action}"]`);
      if (!button || button.disabled) throw Error(`missing or disabled ${action}`);
      button.click();
      // Let the delegated action handler and its snapshot refresh complete.
      await wait(0);
      const sent = calls.splice(0);
      check(expected ? sent.length === 1 && Object.entries(expected).every(([k, v]) =>
        JSON.stringify(sent[0][k]) === JSON.stringify(v)) : !sent.length,
        `${action}: got ${JSON.stringify(sent)}, expected ${JSON.stringify(expected)}`);
    };
    const escape = () => {
      const e = new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true});
      document.activeElement.dispatchEvent(e);
      check(e.defaultPrevented, 'Escape was ignored');
    };
    let rejectRemoval = false;
    window.airclip = async (key, q) => {
      check(key === 'test', 'unexpected bridge key');
      if (['picker','push','device','default','resolve','control','revoke','appearance','dismissReceived'].includes(q.action)) {
        calls.push(structuredClone(q));
      }
      switch (q.action) {
        case 'pullPhone': calls.push(structuredClone(q)); return q.state === 'multi' ? 30 : 31;
        case 'cancelPhone': calls.push(structuredClone(q)); snapshot.phonePull = {ID:q.version, Message:'已取消拉取'}; return;
        case 'picker': case 'push': return;
        case 'device':
          if (q.state === 'sync') { pad.mask = q.mask; pad.conflict = 0; }
          return;
        case 'review': return {count:history.length, failed:snapshot.tasks.filter(t => t.FailureID).length, received:snapshot.lanReceived?.length || 0, token:'reviewed'};
        case 'dismissReceived':
          if (rejectRemoval) throw Error('保存接收记录失败');
          snapshot.lanReceived = snapshot.lanReceived.filter(r => r.Key !== q.id || r.Revision !== q.value);
          return;
        case 'clear':
          calls.push(structuredClone(q));
          snapshot.tasks = snapshot.tasks.filter(t => !t.FailureID);
          snapshot.lanReceived = [];
          return;
        case 'resolve': snapshot.tasks = snapshot.tasks.filter(t => t.FailureID !== q.value); return;
        case 'control':
          for (const t of snapshot.tasks) if (q.ids.includes(t.ID)) t.State = q.state;
          snapshot.tasks = snapshot.tasks.filter(t => t.State !== 'cancelled');
          return;
        case 'revoke': return [];
        case 'appearance':
          if (q.value) snapshot.theme = q.value;
          if (q.state) snapshot.accent = q.state;
          return;
        default: return host(key, q);
      }
    };
    try {
      scene = 'target';
      Object.assign(snapshot, {devices: [{...phone, name: '测试手机'}, pad], online: true, target: phone.id, accent: 'indigo'});
      await poll();
      show(0);
      await click('peer1');
      check(snapshot.target === phone.id, 'opening details changed the default');
      await click('setTarget', {action: 'default', id: pad.id});
      await click('target');
      find('dialog #target').value = phone.id;
      await click('confirm', {action: 'default', id: phone.id});
      await click('peer1');
      check(snapshot.target === phone.id, 'opening details changed the default');
      await click('setTarget', {action: 'default', id: pad.id});
      find('#drop').scrollIntoView({block: 'center'});
      await settle();
      verifyDrop(true);
      check(targetID === pad.id && find('[data-action="peer1"][aria-pressed="true"]'), 'selected recipient not applied');
      for (const action of ['picker', 'push']) await click(action, {action, id: pad.id});

      scene = 'pull clipboard';
      Object.assign(snapshot.devices[0], {group:7, peerVersion:2});
      snapshot.devices.push({...phone, id:'hidden', hidden:true}, {...phone, id:'pc', platform:'windows', group:7, peerVersion:3});
      await poll();
      check(find('[data-action="pickSource"]'), 'missing temporary source action');
      await click('pullPhone', {action:'pullPhone', state:'multi'});
      check(!find('dialog[open]'), 'native selection must not open a second web picker');
      snapshot.phonePull = {ID:30, Choice:{ID:phone.id, Platform:phone.platform, Group:7, PeerVersion:2,
        Server:snapshot.server, Disconnect:false, Mask:7}};
      await poll();
      check(!find('#wanPull').checked && find('dialog').innerText.includes('前台') && find('dialog').innerText.includes('弹框中同意') && !find('dialog').innerText.includes('通知') && find('.pull-source h3'), 'Android prompt or consent missing');
      await click('confirm', {action:'pullPhone', id:phone.id, version:7, peerVersion:2, value:snapshot.server, flag:false});
      check(snapshot.target === pad.id, 'changed send target during pull');
      await click('cancelPhone', {action:'cancelPhone', version:31});
      check(find('[data-action="pullPhone"]') && find('#toast').textContent === '已取消拉取', 'cancel did not finish');
      delete snapshot.phonePull;
      snapshot.devices.splice(2);
      await poll();

      scene = 'channel conflict';
      await click('device1');
      const mask = () => [0,1,2].reduce((v,i) => v | (Number(find('#opt' + i).checked) << i), 0);
      for (const opt of document.querySelectorAll('dialog [id^="opt"]:checked')) opt.click();
      await click('confirm');
      check(find('dialog[open] #error')?.textContent.includes('至少保留一个通道'), 'accepted empty channel mask');
      await click('useLocal');
      check(mask() === 5, 'local preset');
      await click('useRemote');
      check(mask() === 2, 'remote preset');
      await click('confirm', {action: 'device', state: 'sync', id: pad.id, mask: 2});
      check(!find('dialog[open]') && s.devices[1].mask === 2, 'channel choice not applied');
      pad.conflict = 3;
      const server = snapshot.server;
      snapshot.server = '';
      await poll();
      await click('device1');
      check(!mask() && find('#opt1').disabled && find('#opt2').disabled && find('dialog [data-action="network"]') &&
        find('dialog [data-action="useRemote"]').disabled && find('dialog [data-action="useLocal"]').disabled, 'public preset enabled without server');
      find('#alias').value = '备注';
      await click('confirm', {action:'device', state:'local', alias:'备注', mask:0});
      check(pad.conflict === 3 && pad.mask === 2, 'alias resolved suspended conflict');
      snapshot.server = 'https://clip.example.invalid:65536/';
      snapshot.serverInvalid = true;
      await poll();
      await click('device1');
      check(!mask() && find('#opt1').disabled && find('#opt2').disabled && find('#routeStatus').textContent.includes('地址无效') &&
        find('dialog [data-action="network"]').textContent.includes('修改'), 'invalid legacy server permitted or hidden');
      await click('close');
      delete snapshot.serverInvalid;
      snapshot.server = server;
      snapshot.online = false;
      await poll();
      await click('device1');
      check(mask() === 2 && !find('#opt1').disabled && find('#routeStatus').textContent.includes('暂不可用'), 'temporary disconnect discarded preferences');
      snapshot.disconnect = true;
      await poll();
      check(find('#opt1').disabled && find('dialog [data-action="confirm"]').disabled, 'stale editor still active');
      await click('close');
      Object.assign(snapshot, {disconnect:false, online:true});
      pad.conflict = 0;
      await poll();

      scene = 'dismiss and retry';
      snapshot.tasks = [job('stopped', {State: 'failed', FailureID:'first'}), job('interrupted', {State: 'failed', FailureID:'second', Retryable: true})];
      await poll();
      show(1, 0);
      await click('dismiss', {action: 'resolve', state: 'dismiss', id: 'stopped', value:'first'});
      check(!find('dialog[open]'), 'single failure required confirmation');
      check(!find('[data-job="stopped"]'), 'dismissed task still visible');
      await click('retry', {action: 'resolve', state: 'retry', id: 'interrupted', value:'second'});
      check(!find('[data-job="interrupted"]'), 'retried task still visible');

      scene = 'pending LAN receipt removal';
      const receipts = ['a','b'].map(c => ({Key:c.repeat(12), Revision:c.repeat(32), Total:1, Saved:0, Pending:1, Cancelled:false, Unconfirmed:false}));
      snapshot.lanReceived = receipts;
      await poll();
      const remove = r => click('dismissReceived',{action:'dismissReceived',id:r.Key,value:r.Revision});
      const receiptButtons = () => document.querySelectorAll('[data-action="dismissReceived"]');
      await shot('23-lan-receipts-live', 1, '已保存 0 · 待确认 1');
      check(receiptButtons().length === 2 && !find('[data-action="all"]'), 'missing receipt removal or selectable receipt');
      rejectRemoval = true;
      await remove(receipts[0]);
      check(!find('dialog[open]') && receiptButtons().length === 2 && find('#toast').textContent === '保存接收记录失败', 'failed removal lost receipt or feedback');
      rejectRemoval = false;
      await remove(receipts[0]);
      check(!find('dialog[open]') && receiptButtons().length === 1 && receiptButtons()[0].dataset.received === receipts[1].Key, 'wrong live receipt removed');
      await click('tab2');
      await remove(receipts[1]);
      check(!find('dialog[open]') && !receiptButtons().length, 'received tab removal did not finish');
      snapshot.lanReceived = receipts;
      await poll();
      await click('clear');
      check(find('dialog[open]')?.innerText.includes('2 条局域网接收记录') && !find('dialog').innerText.includes('放弃'), 'incorrect receipt-only confirmation');
      await shot('24-lan-receipts-clear', 1, '局域网接收记录');
      await click('confirm', {action:'clear',token:'reviewed'});
      check(!find('dialog[open]') && !receiptButtons().length && find('#toast').textContent.includes('2 条局域网接收记录'), 'receipt-only clear failed');
      await click('tab0');

      scene = 'global history clearance';
      snapshot.tasks = [job('retrying', {State: 'failed'}), job('another', {State:'failed', FailureID:'third', Retryable:true})];
      await poll();
      check(!find('[data-job="retrying"]'), 'retrying job still removable');
      await click('clear');
      const warning = find('dialog[open]').innerText;
      check(warning.includes('1 个失败任务') && warning.includes('放弃') && warning.includes('保留已接收文件'), 'missing cleanup scope');
      await click('close');
      check(snapshot.tasks.length === 2, 'cancel removed failures');
      await click('clear');
      await click('confirm', {action: 'clear', token:'reviewed'});
      check(!find('dialog[open]') && !find('[data-job="another"]'), 'global clear did not finish');

      scene = 'batch and individual controls';
      snapshot.tasks = [job('a:0',{Total: 3}), job('a:1'), job('a:2',{State: 'done'}), job('b:0')];
      await poll();
      const batch = {action: 'control', ids: ['a:0','a:1'], whole: true};
      const card = i => find(`input[data-i="${i}"]`).closest('.progress');
      card(0).querySelector('.file-icon svg').dispatchEvent(new MouseEvent('click', {bubbles:true}));
      card(1).querySelector('h3').click();
      check(find('.selection-count')?.textContent === '已选 2 项', 'card selection did not accumulate');
      card(0).querySelector('.track').click();
      check(!card(0).classList.contains('selected') && card(1).classList.contains('selected'), 'track toggled wrong selection');
      card(1).click();
      check(!find('.selection-count'), 'card padding did not deselect');
      await click('all');
      check(document.querySelectorAll('.progress.selected input:checked').length === 2, 'select all');
      await click('clearSelection');
      find('input[data-i="0"]').click();
      await click('pause', {...batch, state: 'paused'});
      check(find('main').textContent.includes('已暂停'), 'pause not reflected');
      check(!!find('input[data-i="0"]:checked'), 'pause changed selection');
      await click('resume', {...batch, state: 'running'});
      check(!find('main').textContent.includes('已暂停'), 'resume not reflected');
      await click('detail0');
      find('input[data-i="1"]').click();
      await click('cancel');
      await click('close');
      await click('cancel');
      await click('confirm', {action: 'control', ids: ['a:1'], whole: false, state: 'cancelled'});
      escape();
      check(find('[data-action="detail0"]') && !find('[data-action="back"]'), 'batch return');

      check(!!find('input[data-i="0"]:checked'), 'detail changed batch selection');
      scene = 'revoke';
      await click('tab3');
      check(!find('[data-action="revoke0"]'), 'outbox loaded without refresh');
      await click('pending');
      check(!find('[data-action="revoke1"]') && find('main').textContent.includes('领取中'), 'busy claim allows revoke');
      await click('revoke0');
      await click('close');
      await click('revoke0');
      await click('confirm', {action: 'revoke', value: 'demo'});
      check(!find('[data-action="revoke0"]'), 'stale pending file');

      scene = 'appearance';
      show(3);
      await click('pref-appearance');
      await click('theme-light', {action: 'appearance', value: 'light', state: ''});
      check(!captionDark && find('html.light'), 'light theme not applied');
      const accent = () => document.documentElement.style.getPropertyValue('--accent');
      const initial = accent();
      await click('accent-teal', {action: 'appearance', value: '', state: 'teal'});
      check(accent() !== initial, 'unchanged accent');
      await click('theme-dark', {action: 'appearance', value: 'dark', state: ''});
      check(captionDark && !find('html.light') && find('[data-action="accent-teal"][aria-pressed="true"]'), 'theme lost accent');
      escape();
      check(document.activeElement.matches('[data-action="pref-appearance"]'), 'settings return focus');
    } finally {
      window.airclip = host;
      Object.assign(snapshot, before);
      await poll();
      show(1, 2);
    }
  }
  async function run() {
    await document.fonts.ready;
    await resize(1040, 740);
    await shot('01-home', 0, phone.name);
    find('#drop').scrollIntoView({block: 'center'});
    await settle();
    verifyDrop(true);
    editDevice(s.devices[0]);
    await shot('02-channels', 0);
    const alias = find('dialog #alias');
    alias.focus();
    alias.value = '测试中的备注';
    await poll();
    check(document.activeElement === alias && alias.value === '测试中的备注', 'lost draft or focus on poll');
    find('dialog [data-action="close"]').click();
    await settle();
    verifyDrop(true);
    find('nav [data-action="nav1"]').click();
    await shot('03-active', 1, snapshot.tasks[0].Name);
    snapshot.tasks[0].Bytes = 480 * mb;
    await poll();
    check(find('main').textContent.includes('75%'), 'progress did not update');
    selectTab(1);
    await shot('04-sent', 1, history[14].Name);
    selectTab(2);
    await shot('05-received', 1, history[15].Name);
    await selectTab(3);
    await loadPending();
    await shot('06-pending', 1, '资料归档.zip');
    show(2);
    await poll();
    await shot('07-devices', 2, phone.name);
    show(3);
    await shot('08-settings', 3);
    const categories = ['devices','network','clipboard','dropPosition','shortcuts','storage','appearance','about'];
    check(document.querySelectorAll('#body [data-action^="pref-"]').length === categories.length, 'settings index categories');
    for (const sub of categories) {
      const entry = find(`[data-action="pref-${sub}"]`);
      check(entry?.querySelector('small')?.textContent, 'missing category summary ' + sub);
      entry.click();
      if (sub === 'network') await readVps();
      await shot('09-' + sub.toLowerCase(), 3, settingTitles[sub]);
      if (sub === 'network') {
        const endpoint = find('#endpoint');
        check(find('#secret').type === 'password' && !find('#secret').value, 'shared key fetched without user action');
        endpoint.focus();
        endpoint.value = 'https://draft.invalid';
        snapshot.online = false;
        await poll();
        check(document.activeElement === endpoint && endpoint.value === 'https://draft.invalid', 'network draft lost');
        snapshot.online = true;
        await poll();
        check(document.querySelectorAll('[data-toggle="disconnect"]').length === 1 && !find('#offlineOnly'), 'duplicate disconnect');
        check(find('#hours').value === '24' && find('#mb').value === '1024', 'server settings not loaded');
        const hours = find('#hours');
        hours.focus();
        hours.value = '48';
        phone.pending = true;
        await poll();
        check(document.activeElement === hours && hours.value === '48', 'VPS draft lost');
        phone.pending = false;
        await poll();
        find('main').scrollTop = find('main').scrollHeight;
        await shot('09-network-bottom', 3, '保存到本机');
        check(find('[data-action="saveThreads"]').getBoundingClientRect().bottom <= innerHeight, 'thread control unreachable');
      }
      if (sub === 'dropPosition') {
        check(preview && find('header [aria-label="返回设置"]'), 'drop preview navigation');
        const slider = find('#dropPercent');
        slider.value = '72';
        slider.dispatchEvent(new Event('input'));
        await poll();
        check(find('#dropPercent') === slider && slider.value === '72', 'drop slider lost on snapshot');
        find('[data-edge="left"]').click();
        check(slider.value === '50', 'drop edge not centered');
        const back = new KeyboardEvent('keydown', {key:'ArrowLeft',altKey:true,bubbles:true,cancelable:true});
        slider.dispatchEvent(back);
        check(back.defaultPrevented && !preview, 'Alt+Left did not end preview');
      } else openSettings('');
      check(document.activeElement.matches(`[data-action="pref-${sub}"]`), 'wrong return focus ' + sub);
    }
    show(0);
    await resize(1360, 820);
    await shot('10-wide', 0);
    snapshot.theme = 'light';
    await poll();
    await resize(1040, 740);
    await shot('11-light', 0);
    await resize(1040, 740, 1.25);
    await shot('12-zoom125', 0);
    await resize(1040, 740, 1.5);
    await shot('13-zoom150', 0);
    await resize(680, 510, 1.5);
    await shot('13-minimum-zoom150', 0);
    await resize(680, 510);
    snapshot.theme = 'dark';
    await poll();
    await shot('14-narrow', 0);
    find('#drop').scrollIntoView({block: 'center'});
    await settle();
    verifyDrop(true);
    const long = 'ProjectArchive'.repeat(14) + ' & <demo>.zip';
    snapshot.tasks[0].Name = long;
    phone.name = '开发测试终端'.repeat(8);
    history[15].Name = long;
    snapshot.version++;
    await poll();
    find('main').scrollTop = 0;
    await shot('15-long-home', 0);
    show(1, 2);
    await shot('16-long-history', 1, long);
    show(2);
    await shot('17-long-devices', 2, phone.name);
    show(3);
    await shot('18-narrow-settings', 3);
    const main = find('main');
    main.scrollTop = main.scrollHeight;
    await settle();
    check(main.scrollTop > 0 && main.scrollTop + main.clientHeight >= main.scrollHeight - 1, 'settings bottom unreachable');
    const pos = main.scrollTop;
    await poll();
    check(main.scrollTop === pos, 'lost settings scroll position');
    await openSettings('dropPosition');
    await shot('19-narrow-drop', 3, '位置与实时预览');
    const back = new KeyboardEvent('keydown', {key:'Escape', bubbles:true,cancelable:true});
    document.activeElement.dispatchEvent(back);
    check(back.defaultPrevented && !preview && document.activeElement.matches('[data-action="pref-dropPosition"]'), 'Escape did not return to floating window setting');
    await settle();
    check(Math.abs(main.scrollTop-pos) <= 1, 'lost scroll on preview exit');
    await openSettings('appearance');
    await shot('19-narrow-appearance', 3);
    await openSettings('');
    await settle();
    check(Math.abs(main.scrollTop - pos) <= 1, 'settings return did not restore scroll');
    snapshot.tasks = [{...snapshot.tasks[0], State: 'failed', FailureID:'screenshot-failure', Note: '连接已断开', Retryable: true}];
    await poll();
    show(1, 0);
    await shot('20-failure', 1, '连接已断开');
    Object.assign(snapshot, {devices: [], target: '', tasks: [], online: false, version: 3});
    history.length = 0;
    await poll();
    show(0);
    await shot('21-offline', 0);
    show(1, 2);
    await shot('22-empty', 1);
    check(!find('main').textContent.includes(long), 'stale history');
    await interactions();
  }
  window.addEventListener('load', () => {
    run().catch(err => issue(err.stack || err)).finally(() => post('done'));
  }, {once:true});
})();
