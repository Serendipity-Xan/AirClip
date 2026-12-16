// Run with Node.js. Exercise the actual Mac actions and bridge without a WebView.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const nodes = {}, requests = [];
const $ = id => (nodes[id] ??= {dataset: {}, showModal() { this.open = true; }, close() { this.open = false; }});
const context = vm.createContext({$, icons: {}, navigation: () => '', matchMedia: () => ({}),
  window: {webkit: {messageHandlers: {airclip: {postMessage: data => requests.push({...data})}}}},
  document: {documentElement: {classList: {toggle() {}}, style: {setProperty() {}}, dataset: {}}, addEventListener() {}},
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
const save = () => run(`action({action:'saveSendKeys'})`);
save(); assert.ok(dialog.open && $('#keyError').textContent && !requests.length);
$('#clipboardKey').value = 'V';
for (const id of ['filesKey', 'clipboardKey']) {
  $('#' + id + 'Modifiers').value = 'Cmd';
  const fields = ['#filesKeyModifiers', '#filesKey', '#clipboardKeyModifiers', '#clipboardKey'];
  const choices = () => fields.map(field => $(field).value);
  const before = choices();
  save();
  assert.ok(dialog.open, `reserved ${id} closed the editor`);
  assert.ok($('#keyError').textContent.includes('Cmd+' + $('#' + id).value));
  assert.deepEqual(choices(), before);
  assert.equal(requests.length, 0);
  $('#' + id + 'Modifiers').value = 'Ctrl+Option';
}
save(); assert.ok(!dialog.open);
assert.equal(requests.length, 1);
assert.deepEqual(requests.pop(), {op:'keys', id:'', value:'Ctrl+Option+S', alias:'Ctrl+Option+V', address:'cmd+shift', flag:true});
run(`s.dragEnabled = false; action({action:'editSendKeys'})`);
$('#filesKeyModifiers').value = $('#clipboardKeyModifiers').value = '';
save(); assert.deepEqual(requests.pop(), {op:'keys', id:'', value:'', alias:'', address:'cmd+shift', flag:false});
console.log('Verified Mac shortcut editor, conflict prevention, disable and bridge arguments');
