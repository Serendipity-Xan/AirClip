// node --test testdata/hotkey_settings.test.cjs; synthetic DOM and bridge only.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const source = fs.readFileSync(path.join(__dirname, '..', 'desktop.js'), 'utf8');
const code = source.slice(source.indexOf('let captureQueue ='), source.indexOf('\nconst numeric', source.indexOf('let captureQueue =')));

function fixture(snapshot = {}, bridge = async () => {}, clock = {}) {
  const calls = [], nodes = {}, dialog = {open:false, close() { this.open = false; }}, document = {activeElement:null};
  let confirm, html, errors = [];
  const context = {shortcutCloseHandled:false, setTimeout:clock.setTimeout || (() => 1), clearTimeout:clock.clearTimeout || (() => {}), Date:clock.Date || Date, s:{filesKey:'Ctrl+Alt+S', clipboardKey:'Ctrl+Alt+V', pullKey:'', dragKey:'Ctrl+Shift+MouseLeft', ...snapshot}, dlg:dialog, document,
    $: selector => nodes[selector], all: () => Object.values(nodes),
    field:(id, label, value) => { nodes['#'+id] = {value, blur() { document.activeElement = null; this.onblur?.(); }}; return id; },
    check:(id, label, checked) => { nodes['#'+id] = {checked}; return id; },
    modal:(title, body, label, fn) => { dialog.open = true; html = body; confirm = fn; },
    call:async (action, data) => { calls.push({action, ...data}); return bridge(action, data); },
    report:error => errors.push(String(error.message || error)), toast:message => errors.push(message),
  };
  const api = vm.runInNewContext(code + '\n({shortcuts, dragSettings, shortcutFromEvent, stopShortcutCapture})', context);
  const focus = async id => { const input = nodes['#'+id]; document.activeElement = input; input.onfocus?.(); await settle(); return input; };
  const settle = async () => { for (let i=0; i<12; i++) await Promise.resolve(); };
  const key = (input, code, modifiers = {}) => { const e = {code, preventDefault(){this.prevented=true}, stopPropagation(){this.stopped=true}, ...modifiers}; input.onkeydown(e); return e; };
  return {api, nodes, calls, errors, document, dialog, focus, settle, key, get confirm(){return confirm}, get html(){return html}};
}

test('capture maps physical codes, validates modifiers and rejects repetition', () => {
  const {api} = fixture();
  const parse = (code, props = {}) => api.shortcutFromEvent({code, ...props});
  assert.equal(parse('KeyQ', {ctrlKey:true, altKey:true, shiftKey:true}), 'Ctrl+Shift+Alt+Q');
  assert.equal(parse('Digit1', {altKey:true}), 'Alt+1');
  assert.equal(parse('ArrowLeft', {shiftKey:true}), 'Shift+Left');
  assert.equal(parse('NumpadAdd', {ctrlKey:true}), 'Ctrl+NumpadAdd');
  assert.equal(parse('Comma', {altKey:true}), 'Alt+Comma');
  assert.equal(parse('F12'), 'F12');
  for (const [code, props] of [['KeyA', {ctrlKey:true}], ['KeyQ', {shiftKey:true}], ['KeyQ', {metaKey:true, ctrlKey:true}], ['F1', {repeat:true}], ['Escape', {}]]) assert.equal(parse(code, props), '');
});

test('editor suspends shortcuts until saved, and requires explicit global confirmation', async () => {
  const f = fixture(); await f.api.shortcuts();
  const input = await f.focus('pullKey');
  assert.deepEqual(f.calls.map(c => [c.action, c.flag]), [['shortcutCapture', true]]);
  const e = f.key(input, 'ArrowRight', {ctrlKey:true});
  assert.equal(e.prevented, true); await f.settle();
  assert.equal(input.value, 'Ctrl+Right');
  assert.deepEqual(f.calls.map(c => [c.action, c.flag]), [['shortcutCapture', true]]);
  f.nodes['#hotkeysGlobal'].checked = true;
  f.nodes['#shortcutConflictConfirm'].checked = true;
  await assert.rejects(f.confirm(), /确认/);
  assert.equal(f.calls.filter(c => c.action === 'shortcutSettings').length, 0);
  f.nodes['#shortcutConfirm'].checked = true;
  await f.confirm();
  assert.deepEqual(JSON.parse(f.calls.find(c => c.action === 'shortcutSettings').value), {files:'Ctrl+Alt+S', clipboard:'Ctrl+Alt+V', pull:'Ctrl+Right', global:true, confirmed:true});
  assert.equal(f.calls.at(-1).flag, false);
});

