// Synthetic renderer only. No network, clipboard or Windows integration.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = ['desktop_shared.js', 'desktop_settings.js', 'desktop.js']
  .map(file => fs.readFileSync(path.join(__dirname, '..', file), 'utf8')).join('\n');

function fixture(reply) {
  const first = {id:'android-a00001', name:'同名手机', group:5, peerVersion:8, mask:7, platform:'Android'};
  const snapshot = {name:'<PC>', devices:[first,{...first,id:'android-a00002',peerVersion:9}],
    target:first.id, pullSource:'android-a00002', theme:'light', cacheDays:30, cacheMB:199,
    relayThreads:9, lanPort:22122, autoCopy:false, server:'https://example.invalid', sendGroup:5,
    token:'hidden-secret', dragEnabled:true, dragKey:'Alt+MouseLeft', dropPosition:{edge:'left',percent:75}};
  const nodes = new Map(), calls = [];
  function get(selector) {
    if (selector === '#drop') return null;
    if (!nodes.has(selector)) nodes.set(selector, {
      dataset:{}, style:{setProperty(){}}, classList:{toggle(){},add(){}}, querySelector:get,
      append(){}, isConnected:true, reportValidity:()=>true, showModal(){this.open=true;},
      value:'', setAttribute(){}, close(){this.open=false;},
    });
    return nodes.get(selector);
  }
  const document = {body:get('body'),querySelector:get,querySelectorAll:()=>[],createElement:()=>get('#editor')};
  const window = {airclip:async (_,q)=>{
    if (q.action === 'rect') return;
    calls.push(structuredClone(q));
    return reply?.(q);
  }};
  const api = vm.runInNewContext(source.slice(0,source.lastIndexOf('\npoll();')) + `
    s=snapshot; system={sendTo:true,autostart:true}; poll=()=>{};
    ({action, mountEditor, view:key=>{subpage=key;return settings();}, confirm:()=>submit()});`,
    {snapshot,document,window,ResizeObserver:class {observe(){}},matchMedia:()=>({}),setTimeout(){},clearTimeout(){}});
  return {...api,snapshot,calls,get};
}

test('Dev22 eight first-level categories show current values and keep system controls unique', () => {
  const f = fixture(), index = f.view('');
  const pages = ['devices','network','clipboard','dropPosition','shortcuts','storage','appearance','about'];
  assert.deepEqual([...index.matchAll(/data-action="pref-(\w+)"/g)].map(m=>m[1]),pages);
  assert.match(index,/&lt;PC&gt; · 默认发送至 同名手机 · a00001/);
  assert.match(index,/自动写入已关闭/);
  assert.match(index,/左侧 · 75% · Alt\+MouseLeft/);
  assert.match(index,/保留 30 天 · 缓存上限 199 MiB/);
  assert.doesNotMatch(index,/example.invalid|hidden-secret|android-|优先局域网/);
  assert.match(f.view('devices'),/默认拉取来源[\s\S]*同名手机 · a00002/);
  assert.match(f.view('network'),/同名手机 · a00001[\s\S]*同名手机 · a00002/);
  assert.doesNotMatch(f.view('clipboard'),/dragSettings|dropzone|sendTo|keys/);
  assert.doesNotMatch(f.view('storage'),/端口|并发/);
  assert.match(f.view('storage'),/文字记录及正文和已失败任务/);
  f.mountEditor();
  const content = pages.map(f.view).join('') + f.get('#editor').innerHTML;
  for (const text of ['完全断开服务器','添加到右键「发送到」菜单','id="secret"','data-action="keys"','data-action="dragSettings"']) {
    assert.equal(content.split(text).length-1,1,text);
  }
  assert.deepEqual(f.calls,[]);
});

test('Dev22 source choice binds the original peer and never initiates a pull or sets a send target', async () => {
  const f = fixture();
  await f.action('source');
  f.get('#source').value = f.snapshot.target;
  f.snapshot.devices.reverse();
  await f.confirm();
  assert.deepEqual(f.calls,[{action:'defaultPull',id:'android-a00001',flag:true,version:5,peerVersion:8,value:'android-a00002'}]);
  await f.action('source');
  f.get('#source').value = '';
  await f.confirm();
  assert.deepEqual(f.calls[1],{action:'defaultPull',id:'android-a00002',flag:false,version:5,peerVersion:9,value:'android-a00002'});
});

test('Dev22 each control submits only its own panel values', async () => {
  const f = fixture();
  await f.action('rename'); f.get('#name').value='PC'; await f.confirm();
  await f.action('directory'); f.get('#dir').value='D:\\test'; await f.confirm();
  await f.action('port'); f.get('#lanPort').valueAsNumber=22222; await f.confirm();
  await f.action('limits'); f.get('#cacheDays').valueAsNumber=30; f.get('#cacheMB').valueAsNumber=200; await f.confirm();
  f.get('#threads').valueAsNumber=11; await f.action('saveThreads');
  assert.deepEqual(f.calls,[{action:'settings',state:'rename',alias:'PC'},
    {action:'settings',state:'directory',address:'D:\\test'}, {action:'port',mask:22222},
    {action:'limits',state:'storage',value:'{"cacheDays":30,"cacheMB":200}'}, {action:'threads',mask:11}]);
});

test('Dev22 asynchronous network replies preserve newer edits and reject stale VPS bindings', async () => {
  let release;
  const f = fixture(()=>new Promise(resolve=>release=resolve));
  f.mountEditor();
  const input = f.get('#secret'), endpoint = f.get('#endpoint');
  const reveal = f.action('reveal');
  input.value='first'; input.oninput({target:input});
  release('existing'); await reveal;
  assert.equal(input.value,'first');
  endpoint.value = 'https://new.invalid';
  const save = f.action('saveNetwork');
  assert.deepEqual(f.calls.at(-1),{action:'settings',state:'connection',address:f.snapshot.server,version:5,value:endpoint.value,token:'first'});
  input.value='second'; input.oninput({target:input});
  endpoint.value='https://draft.invalid';
  release({address:'https://new.invalid',version:6}); await save;
  assert.equal(input.value,'second');
  assert.equal(endpoint.value,'https://draft.invalid');
  const read = f.action('readVps'); release({mb:123,hours:24}); await read;
  const refresh = f.action('readVps'); f.get('#hours').value=48;
  release({mb:124,hours:12}); await refresh;
  assert.equal(f.get('#hours').value,48);
  f.snapshot.sendGroup++;
  await assert.rejects(f.action('saveVps'),/重新读取/);
  assert.equal(f.calls.length,4);
});
