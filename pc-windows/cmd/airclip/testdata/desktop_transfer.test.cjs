// node --test testdata/desktop_transfer.test.cjs; synthetic snapshots only.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = ['desktop_shared.js', 'desktop_settings.js', 'desktop.js']
  .map(name => fs.readFileSync(path.join(__dirname, '..', name), 'utf8')).join('\n');
const job = (id, props = {}) => ({ID:id, Batch:id.split(':')[0], Name:'sample.txt', Peer:'test',
  Size:100, Bytes:40, Sending:true, State:'running', Route:'lan', Total:1, ...props});
const offer = {ID:'1', Target:'test', Summary:'test.txt', Online:true, CanWAN:true, WANMask:6};
function fixture(snapshot) {
  const calls = [], node = {classList:{toggle(){}}, setAttribute(){}, contains:() => true,
    querySelector:()=>null, showModal(){this.open=true}, close(){this.open=false}};
  const sandbox = {
    document:{body:node, querySelectorAll:()=>[], querySelector:key => key === '#drop' ? null : node},
    window:{airclip:async (_, q) => {
      if (q.action !== 'rect') calls.push(structuredClone(q));
      if (q.action === 'exitStatus') return snapshot.busy;
      if (q.action === 'review') return snapshot.review;
      if (['dismissReceived','clear'].includes(q.action) && snapshot.failure) throw Error(snapshot.failure);
      if (q.action === 'dismissReceived') sandbox.snapshot.lanReceived = sandbox.snapshot.lanReceived.filter(r => r.Key !== q.id || r.Revision !== q.value);
      if (q.action === 'clear') sandbox.snapshot.lanReceived = [];
    }},
    setTimeout(){}, clearTimeout(){},
    ResizeObserver:class {observe(){}}, matchMedia:() => ({}), setInterval() {},
    snapshot:{server:'https://example.invalid', online:true, ...snapshot},
  };
  // No host, polling, timers or network. Exercise the production templates and command dispatch.
  const ui = vm.runInNewContext(source.slice(0, source.lastIndexOf('\npoll();')) + `
    s = snapshot; render = transfers; poll = async () => transfers();
    ({html:transfers, home, action, check:(job, checked) => section.onchange({target:{checked,dataset:{i:0,job}}})});`, sandbox);
  ui.html();
  return {...ui, node, click:target => sandbox.document.onclick({target}), calls, s:sandbox.snapshot};
}
test('Dev22 remove uses the displayed failure once and refuses stale controls', async () => {
  const {html,action,s,node,calls} = fixture({tasks:[job('same:0',{State:'failed', FailureID:'first', Retryable:true})]});
  assert.match(html(), /data-action="dismiss" data-job="same:0" data-failure="first"/);
  await action('dismiss', 'same:0', 'first');
  assert.ok(!node.open);
  assert.deepEqual(calls, [{action:'resolve',id:'same:0',state:'dismiss',value:'first'}]);
  s.tasks[0].FailureID = 'second';
  await assert.rejects(action('dismiss','same:0','first'), /状态已变化/);
  s.tasks[0].FailureID = '';
  assert.doesNotMatch(html(), /data-action="dismiss"|data-action="retry"/);
  assert.equal(calls.length,1);
});
test('Dev22 global history confirmation binds review and reports partial failure', async () => {
  const review = {count:9, failed:3, received:2, token:'scope'};
  const {action,node,calls} = fixture({review});
  await action('clear');
  assert.match(node.innerHTML,/9 条收发记录.*文字正文.*3 个失败任务.*放弃/);
  assert.match(node.innerHTML,/保留已接收文件、发送原件/);
  await action('close');
  assert.deepEqual(calls,[{action:'review'}]);
  await action('tab1');
  await action('clear');
  await action('confirm');
  assert.equal(node.open,false);
  assert.deepEqual(calls.slice(1),[{action:'review'},{action:'clear',token:'scope'}]);
  assert.match(node.textContent,/已清除 9 条收发记录、2 条局域网接收记录、3 个失败任务/);
  const failed = fixture({review,failure:'部分未清除'});
  await failed.action('clear');
  await assert.rejects(failed.action('confirm'),/部分未清除/);
  assert.equal(failed.node.open,false);
  assert.ok(!failed.node.textContent);
});
test('Dev21 home separates server timing from explicit public presence and offline storage', () => {
  const d = {id:'peer', name:'phone', platform:'android', mask:4, publicKnown:true, online:true};
  const {home,s} = fixture({devices:[d], serverMs:3176});
  const badge = () => home().split('class="actions grow badges">')[1].split('</div>')[0];
  assert.match(badge(), /<i class="dot"><\/i>公网在线<\/span><span class="pill latency blue" title="[^"]*服务器[^"]*">3176ms<\/span>/);
  d.online = false;
  assert.match(badge(), /设备离线.*3176ms/);
  assert.match(home(), /可公网暂存/);
  d.mask = 2;
  assert.doesNotMatch(home(), /可公网暂存/);
  d.publicKnown = false;
  assert.match(badge(), /状态未知/);
  s.online = false;
  s.serverUnreachable = true;
  assert.match(badge(), /服务器不可达/);
  assert.doesNotMatch(badge(), /ms/);
  s.disconnect = true;
  assert.match(badge(), /已断开服务器/);
  assert.doesNotMatch(badge(), /ms/);
  s.disconnect = false;
  s.serverInvalid = true;
  assert.match(badge(), /服务器地址无效/);
  s.serverInvalid = false;
  s.server = '';
  assert.match(badge(), /未配置服务器/);
  assert.doesNotMatch(badge(), /仅局域网|ms/);
});
test('Dev21 home LAN measurements never fall back to the server or display invalid values', () => {
  const d = {id:'peer', name:'phone', mask:7, lan:true, lanMs:0, online:true};
  const {home} = fixture({devices:[d], serverMs:93});
  assert.match(home(), /局域网直连<\/span><span class="pill latency good" title="[^"]*目标设备[^"]*">0ms<\/span>/);
  for (const ms of [-1, null, undefined, NaN, '1']) {
    d.lanMs = ms;
    assert.doesNotMatch(home(), /pill latency/);
  }
  d.mask = 4;
  assert.match(home(), /公网在线.*93ms/);
});
test('selection survives reorder, detail, and pause; no draft or wait IDs reach transfer controls', async () => {
  const {html, action, check, s, calls} = fixture({sendWait:offer, unsent:[{...offer, Expires:42}],
    tasks:[job('a:0',{Total:2}), job('a:1',{State:'done'}), job('b:0')]});
  await check('batch:a', true);
  await check('batch:b', true);
  assert.match(html(), /已选 2 项/);
  await check('batch:b', false);
  s.tasks.reverse();
  assert.match(html(), /data-i="1" data-job="batch:a" checked/);
  await action('detail1');
  await action('all');
  assert.match(html(), /已选 1 项/);
  await action('back');
  assert.match(html(), /data-job="batch:a" checked/);
  await action('all');
  assert.match(html(), /已选 4 项/);
  await action('pause');
  assert.deepEqual(calls, [{action:'control', state:'paused', ids:['b:0','a:0'], whole:true}]);
  assert.match(html(), /已选 4 项/);
  await action('clearSelection');
  assert.doesNotMatch(html(), /已选| checked/);
});
test('delegated card clicks toggle once, while nested actions only send the chosen command', async () => {
  const {html, click, check, calls} = fixture({sendWait:offer});
  let checked = false;
  const input = {
    closest:selector => selector.includes('input') ? input : null,
    click() { click(input); check('wait:1', checked = !checked); },
  };
  const card = {querySelector:() => input};
  const content = {closest:selector => selector === '[data-select]' ? card : null};
  await click(content);
  assert.match(html(), /已选 1 项/);
  input.click();
  assert.doesNotMatch(html(), /已选/);
  await click(content);
  assert.deepEqual(calls, []);
  const button = {dataset:{action:'useWAN', job:'1'}, hasAttribute:() => false, setAttribute(){}, removeAttribute(){}};
  await click({closest:selector => selector === '[data-action]' ? button : card});
  assert.deepEqual(calls, []);
  assert.match(html(), /已选 1 项/);
});
test('Dev18 native consent is read-only on desktop, including obsolete commands and snapshots', async () => {
  const {s, html, calls, action} = fixture({sendWait:offer});
  assert.match(html(), /等待确认通道/);
  assert.doesNotMatch(html(), /storeWait| 秒|暂无正在传输/);
  await action('all');
  await action('storeWait','1');
  await action('useWAN','old');
  assert.deepEqual(calls, []);
  await action('useWAN','1');
  assert.match(html(), /已选 1 项/);
  s.sendWait = {...offer, ID:'2', Online:false, CanWAN:false, CanStore:true, Seconds:9};
  s.online = false;
  assert.doesNotMatch(html(), /已选|对方离线|storeWait|useWAN/);
  await action('storeWait','2');
  s.online = true;
  assert.doesNotMatch(html(), /9 秒|storeWait|useWAN|cancelWait/);
  await action('storeWait','2');
  s.sendWait = {...s.sendWait, ID:'3', CanStore:false};
  assert.doesNotMatch(html(), /storeWait|useWAN/);
  await action('cancelWait','3');
  await action('sendChoice','3');
  assert.deepEqual(calls, []);
  s.sendWait = null;
  s.unsent = [{...offer, Expires:42}];
  assert.match(html(), /未发送[\s\S]*重新核验/);
  assert.doesNotMatch(html(), /storeWait|useWAN|暂无正在传输/);
});
test('same display identity survives merge, preparation, tracked progress and draft restoration', async () => {
  const id = 'display_sample';
  const {s,html,calls,action} = fixture({sendWait:{...offer,DisplayID:id}, tasks:[job('old:0')]});
  await action('all');
  const prior = html();
  assert.match(prior,/data-job="display:display_sample" checked/);
  s.sendWait = {...s.sendWait, ID:'2', Summary:'merged.txt'};
  assert.match(html(),/data-job="display:display_sample" checked[\s\S]*merged.txt/);
  await action('useWAN','1');
  await action('cancelWait','1');
  assert.deepEqual(calls, []);
  s.sendWait = null;
  s.sendPreparations = [{DisplayID:id, Target:'test', Summary:'merged.txt', Phase:'正在建立传输'}];
  assert.match(html(),/data-job="display:display_sample" checked[\s\S]*准备中/);
  assert.doesNotMatch(html(), /useWAN|cancelWait|storeWait/);
  s.sendPreparations = [];
  s.unsent = [{ID:'draft-key',DisplayID:id,Target:'test',Summary:'merged.txt',Expires:42}];
  assert.match(html(),/data-job="display:display_sample" checked[\s\S]*未发送/);
  s.unsent = [];
  s.sendPreparations = [{DisplayID:id,Target:'test',Summary:'merged.txt',Phase:'正在核对未发送任务'}];
  assert.match(html(),/data-job="display:display_sample" checked/);
  s.sendPreparations = [];
  s.tasks = [job('next:0'),job('old:0'),job('new:0',{Name:'merged.txt'}),job('new:1')];
  s.displayBatches = {new:id};
  const progress = html();
  assert.match(progress,/data-job="display:display_sample" checked/);
  assert.match(progress,/old:0|batch:old/);
  assert.ok(progress.indexOf('batch:old') < progress.indexOf('display:display_sample'));
  assert.ok(progress.indexOf('display:display_sample') < progress.indexOf('batch:next'));
  assert.doesNotMatch(progress,/data-job="batch:next" checked/);
  await action('cancelWait','2');
  await action('pause');
  assert.deepEqual(calls,[{action:'control',state:'paused',ids:['old:0','new:0','new:1'],whole:true}]);
});
test('closing the exit dialog keeps transfers; active exit requires explicit consent', async () => {
  const {node,action,calls}=fixture({busy:true,tasks:[job('a:0')]});
  await action('quit');
  assert.match(node.innerHTML,/继续传输/);
  assert.match(node.innerHTML,/暂停并退出/);
  await action('close');
  assert.deepEqual(calls,[{action:'exitStatus'}]);
  await action('quit'); await action('confirm');
  assert.deepEqual(calls.at(-1),{action:'quit',flag:true});
  const idle=fixture({busy:false}); await idle.action('quit');
  assert.doesNotMatch(idle.node.innerHTML,/暂停并退出/);
  await idle.action('confirm'); assert.deepEqual(idle.calls.at(-1),{action:'quit'});
});
const summary = n => ({Key:n.toString(16).padStart(12,'0'),Revision:n.toString(16).padStart(32,'a'),Total:1,Saved:0,Pending:1,Cancelled:false,Unconfirmed:false});
const removeButton = r => ({closest:() => ({dataset:{action:'dismissReceived',received:r.Key,revision:r.Revision},hasAttribute:()=>false,setAttribute(){},removeAttribute(){}})});

