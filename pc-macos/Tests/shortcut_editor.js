// Run with Node.js. Exercise the actual Mac actions and bridge without a WebView.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const nodes = {}, requests = [];
const $ = id => (nodes[id] ??= {dataset: {}, setAttribute() {}, showModal() { this.open = true; }, close() { this.open = false; }});
const context = vm.createContext({$, icons: {}, navigation: () => '', matchMedia: () => ({}),
  window: {webkit: {messageHandlers: {airclip: {postMessage: data => requests.push({...data})}}}},
  document: {body: {classList: {toggle() {}}}, documentElement: {classList: {toggle() {}}, style: {setProperty() {}}, dataset: {}}, addEventListener() {}},
  tool: id => id, esc: v => String(v).replaceAll('<', '&lt;'), btn: id => id});
const run = src => vm.runInContext(src, context);
run(fs.readFileSync(path.join(__dirname, '../../pc-windows/cmd/airclip/mac.js'), 'utf8'));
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
