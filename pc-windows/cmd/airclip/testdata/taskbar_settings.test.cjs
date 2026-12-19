// node --test testdata/taskbar_settings.test.cjs; no WebView or native bridge.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = ['desktop_shared.js', 'desktop_settings.js']
  .map(file => fs.readFileSync(path.join(__dirname, '..', file), 'utf8')).join('\n');

function fixture(snapshot = {}) {
  const calls = [], logo = {image:'synthetic brand'}, dialog = {};
  const s = Object.freeze({theme:'light', accent:'teal', ...snapshot});
  const brand = {content:{cloneNode(deep) { assert.equal(deep, true); return logo; }}};
  const document = {
    querySelector: selector => selector === '#brandIcon' ? brand : dialog.nodes[selector],
    querySelectorAll: selector => selector === '.taskbar-presets [data-taskbar-color]' ? dialog.buttons : [],
  };
  function modal(title, html, label, confirm) {
    const nodes = {};
    for (const [, id] of html.matchAll(/ id="(\w+)"/g)) {
      nodes['#' + id] = {style:{setProperty(k, v) { this[k] = v; }}, append(child) { this.child = child; }};
    }
    const buttons = [...html.matchAll(/data-taskbar-color="(#[0-9A-F]{6})"/g)].map(([, taskbarColor]) => ({
      dataset:{taskbarColor}, setAttribute(k, v) { this[k] = v; },
    }));
    Object.assign(dialog, {title, html, label, confirm, nodes, buttons});
  }
  const ui = vm.runInNewContext(source + '\n({open:openTaskbarSettings, page:appearanceSettings})', {
    s, document, modal, accents:{teal:['青碧色','#0d9488']}, accentKey:() => s.accent,
    call:async (action, data) => { calls.push({action, ...data}); },
  });
  ui.open();
  return {...ui, dialog, logo, calls, get:document.querySelector};
}

test('TestTaskbarAppearance: fallback and entry coexist with theme and accent', () => {
  for (const s of [{}, {taskbarScope:'constructor', taskbarColor:'#000000"><script>'}]) {
    const {page, dialog, get, logo} = fixture(s);
    assert.match(page(), /data-action="theme-light" class="active"/);
    assert.match(page(), /data-action="accent-teal" aria-pressed="true"/);
    assert.match(page(), /data-action="taskbarSettings"[\s\S]*全部 · #FF8A1F/);
    assert.doesNotMatch(page() + dialog.html, /<script>/);
    assert.match(dialog.html, /value="all">全部.*value="send">仅发送.*value="receive">仅接收/);
    assert.match(dialog.html, /type="color"/);
    assert.equal(get('#taskbarScope').value, 'all');
    assert.equal(get('#taskbarPreview').child, logo);
    assert.equal(get('#taskbarPreview').style['--taskbar-color'], '#FF8A1F');
  }
});

test('TestTaskbarPreview: presets and picker only save on confirmation', async () => {
  const {page, dialog, get, calls} = fixture({taskbarScope:'send', taskbarColor:'#abcd12'});
  assert.match(page(), /仅发送 · #ABCD12/);
  assert.equal(get('#taskbarScope').value, 'send');
  const ring = get('#taskbarPreview'), picker = get('#taskbarColor');
  assert.equal(ring.style['--taskbar-color'], '#ABCD12');
  assert.ok(dialog.buttons.length > 1);
  for (const button of dialog.buttons) {
    button.onclick();
    assert.equal(button['aria-pressed'], 'true');
    assert.equal(picker.value, button.dataset.taskbarColor);
    assert.equal(ring.style['--taskbar-color'], picker.value);
  }
  picker.value = '#12ab34';
  picker.oninput();
  assert.equal(ring.style['--taskbar-color'], '#12AB34');
  assert.equal(get('#taskbarHex').textContent, '#12AB34');
  assert.ok(dialog.buttons.every(b => b['aria-pressed'] === 'false'));
  get('#taskbarScope').value = 'receive';
  assert.deepEqual(calls, []);
  await dialog.confirm();
  assert.deepEqual(calls, [{action:'taskbarSettings', value:'receive', state:'#12AB34'}]);
});

test('TestTaskbarReset: discard restores snapshot, confirm saves both defaults', async () => {
  const {open, dialog, get, calls} = fixture({taskbarScope:'receive', taskbarColor:'#654321'});
  get('#taskbarReset').onclick();
  assert.equal(get('#taskbarScope').value, 'all');
  assert.equal(get('#taskbarPreview').style['--taskbar-color'], '#FF8A1F');
  open(); // Reopen without submitting the previous draft.
  assert.equal(get('#taskbarScope').value, 'receive');
  assert.equal(get('#taskbarColor').value, '#654321');
  assert.deepEqual(calls, []);
  get('#taskbarReset').onclick();
  await dialog.confirm();
  assert.deepEqual(calls, [{action:'taskbarSettings', value:'all', state:'#FF8A1F'}]);
});

test('TestTaskbarValidation: malformed controls never reach the bridge', () => {
  const {dialog, get, calls} = fixture();
  get('#taskbarScope').value = 'SEND';
  assert.throws(dialog.confirm, /有效/);
  get('#taskbarScope').value = 'all';
  get('#taskbarColor').value = '#fff';
  assert.throws(dialog.confirm, /有效/);
  assert.deepEqual(calls, []);
});
