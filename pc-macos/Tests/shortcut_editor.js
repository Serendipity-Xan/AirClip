// Run with Node.js. Exercise the actual Mac actions and bridge without a WebView.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const nodes = {}, requests = [];
const $ = id => (nodes[id] ??= {dataset: {}, classList: {toggle() {}}, setAttribute() {}, querySelectorAll: () => [],
  showModal() { this.open = true; }, close() { this.open = false; }});
const context = vm.createContext({matchMedia: () => ({}),
  window: {webkit: {messageHandlers: {airclip: {postMessage: data => requests.push({...data})}}}},
  document: {body: $('body'), documentElement: {...$('html'), style: {setProperty() {}}}, addEventListener() {},
    querySelector: id => id === '#secret' ? null : $(id), querySelectorAll: () => []}});
const run = src => vm.runInContext(src, context);
for (const file of ['desktop_shared.js', 'mac.js']) {
  run(fs.readFileSync(path.join(__dirname, '../../pc-windows/cmd/airclip', file), 'utf8'));
}
run(`s = {ready: true, dragEnabled: true, dragKey: 'cmd+shift', filesKey: 'Ctrl+Option+S', keysError: '<conflict>'};
     action({action:'editSendKeys'})`);
const dialog = $('dialog');
assert.ok(dialog.open);
assert.match(dialog.innerHTML, /value="Ctrl\+Option" selected/);
assert.match(dialog.innerHTML, /value="S" selected/);
assert.match(dialog.innerHTML, /value="" selected/);
assert.doesNotMatch(dialog.innerHTML, /<conflict>|value="Shift"/);
requests.length = 0;
$('#filesKeyModifiers').value = $('#clipboardKeyModifiers').value = 'Ctrl+Option';
$('#filesKey').value = $('#clipboardKey').value = 'S';
for (const id of ['filesKey', 'clipboardKey']) {
  assert.ok(dialog.innerHTML.includes('save-' + id));
  const save = () => run(`action({action:'save-${id}'})`);
  save();
  assert.deepEqual(requests.pop(), {op:'sendKey', id, value:'Ctrl+Option+S'});
  context.window.airclipKeyResult(id, '已被占用');
  assert.ok(dialog.open && $('#' + id + 'Status').textContent.includes('占用'));
  assert.equal($('#' + id).value, 'S');
  $('#' + id + 'Modifiers').value = '';
  save();
  assert.deepEqual(requests.pop(), {op:'sendKey', id, value:''});
  context.window.airclipKeyResult(id, '');
  assert.match($('#' + id + 'Status').textContent, /已保存/);
  assert.equal($('#keyError').textContent, '<conflict>');
}
assert.equal(requests.length, 0);
console.log('Verified Mac shortcut editor, conflict prevention, disable and bridge arguments');

// Use the actual rendered datasets so stale buttons keep their original revision.
dialog.close();
run('s = undefined');
const network = {session:'101', groupEpoch:'8', deviceID:'mac'};
const pc = {id:'pc', name:'Office', platform:'Windows', lanOnline:true};
const a = {id:'android-123456', platform:'Android', alias:'<Phone>', serverOnline:true, canPull:true, canDefaultPull:true, pullKey:'opaque-a'};
const b = {...a, id:'android-654321', alias:'Tablet', pullKey:'opaque-b'};
const update = (devices, defaultPull = '', extra = {}) => context.window.airclipUpdate({
  ready:true, lanReady:true, network, target:pc.id, defaultTarget:pc.id, defaultPull, devices:[pc, ...devices], ...extra});