test('global changes require confirmation; failure retains draft and avoids subsequent calls', async () => {
  const f = fixture({hotkeysGlobal:true}, async action => { if (action === 'shortcutSettings') throw Error('注册失败'); });
  await f.api.shortcuts(); f.nodes['#filesKey'].value = 'Alt+F2';
  f.nodes['#shortcutConflictConfirm'].checked = true;
  await assert.rejects(f.confirm(), /确认/);
  f.nodes['#shortcutConfirm'].checked = true;
  await assert.rejects(f.confirm(), /注册失败/);
  assert.equal(f.nodes['#filesKey'].value, 'Alt+F2');
  assert.equal(f.calls.at(-1).action, 'shortcutSettings');
  assert.equal(f.nodes['#filesKey'].disabled, false);
});

test('changed local shortcuts require conflict confirmation, unchanged settings do not', async () => {
  const f = fixture(); await f.api.shortcuts();
  f.nodes['#filesKey'].value = 'F5';
  await assert.rejects(f.confirm(), /冲突/);
  assert.equal(f.calls.filter(c => c.action === 'shortcutSettings').length, 0);
  f.nodes['#shortcutConflictConfirm'].checked = true;
  await f.confirm();
  assert.equal(f.calls.filter(c => c.action === 'shortcutSettings').length, 1);
  const unchanged = fixture(); await unchanged.api.shortcuts();
  await unchanged.confirm();
  assert.equal(unchanged.calls.filter(c => c.action === 'shortcutSettings').length, 1);
});

test('failed suspension does not open an editor', async () => {
  const f = fixture({}, async action => { if (action === 'shortcutCapture') throw Error('暂停失败'); });
  await assert.rejects(f.api.shortcuts(), /暂停失败/);
  assert.equal(f.dialog.open, false);
});

test('capture stops after dialog closes; failure reports saved state and allows retry', async () => {
  let fail = true;
  let f;
  f = fixture({}, async (action, data) => {
    if (action === 'shortcutCapture' && !data.flag) {
      assert.equal(f.dialog.open, false);
      if (fail) throw Error('恢复失败');
    }
  });
  await f.api.shortcuts(); await f.focus('filesKey');
  await f.confirm();
  assert.ok(f.errors.some(error => error.includes('设置已保存，快捷键恢复失败')));
  assert.equal(f.calls.filter(c => c.action === 'shortcutSettings').length, 1);
  fail = false;
  await f.api.shortcuts();
  f.dialog.close();
  await f.api.stopShortcutCapture();
  assert.equal(f.calls.filter(c => c.action === 'shortcutSettings').length, 1);
  assert.equal(f.calls.at(-1).action, 'shortcutCapture');
  assert.equal(f.calls.at(-1).flag, false);
});

test('delayed input past deadline stops capture before accepting a key', async () => {
  let now = 0;
  const clock = {Date:{now:() => now}, setTimeout:() => 1, clearTimeout:() => {}};
  const f = fixture({}, async () => {}, clock); await f.api.shortcuts();
  const input = await f.focus('pullKey');
  now = 21000;
  f.key(input, 'KeyQ', {altKey:true});
  await f.settle();
  assert.equal(input.value, '');
  assert.equal(f.dialog.open, false);
  assert.ok(f.errors.some(error => error.includes('超时')));
  assert.deepEqual(f.calls.map(c => [c.action, c.flag]), [['shortcutCapture', true], ['shortcutCapture', false]]);
});

test('drag saves independently and pull navigation only opens device selection', async () => {
  const f = fixture({dragEnabled:true}); await f.api.dragSettings();
  const input = await f.focus('dragKey');
  input.onmousedown({button:2, altKey:true, preventDefault(){}});
  await f.settle();
  await f.confirm();
  assert.deepEqual(f.calls, [{action:'shortcutCapture', flag:true}, {action:'dragSettings', value:'Alt+MouseRight', flag:true}, {action:'shortcutCapture', flag:false}]);
  assert.match(source, /if \(request === 'pull'\) await choosePhone\(\)/);
});
