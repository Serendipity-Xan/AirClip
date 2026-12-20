// node --test testdata/send_notice_navigation.test.cjs; no browser, timers or network.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = ['desktop_shared.js', 'desktop_settings.js', 'desktop.js']
  .map(name => fs.readFileSync(path.join(__dirname, '..', name), 'utf8')).join('\n');
const item = (Batch, Name, extra = {}) => ({Batch, Name, ID:Batch + ':0', Sending:true, Peer:'same phone',
  At:'2026-12-10T10:15:00Z', Size:100, Bytes:30, Route:'lan', State:'running', ...extra});
const notice = fields => ({SendNotice:{Group:5, ...fields}});
function fixture(extra = {}) {
  const calls = [], nodes = new Map(), frames = [];
  const get = key => {
    if (key === '#drop') return null;
    if (!nodes.has(key)) nodes.set(key, {
      classList:{toggle(){},add(){}}, style:{setProperty(){}}, setAttribute(){}, contains:()=>false,
      close(){this.open = false;}, replaceChildren(){}, querySelector:()=>null,
    });
    return nodes.get(key);
  };
  const snapshot = {sendGroup:5, version:0, devices:[], ...extra};
  let history = [];
  const sandbox = {
    document:{body:get('body'), documentElement:get('html'), querySelector:get, querySelectorAll:()=>[]},
    window:{airclip:async (_, q) => {
      calls.push(q.action);
      if (q.action === 'snapshot') return structuredClone(snapshot);
      if (q.action === 'history') return {list:structuredClone(history),version:snapshot.version};
    }},
    ResizeObserver:class {observe(){}}, matchMedia:()=>({}),
    requestAnimationFrame:fn => frames.push(fn), setTimeout:fn => fn(),
  };
  // Run actual poll, render, selection and action logic, not a reimplemented filter.
  const ui = vm.runInNewContext(source.slice(0,source.lastIndexOf('\npoll();')) + `
    ({poll,action,selection:()=>batchSelection.size + itemSelection.size, controls:()=>liveRows.length})`, sandbox);
  const html = () => get('section').innerHTML + get('#body').innerHTML;
  return {...ui, snapshot, calls, html, dialog:get('dialog'),
    startup(){ get('html').dataset = {startup:'native'}; },
    paint(){ return frames.shift()(); },
    records(rows) { history = rows; snapshot.version++; },
    async open(page = '') {snapshot.page = page; await ui.poll(); return html();},
    readOnly() {
      assert.deepEqual(calls.filter(a => !['rect','theme','snapshot','history','focus'].includes(a)), []);
      assert.deepEqual([...html().matchAll(/data-action="([^"]+)"/g)].map(m=>m[1]), ['live']);
      assert.doesNotMatch(html(), /data-job|data-select|<input|data-toggle/);
      assert.equal(ui.controls(),0);
      assert.equal(ui.selection(),0);
    },
  };
}

test('only the exact outgoing batch, live before ledger and history; no stale controls', async () => {
  const ui = fixture({tasks:[item('same','file.txt'),item('other','file.txt',{Peer:'other phone'}),
    item('same','incoming',{Sending:false})],
    lanBatches:[{ID:'d',Target:'ledger',Items:['pending'],CanCheck:true,CanResume:true}]});
  ui.records([item('same','saved'),item('same','received',{Sending:false}),item('other','unrelated')]);
  await ui.open('live');
  await ui.action('all');
  assert.ok(ui.selection());
  ui.dialog.open = true;
  const live = await ui.open(notice({Batch:'same',DeliveryID:'d'}));
  assert.equal(ui.dialog.open,false);
  assert.match(live,/file.txt/);
  assert.doesNotMatch(live,/other phone|incoming|ledger|saved|received|unrelated/);
  for (const a of ['confirm','continueLAN','checkLAN','resume','pending','clear','picker']) await ui.action(a,'d');
  ui.readOnly();
  ui.snapshot.tasks[0].State = 'done';
  assert.match(await ui.open(),/ledger.*|pending/);
  ui.readOnly();
  ui.snapshot.lanBatches = [];
  assert.match(await ui.open(),/saved/);
  assert.doesNotMatch(ui.html(),/other phone|incoming|ledger|file.txt|received|unrelated/);
  ui.readOnly();
});

test('catch-up includes only explicit history IDs; missing and deleted rows never widen the filter', async () => {
  const ui = fixture({tasks:[item('a','unrelated live')]});
  ui.records([item('a','first'),item('a','second'),item('b','third'),item('c','recent'),
    item('a','received',{Sending:false}),item('gone','inbound',{Sending:false})]);
  const html = await ui.open(notice({History:['a','gone','b','a']}));
  assert.match(html,/1 批发送记录已不可用/);
  assert.match(html,/第 1 批 · 2 项[\s\S]*second[\s\S]*first[\s\S]*第 2 批 · 1 项[\s\S]*third/);
  assert.doesNotMatch(html,/recent|received|inbound|unrelated live|第 3 批/);
  ui.readOnly();
  ui.records([item('c','recent'),item('a','received',{Sending:false})]);
  assert.match(await ui.open(),/已失效/);
  assert.doesNotMatch(ui.html(),/recent|received|unrelated live/);
  ui.readOnly();
});

test('waiting, draft and failed cards use exact IDs, never DisplayID or action commands', async () => {
  const ui = fixture({sendWait:{ID:'7',DisplayID:'alias',Summary:'wait',Target:'phone',CanStore:true},
    unsent:[{ID:'8',Summary:'draft',Target:'phone',Expires:4102444800}],
    tasks:[item('picker','broken',{State:'failed',Retryable:true,Note:'<unsafe>'})]});
  for (const [target,pattern] of [[{WaitID:'7'},/wait/],[{DraftID:'8'},/draft/],[{Batch:'picker'},/broken[\s\S]*&lt;unsafe&gt;/]]) {
    assert.match(await ui.open(notice(target)),pattern);
    ui.readOnly();
  }
  ui.snapshot.unsent[0].Expires = 1;
  for (const target of [{WaitID:'alias'},{WaitID:'8'},{DraftID:'8'},{Batch:'pick'},{History:['']},{}]) {
    assert.match(await ui.open(notice(target)),/已失效/);
    ui.readOnly();
  }
});

test('taskbar shows live before decrypting history, cold or already open', async () => {
  const ui = fixture({tasks:[item('a','in-progress')]});
  ui.startup();
  ui.records([item('old','saved')]);
  assert.match(await ui.open('live'), /in-progress/);
  assert.equal(ui.calls.includes('history'), false);
  assert.ok(ui.calls.includes('focus'));
  ui.snapshot.page = '';
  await ui.paint();
  assert.ok(ui.calls.indexOf('history') > ui.calls.indexOf('firstFrame'));
  ui.records([item('old','revised')]);
  ui.calls.length = 0;
  await ui.open('live');
  assert.equal(ui.calls.includes('history'), false);
  assert.match(await ui.open(notice({Batch:'old'})), /revised/);
  ui.readOnly();
});

test('sequential clicks, wrong group, group change and taskbar reset', async () => {
  const ui = fixture({tasks:[item('a','outgoing'),item('b','other'),item('c','incoming',{Sending:false})]});
  assert.match(await ui.open(notice({Batch:'a'})),/outgoing/);
  assert.match(await ui.open(notice({Batch:'b'})),/other/);
  assert.doesNotMatch(ui.html(),/outgoing|incoming/);
  assert.match(await ui.open(notice({Batch:'c'})),/已失效/);
  assert.match(await ui.open(notice({Batch:'a',Group:4})),/已失效/);
  await ui.open(notice({Batch:'a'}));
  ui.snapshot.sendGroup++;
  assert.match(await ui.open(),/已失效/);
  ui.readOnly();
  const all = await ui.open('live');
  for (const text of ['outgoing','incoming','other','data-action="clear"']) assert.ok(all.includes(text));
  assert.equal(ui.controls(),3);
});
