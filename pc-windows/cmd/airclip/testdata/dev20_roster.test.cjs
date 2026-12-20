const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = ['desktop_shared.js', 'desktop_settings.js', 'desktop.js']
  .map(name => fs.readFileSync(path.join(__dirname, '..', name), 'utf8')).join('\n');

test('Dev20 management rows stay outside sole selection and bind full ID on confirmation', async () => {
  const peer = id => ({id, group:7, peerVersion:3, name:'Phone <A>', platform:'android', mask:7});
  const snapshot = {id:'pc', devices:[peer('known-abcdef')], otherDevices:[peer('other-abcdef')],
    removedDevices:[peer('removed-abcdef')], canRepair:true, tasks:[]};
  const node = {classList:{toggle(){}}, setAttribute(){}, querySelector(){}, showModal(){}};
  const calls = [], restoreButton = {}, select = {value:'0'};
  const ui = vm.runInNewContext(source.slice(0, source.lastIndexOf('\npoll();')) + `
    s = snapshot; ({action, devices, home, target, pullPeers, confirm:() => submit()});`, {
    snapshot, URL, document:{body:node, querySelectorAll:() => [], querySelector:k => k === '#drop' ? null :
      k === '#pairedPhone' ? select : k === '[data-action="restoreScanned"]' ? restoreButton : node},
    window:{airclip:(_, cmd) => {
      if (cmd.action === 'pairInfo') return {uri:'airclip://pair?target_id=pc', png:'synthetic'};
      if (cmd.action !== 'rect') calls.push(structuredClone(cmd));
    }},
    ResizeObserver:class {observe(){}}, matchMedia:() => ({}), setTimeout(){}, clearTimeout(){}
  });
  assert.equal(ui.target().id, 'known-abcdef');
  assert.equal(ui.pullPeers().length, 1);
  assert.doesNotMatch(ui.home(), /other-abcdef|removed-abcdef/);
  assert.match(ui.devices(), /其他设备[\s\S]*other-abcdef[\s\S]*已移除的设备[\s\S]*removed-abcdef/);
  assert.doesNotMatch(ui.devices(), /Phone <A>/);
  for (const [action, id] of [['addDevice','other-abcdef'], ['restoreDevice','removed-abcdef']]) {
    await ui.action(action, id);
    await ui.confirm();
    assert.deepEqual(calls.pop(), {action, id, version:7, peerVersion:3});
  }
  await assert.rejects(ui.action('restoreDevice', 'abcdef'));
  snapshot.devices.push(peer('known2-abcdef'));
  assert.match(ui.home(), /known2-abcdef/);
  await ui.action('pair');
  assert.equal(calls.length, 0);
  restoreButton.onclick({stopPropagation(){}});
  assert.equal(calls.length, 0);
  await ui.confirm();
  assert.deepEqual(calls.pop(), {action:'restoreDevice', id:'removed-abcdef', version:7, peerVersion:3});
  await ui.action('pair');
  snapshot.removedDevices = [{...peer('removed-abcdef'), group:8}];
  assert.throws(() => restoreButton.onclick({stopPropagation(){}}));
});
