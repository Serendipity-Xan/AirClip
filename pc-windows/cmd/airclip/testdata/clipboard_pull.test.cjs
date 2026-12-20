// node --test testdata/clipboard_pull.test.cjs; synthetic DOM, peers and tickets only.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = ['desktop_shared.js', 'desktop_settings.js', 'desktop.js']
  .map(name => fs.readFileSync(path.join(__dirname, '..', name), 'utf8')).join('\n');
const peer = (id, platform, props = {}) => ({id, platform, group:7, peerVersion:11, mask:7, online:true, ...props});
const pc = peer('pc', 'Windows'), mac = peer('mac', 'macOS'), phone = peer('phone', 'Android');

function fixture(devices, props = {}, start) {
  let sequence = 30;
  start ??= () => ++sequence;
  const snapshot = structuredClone({devices, phoneGroup:7, sendGroup:7, listVersion:3, pullSource:'', disconnect:false, target:'pc', id:'self', server:'https://test.invalid', online:true, version:-1, ...props});
  const calls = [], nodes = {}, node = {classList:{toggle(){}}, setAttribute(){}};
  const dialog = {classList:node.classList, querySelector:key => nodes[key], showModal(){this.open = true}, close(){this.open = false},
    set innerHTML(html) {
      this.html = html;
      for (const key of Object.keys(nodes)) delete nodes[key];
      for (const [, attr, key] of html.matchAll(/(id|data-action)="([^"]+)"/g))
        nodes[attr === 'id' ? '#'+key : `[data-action="${key}"]`] = {value:''};
      if (nodes['#wanPull']) nodes['#wanPull'].checked = html.includes('id="wanPull" type="checkbox" checked');
    }};
  const sandbox = {snapshot, document:{body:node, querySelectorAll:() => [],
    querySelector:key => key === 'dialog' ? dialog : key === '#drop' ? null : nodes[key] || node},
    window:{airclip: async (_, q) => {
      if (q.action === 'snapshot') return structuredClone(snapshot);
      if (q.action === 'rect' || q.action === 'focus') return;
      calls.push(structuredClone(q));
      if (q.action === 'pullPhone') return start(q);
    }}, ResizeObserver:class {observe(){}}, matchMedia:() => ({}), setTimeout(){}, clearTimeout(){}};
  const ui = vm.runInNewContext(source.slice(0, source.lastIndexOf('\npoll();')) + `
    s = snapshot; page = 0; render = appearance = show = () => {};
    ({action, poll, home, confirm:() => submit, ticket:() => phoneRequest});`, sandbox);
  const choose = async id => {
    const d = snapshot.devices.find(p => p.id === id);
    snapshot.phonePull = {ID:ui.ticket(), Choice:{ID:id, Group:d.group, PeerVersion:d.peerVersion, Platform:d.platform,
      Mask:d.mask & (snapshot.disconnect || !snapshot.server ? 1 : 7), Server:snapshot.disconnect ? '' : snapshot.server, Disconnect:snapshot.disconnect}};
    await ui.poll();
  };
  return {...ui, dialog, nodes, snapshot, calls, choose, open:() => ui.action('pullPhone'), send:() => ui.action('confirm')};
}

test('Dev18 hotkey and home directly read the sole visible peer, ignoring send defaults', async () => {
  const f = fixture([pc, peer('self', 'windows'), peer('hidden', 'android', {hidden:true})]);
  assert.match(f.home(), /data-action="pickSource"/);
  f.snapshot.page = 'pull';
  await f.poll();
  assert.equal(f.calls[0].state, 'sole');
  assert.equal(f.calls[0].id, 'pc');
  assert.equal(f.calls[0].flag, false);
  const direct = fixture([phone], {confirmTarget:true});
  await direct.open();
  assert.equal(direct.calls[0].state, 'sole');
  assert.equal(direct.calls[0].id, phone.id);
  assert.equal(direct.snapshot.pullSource, '');
  const empty = fixture([]);
  await empty.open();
  assert.match(empty.dialog.html, /未发现其他设备/);
  assert.doesNotMatch(empty.dialog.html, /data-action="confirm"/);
});