const home = () => $('section').innerHTML;
const button = (html, action, id) => {
  const tags = html.match(/<button\b[^>]*>/g).map(tag =>
    Object.fromEntries([...tag.matchAll(/data-(\w+)="([^"]*)"/g)].map(([, k, v]) => [k, v])));
  const data = tags.find(d => d.action === action && (id === undefined || d.id === id));
  assert.ok(data, `Missing ${action} button`);
  return () => run(`action(${JSON.stringify(data)})`);
};
const choose = () => {
  button(home(), 'choosePhone')();
  assert.ok(dialog.open);
  assert.equal(requests.pop()?.op, 'modal');
  assert.equal(requests.length, 0);
  assert.doesNotMatch(dialog.innerHTML, /opaque-|>android-|<Phone>/);
  return dialog.innerHTML;
};
const expect = (op, phone, extra) => {
  assert.deepEqual(requests.splice(0), [{op, value:'', id:phone?.id || '', pullKey:phone?.pullKey || '',
    session:network.session, groupEpoch:network.groupEpoch, ...extra}]);
};
update([{...a, canDefaultPull:false}]);
const temporary = choose();
assert.match(temporary, /仅限单次/);
assert.doesNotMatch(temporary, /data-action="defaultPull"/);
button(temporary, 'pullPhone', a.id)();
expect('pullPhone', a, {useDefault:false});
update([a]);
assert.doesNotMatch(home(), /pullDefault/);
button(choose(), 'pullPhone', a.id)();
expect('pullPhone', a, {useDefault:false});
button(choose(), 'defaultPull', a.id)();
expect('defaultPull', a, {expectedPull:''});
update([a,b], a.id);
assert.match(home(), /默认 · &lt;Phone&gt;/);
assert.doesNotMatch(home(), /opaque-|android-|<Phone>/);
button(home(), 'push', pc.id)();
assert.deepEqual(requests.splice(0), [{op:'push', id:pc.id, value:'', groupEpoch:network.groupEpoch}]);
const original = button(home(), 'pullDefault');
original();
expect('pullPhone', a, {useDefault:true});
button(choose(), 'pullPhone', b.id)();
expect('pullPhone', b, {useDefault:false});
button(choose(), 'defaultPull', b.id)();
expect('defaultPull', b, {expectedPull:a.id});

const oldSet = button(choose(), 'defaultPull', b.id);
update([a,{...b, pullKey:'replacement'}], a.id);
assert.ok(!dialog.open);
choose(); oldSet();
assert.ok(dialog.open && !requests.length);
update([a,b], b.id);
assert.ok(!dialog.open);
original();
assert.equal(requests.length, 0);
for (const overrides of [null, {hidden:true}, {serverOnline:false}, {pullChanged:true}, {pullKey:''}, {canPull:false}]) {
  update(overrides ? [{...a,...overrides}, b] : [b], a.id);
  assert.doesNotMatch(home(), /pullDefault/);
  const choices = choose();
  assert.doesNotMatch(choices, /android-123456/);
  assert.match(choices, overrides?.pullChanged ? /身份已变化/ : /不会自动/);
  button(choices, 'defaultPull', '')();
  expect('defaultPull', null, {expectedPull:a.id});
}
for (const extra of [{phonePullBusy:true}, {network:{...network, session:'102'}}, {network:{...network, groupEpoch:'9'}}]) {
  update([a,b], a.id);
  const quick = button(home(), 'pullDefault');
  const once = button(choose(), 'pullPhone', b.id);
  update([a,b], a.id, extra);
  assert.ok(!dialog.open);
  quick(); once();
  assert.equal(requests.length, 0);
  if (extra.phonePullBusy) {
    for (const op of ['pullDefault','choosePhone']) assert.match(home(), new RegExp(`<button(?=[^>]*${op})[^>]*disabled`));
  }
}
update([{...a, serverOnline:false, lastSeen:1700000000}, {...b, lastSeen:0}]);
run('showArchived = true');
const list = run('deviceList(true)');
assert.match(list, /最后在线：2023/);
assert.equal(list.match(/最后在线：未知/g).length, 2);
assert.equal(run('deviceList(true)'), list);
for (const t of [-1, 123, Date.now(), Math.floor(Date.now()/1000) + 3600]) assert.equal(run(`lastOnline(${t})`), '未知');
console.log('Verified Mac pull defaults, one-off choices, stale actions, busy state and last online');

for (const platform of ['Windows','macOS']) {
  const desktop = {...a, platform, id:'desk', lanOnline:true, mask:1};
  update([desktop]);
  const chooser = choose();
  assert.match(chooser, /25 MiB/);
  button(chooser, 'pullPhone', desktop.id)();
  expect('pullPhone', desktop, {useDefault:false});
  for (const invalid of [{mask:0}, {lanOnline:false}, {hidden:true}, {platform:'unknown'}]) {
    update([{...desktop, ...invalid}]);
    assert.doesNotMatch(choose(), /data-action="pullPhone"/);
    dialog.close();
  }
}
update([a], a.id, {phonePullBusy:true, pullRequest:'request-one'});
const staleCancel = button(home(), 'cancelPhone', 'request-one');
update([a], a.id, {phonePullBusy:true, pullRequest:'request-two'});
staleCancel();
assert.equal(requests.length, 0);
button(home(), 'cancelPhone', 'request-two')();
assert.deepEqual(requests.splice(0), [{op:'cancelPhone', id:'request-two', value:'', session:network.session, groupEpoch:network.groupEpoch}]);
console.log('Verified LAN-only desktop choices and request-specific cancellation');