test('Dev23 remove one pending LAN receipt directly on each tab, bound to the visible revision', async () => {
  const [first,second] = [summary(1),summary(2)];
  const {click,action,node,html,calls} = fixture({lanReceived:[first,second]});
  assert.equal(html().match(/已保存 0 · 待确认 1/g).length,2);
  assert.equal(html().match(/移除记录不影响/g).length,1);
  assert.match(html(),new RegExp(`data-action="dismissReceived" data-received="${first.Key}" data-revision="${first.Revision}"`));
  await click(removeButton(first));
  assert.ok(!node.open);
  assert.doesNotMatch(html(),new RegExp(first.Key));
  await action('tab2');
  assert.match(html(),new RegExp(second.Key));
  await click(removeButton(second));
  assert.ok(!node.open);
  assert.doesNotMatch(html(),/局域网接收记录/);
  assert.deepEqual(calls,[first,second].map(r=>({action:'dismissReceived',id:r.Key,value:r.Revision})));
});
test('Dev23 stale or malformed receipt controls and failed removal keep the current summary', async () => {
  const r = summary(1);
  const {click,calls,html,node} = fixture({lanReceived:[r],failure:'保存接收记录失败'});
  await click(removeButton({...r,Revision:'b'.repeat(32)}));
  assert.match(node.textContent,/记录已变化/);
  assert.equal(calls.length,0);
  await click(removeButton(r));
  assert.match(node.textContent,/保存接收记录失败/);
  assert.match(html(),new RegExp(r.Key));
  assert.equal(calls.length,1);
  for (const Revision of ['',null,undefined,'x'.repeat(32),'A'.repeat(32),'1'.repeat(33),'" onclick="x']) {
    assert.doesNotMatch(fixture({lanReceived:[{...r,Revision}]}).html(),/dismissReceived|onclick/);
  }
});
test('Dev23 receipt-only global clear uses the full review even when the display is capped', async () => {
  const review={count:0,failed:0,received:27,token:'all-27'};
  const {action,html,node,calls} = fixture({review,lanReceived:Array.from({length:20},(_,i)=>summary(i))});
  await action('clear');
  assert.match(node.innerHTML,/27 条局域网接收记录/);
  assert.match(node.innerHTML,/待核对的发送记录.*移除局域网接收记录不影响该批次的回执和续传数据/);
  assert.doesNotMatch(node.innerHTML,/放弃|失败任务/);
  await action('confirm');
  assert.equal(node.open,false);
  assert.match(node.textContent,/已清除 27 条局域网接收记录/);
  assert.doesNotMatch(html(),/dismissReceived/);
  assert.deepEqual(calls,[{action:'review'},{action:'clear',token:'all-27'}]);
});
test('receipt summaries stay separate from live task controls', async () => {
  const row = {...summary(0),Key:'0123abcd1234',Total:10,Saved:6};
  const {html,action,s,calls}=fixture({lanReceived:[row]});
  assert.match(html(),/局域网接收记录/);
  assert.match(html(),/已保存 6 · 待确认 1 · 无记录 3/);
  assert.doesNotMatch(html(),/data-job|全选|全部继续|暂无正在传输/);
  await action('tab2'); assert.match(html(),/局域网接收记录/);
  await action('tab1'); assert.doesNotMatch(html(),/局域网接收记录/);
  await action('tab0');
  row.Cancelled=true;
  assert.match(html(),/已取消/);
  row.Unconfirmed=true;
  assert.match(html(),/取消未确认/);
  assert.doesNotMatch(html(),/已取消/);
  s.lanReceived=[null,{...row,Key:'<script>'},{...row,Saved:10},{...row,Pending:-1},{...row,Pending:10}];
  assert.doesNotMatch(html(),/局域网接收记录|script/);
  s.lanReceived=Array.from({length:25},(_,i)=>({...row,Key:i.toString(16).padStart(12,'0')}));
  assert.equal(html().match(/接收批次/g).length,3);
  await action('toggleReceived'); assert.equal(html().match(/接收批次/g).length,20);
  s.tasks=[job('active:0')]; html(); await action('all'); await action('pause');
  assert.deepEqual(calls,[{action:'control',state:'paused',ids:['active:0'],whole:true}]);
});
test('legacy handoff does not guess a batch from a matching name', async () => {
  const {s,html,action} = fixture({sendWait:{...offer,DisplayID:'display_sample'}});
  await action('all');
  s.sendWait = null;
  s.tasks = [job('legacy:0',{Name:offer.Summary})];
  assert.doesNotMatch(html(), /已选| checked/);
});
test('progress remains visible during recovery; a receiver gap is not a completed file', async () => {
  const {s, html, calls, action} = fixture({tasks:[job('a:0',{Note:'等待局域网恢复，正在重试未确认的分片'})]});
  assert.match(html(), /40%[\s\S]*正在重连/);
  s.tasks[0].Note = '等待局域网恢复，下一项尚未发送';
  assert.match(html(), /40%[\s\S]*正在重连/);
  s.tasks[0].RemotePaused = true;
  assert.match(html(), /对方暂停/);
  assert.doesNotMatch(html(), /正在重连/);
  s.tasks[0].RemotePaused = false;
  s.tasks[0].Note = '等待接收端确认';
  assert.doesNotMatch(html(), /正在重连/);
  const id = 'gap:' + 'a'.repeat(32);
  s.tasks = [job('a:0',{Sending:false, State:'done', Index:0, Total:3, Bytes:100}),
    job(id,{Batch:'a', Name:'等待下一项', Sending:false, Index:1, Total:3, Bytes:0, Size:0})];
  assert.match(html(), /1 \/ 3 件/);
  assert.doesNotMatch(html(), /100%|离线暂存/);
  await action('all');
  await action('pause');
  assert.deepEqual(calls, [{action:'control', state:'paused', ids:[id], whole:true}]);
});