test('offline and unknown sources remain visible, only explicit negative capability says unsupported', async () => {
  const f = fixture([peer('offline', 'macos', {presence:'离线', available:false, online:false}),
    peer('unknown', '', {name:'<test>'}), peer('old', 'macos', {pullUnsupported:true})]);
  await f.open();
  assert.equal(f.calls[0].state, 'multi');
  assert.equal(f.calls[0].id, undefined);
  await f.choose('offline');
  assert.equal(f.calls[1].id, 'offline');
  await f.action('device1');
  assert.match(f.dialog.html, /&lt;test&gt;[\s\S]*平台未知/);
  await f.action('device2');
  assert.match(f.dialog.html, /data-action="pullDevice" disabled/);
  assert.match(f.dialog.html, /data-action="setTarget"/);
  assert.equal(f.calls.length, 2);
});

test('device action binds the original peer without another picker or changes to send target', async () => {
  for (const device of [pc, mac, phone]) {
    const f = fixture([device, peer('other', 'Windows')], {target:'other'});
    await f.action('device0');
    f.snapshot.devices.reverse();
    await f.poll();
    assert.equal(!!f.nodes['#wanPull'], device === phone);
    await f.nodes['[data-action="pullDevice"]'].onclick();
    assert.equal(f.dialog.open, false);
    assert.deepEqual(f.calls, [{action:'pullPhone', id:device.id, version:7, peerVersion:11, value:f.snapshot.server, flag:false, state:'device', listVersion:3}]);
    assert.equal(f.snapshot.target, 'other');
  }
});

test('Dev21 phone consent progress requires a matching live request and remains cancellable', async () => {
  const f = fixture([phone]);
  await f.open();
  const ID = f.ticket();
  f.snapshot.phonePull = {ID:ID - 1, Progress:'等待手机同意，请查看手机弹框'};
  await f.poll();
  assert.doesNotMatch(f.home(), /等待手机同意/);
  f.snapshot.phonePull = {ID, Progress:'拉取请求已发出'};
  await f.poll();
  assert.match(f.home(), /拉取请求已发出/);
  f.snapshot.phonePull.Progress = '等待手机同意，请查看手机弹框';
  await f.poll();
  assert.match(f.home(), /等待手机同意/);
  assert.equal(f.ticket(), ID);
  await f.action('cancelPhone');
  assert.equal(f.calls.at(-1).version, ID);
});

test('WAN permission belongs to one eligible Android source and starts unchecked on every change', async () => {
  for (const id of ['phone','pad']) {
    const f = fixture([phone, peer('pad', 'android'), pc, mac]);
    await f.open();
    assert.equal(f.nodes['#wanPull'], undefined);
    await f.choose(id);
    assert.match(f.dialog.html, /弹框中同意[\s\S]*打开手机 AirClip 确认/);
    assert.doesNotMatch(f.dialog.html, /通知/);
    assert.equal(f.nodes['#wanPull'].checked, false);
    f.nodes['#wanPull'].checked = true;
    await f.send();
    assert.equal(f.calls[1].flag, true);
    assert.equal(f.calls[1].listVersion, 31);
    assert.equal(f.calls[1].id, id);
    assert.match(f.home(), /正在拉取剪贴板/);
  }
});

test('no relay consent when server, peer, route or local connection is unavailable', async () => {
  for (const [settings, changes] of [[{server:''},{}], [{disconnect:true},{}], [{online:false},{}], [{},{online:false}], [{},{mask:3}]]) {
    const f = fixture([{...phone, ...changes}], settings);
    await f.open();
    assert.equal(f.nodes['#wanPull'], undefined);
    assert.equal(f.calls[0].flag, false);
    assert.equal(f.calls[0].value, settings.disconnect ? '' : f.snapshot.server);
  }
  const f = fixture([{...phone, mask:4}]);
  await f.open();
  await assert.rejects(f.send(), /通过公网获取/);
  assert.deepEqual(f.calls, []);
});

