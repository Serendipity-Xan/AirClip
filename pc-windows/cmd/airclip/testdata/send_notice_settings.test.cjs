// Synthetic settings dialog and bridge only; never invoke Windows notifications.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = ['desktop_shared.js', 'desktop_settings.js']
  .map(file => fs.readFileSync(path.join(__dirname, '..', file), 'utf8')).join('\n');
const defaults = {enabled:true, start:false, failure:true, success:true, sound:true};

function fixture(sendNotices, fail = false) {
  const s = {sendNotices}, inputs = {}, calls = [];
  function modal(title, html, label, confirm) {
    assert.equal(title, '发送通知');
    assert.equal(label, '保存');
    for (const [, key, state] of html.matchAll(/id="notice-(\w+)" type="checkbox" ([^>]*)>/g)) {
      inputs[key] = {checked:state.includes('checked')};
    }
    Object.assign(ui, {html, confirm});
  }
  const document = {querySelector:selector => inputs[selector.slice('#notice-'.length)]};
  const ui = vm.runInNewContext(source + '\n({open:openSendNoticeSettings, page:appearanceSettings})', {
    s, accents:{indigo:['靛青蓝','#4f6bed']}, accentKey:()=>'indigo', document, modal,
    call:async (action, {value}) => {
      assert.equal(action, 'sendNoticeSettings');
      calls.push(JSON.parse(value));
      if (fail) throw Error('write failed');
      s.sendNotices = Object.freeze(JSON.parse(value));
    },
  });
  ui.open();
  return Object.assign(ui, {inputs, calls, values:() => Object.fromEntries(Object.entries(inputs).map(([k,v]) => [k,v.checked]))});
}

test('TestSendNoticeForm: defaults and independent switches', () => {
  const ui = fixture();
  assert.match(ui.page(), /data-action="sendNoticeSettings"[\s\S]*失败或中断、发送成功 · 有声/);
  assert.match(ui.html, /不影响接收通知[\s\S]*开始发送[\s\S]*失败或中断[\s\S]*发送成功[\s\S]*提示音/);
  assert.deepEqual(ui.values(), defaults);
  for (const enabled of [false, true]) {
    ui.inputs.enabled.checked = enabled;
    ui.inputs.enabled.onchange();
    for (const key of ['start','failure','success','sound']) assert.equal(ui.inputs[key].disabled, !enabled);
    assert.deepEqual(ui.values(), {...defaults, enabled});
  }
  assert.deepEqual(ui.calls, []);
});

test('TestSendNoticeSave: all 32 combinations survive reopening, including disabled choices', async () => {
  for (let n = 0; n < 32; n++) {
    const ui = fixture();
    const prefs = Object.fromEntries(Object.keys(defaults).map((k,i) => [k, !!(n & (1 << i))]));
    for (const [k,v] of Object.entries(prefs)) ui.inputs[k].checked = v;
    ui.inputs.enabled.onchange();
    await ui.confirm();
    assert.deepEqual(ui.calls, [prefs]);
    ui.open();
    assert.deepEqual(ui.values(), prefs);
    assert.equal(ui.inputs.sound.disabled, !prefs.enabled);
  }
});

test('TestSendNoticeDiscard: cancel and rejected save leave snapshot intact', async () => {
  const ui = fixture(Object.freeze({...defaults, sound:false}), true);
  ui.inputs.start.checked = true;
  ui.open();
  assert.equal(ui.inputs.start.checked, false);
  assert.deepEqual(ui.calls, []);
  ui.inputs.sound.checked = true;
  await assert.rejects(ui.confirm(), /write failed/);
  assert.match(ui.page(), /失败或中断、发送成功 · 静音/);
  ui.open();
  assert.equal(ui.inputs.sound.checked, false);
});