test('refresh cannot retarget an open dialog, advance the version, or reuse stale consent', async () => {
  for (const change of [{group:8}, {peerVersion:12}, {hidden:true}, {id:'new'}, {platform:'Windows'}, {mask:1}, {online:false}, {pullUnsupported:true}]) {
    const f = fixture([pc, phone]);
    await f.open(); await f.choose('phone');
    f.nodes['#wanPull'].checked = true;
    Object.assign(f.snapshot.devices[1], change);
    await f.poll();
    await assert.rejects(f.send(), /变化|不支持/);
    assert.deepEqual(f.calls.map(q => q.state), ['multi']);
  }
});

test('superseded confirmations and late bridge replies cannot replace the current cancellation ticket', async () => {
  let finish;
  const f = fixture([pc, phone], {}, q => q.id === 'pc' ? new Promise(resolve => { finish = resolve; }) : 42);
  await f.action('device0');
  const pending = f.nodes['[data-action="pullDevice"]'].onclick();
  await f.action('device1');
  await f.nodes['[data-action="pullDevice"]'].onclick();
  finish(41); await pending;
  assert.equal(f.ticket(), 42);
  await f.action('cancelPhone');
  assert.deepEqual(f.calls.map(q => q.action), ['pullPhone','pullPhone','cancelPhone']);
  assert.equal(f.calls[2].version, 42);
  f.snapshot.phonePull = {ID:41, Message:'已取消拉取'};
  await f.poll();
  assert.equal(f.ticket(), 42);
  f.snapshot.phonePull.ID = 42;
  await f.poll();
  assert.equal(f.ticket(), 0);
});

test('Dev18 default, temporary arrow, exact ID after recovery, disabled defaults and clearing', async () => {
  const a = {...pc, name:'同名 A', online:false}, b = {...mac, name:'同名 B'};
  const f = fixture([a,b], {pullSource:'pc', target:'mac'});
  assert.match(f.home(), /同名 A/);
  await f.open();
  assert.equal(f.calls[0].state, 'default');
  assert.equal(f.calls[0].id, 'pc');
  f.snapshot.devices[0].online = true;
  await f.poll();
  assert.equal(f.calls.length, 1);
  await f.choose('mac');
  assert.equal(f.calls[1].state, 'chosen');
  assert.equal(f.calls[1].id, 'mac');
  assert.equal(f.snapshot.pullSource, 'pc');
  const manual = fixture([a,b], {pullSource:'pc'});
  await manual.action('pickSource');
  assert.equal(manual.calls[0].state, 'pick');
  await manual.action('device0');
  assert.match(manual.dialog.html, /取消默认拉取来源/);
  await manual.nodes['[data-action="setSource"]'].onclick();
  assert.deepEqual(manual.calls[1], {action:'defaultPull', id:'pc', version:7, peerVersion:11, flag:false, value:'pc'});
  const denied = fixture([{...a,pullUnsupported:true}], {pullSource:'pc'});
  await denied.open();
  assert.equal(denied.calls.length, 0);
  assert.match(denied.home(), /不支持拉取/);
});

test('Dev18 default Android LAN miss offers one explicit online relay without reading or changing peer', async () => {
  const f = fixture([phone,pc], {pullSource:phone.id});
  await f.open();
  assert.equal(f.calls[0].flag, false);
  f.snapshot.phonePull = {ID:31, Choice:{ID:phone.id, Group:7, PeerVersion:11, Platform:phone.platform, Server:f.snapshot.server, Mask:7, Disconnect:false, RelayOnly:true}};
  await f.poll();
  assert.match(f.dialog.html, /允许本次在线中转/);
  assert.equal(f.calls.length, 1);
  await f.send();
  assert.equal(f.calls[1].flag, true);
  assert.equal(f.calls[1].id, phone.id);
  assert.equal(f.calls[1].listVersion, 31);
});

test('Dev18 stale picker result never starts a read, send cards retain displayed target for native validation', async () => {
  const f = fixture([pc,phone]);
  await f.open();
  f.snapshot.phonePull = {ID:f.ticket(), Choice:{ID:pc.id, Group:6, PeerVersion:11, Platform:pc.platform, Server:f.snapshot.server, Mask:7, Disconnect:false}};
  await f.poll();
  assert.equal(f.calls.length, 1);
  await f.action('push'); await f.action('picker');
  for (const q of f.calls.slice(1)) { assert.equal(q.id, pc.id); assert.equal(q.peerVersion, 11); assert.equal(q.listVersion, 3); }
});
