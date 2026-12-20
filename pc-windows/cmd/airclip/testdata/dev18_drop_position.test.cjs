// Runs the embedded renderer with a synthetic DOM, clock and native bridge.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = ['desktop_shared.js','desktop_settings.js','desktop.js']
  .map(name => fs.readFileSync(path.join(__dirname,'..',name),'utf8')).join('\n');

function fixture(position = {edge:'top',percent:50}, holdBegin = false, bridge) {
  const calls = [], nodes = new Map(), frames = [], timers = [], effects = [];
  const get = key => {
    if (key === '#drop' || key === '#editor') return null;
    if (!nodes.has(key)) nodes.set(key, {
      dataset:{}, style:{setProperty(){}}, classList:{toggle(){},add(name){effects.push(name);}},
      contains:()=>false, setAttribute(k,v){this[k]=v;}, focus(){}, querySelector:get,
      set innerHTML(value){this.html=value;this.renders=(this.renders||0)+1;},
      content:{cloneNode(){}}, replaceWith(){},
    });
    return nodes.get(key);
  };
  const edges = ['top','bottom','left','right'].map(edge => Object.assign(get(edge),{dataset:{edge}}));
  const document = {body:get('body'),documentElement:get('html'),querySelector:get,
    querySelectorAll:q=>q==='[data-edge]' ? edges : []};
  document.documentElement.dataset.startup = 'native';
  let release;
  const sandbox = {document, ResizeObserver:class {observe(){}},matchMedia:()=>({matches:false}),
    requestAnimationFrame(fn){frames.push(fn);},setTimeout(fn,ms){timers.push({fn,ms});},
    window:{airclip:async (_,q)=>{
      calls.push(structuredClone(q));
      if (q.action !== 'dropPreview') return bridge?.(q);
      if (q.state === 'begin' && holdBegin) return new Promise(resolve=>{release=resolve;});
      if (q.state === 'move' || q.state === 'step') position = {edge:q.value,percent:q.mask};
      return {...position};
    }}};
  const ui = vm.runInNewContext(source.slice(0,source.lastIndexOf('\npoll();'))+`
    s = {devices:[], name:'Fixture', theme:'dark', version:0};
    ({show,openSettings,render,action,poll,record,sub:()=>subpage, snapshot:p=>{s.dropPosition=p;render();}})`, sandbox);
  return {...ui,get,document,calls,frames,timers,effects, release:()=>release(position),
    preview:()=>calls.filter(q=>q.action==='dropPreview'),
    async open(){ui.show(3);await ui.action('pref-dropPosition');}};
}

test('Dev18 first frame follows render once, with no minimum splash duration', async ()=>{
  const f = fixture();
  f.show(0);
  assert.ok(f.get('#body').html.length > 0);
  assert.deepEqual(f.effects,[]);
  assert.equal(f.frames.length,1);
  assert.ok(!f.calls.some(q=>q.action==='firstFrame'));
  f.frames.shift()();
  assert.deepEqual(f.timers.map(t=>t.ms),[0]);
  await f.timers.shift().fn();
  f.show(3);
  assert.deepEqual(f.effects,['enter']);
  assert.equal(f.frames.length,0);
  assert.equal(f.calls.filter(q=>q.action==='firstFrame').length,1);
});

test('Dev19 only a stored text row offers copy and removal, with escaped preview', ()=>{
  const f=fixture();
  const row={Name:'<img src=x>',Peer:'peer',Route:'lan',Size:6,At:new Date().toISOString()};
  assert.doesNotMatch(f.record(row),/copyHistoryText|removeHistoryText/);
  const rendered=f.record({...row,TextID:'LOCAL'});
  assert.match(rendered,/copyHistoryText.*data-job="LOCAL".*removeHistoryText/);
  assert.doesNotMatch(rendered,/<img/);
});

test('Dev19 first home frame never waits for the full history bridge', async ()=>{
  for (const theme of ['light','dark','system']) {
    const f=fixture(undefined,false,q=>{
      if (q.action==='snapshot') return {name:'Fixture',theme,devices:[],version:7};
      if (q.action==='history') return {version:7,list:[]};
    });
    await f.poll();
    assert.equal(f.frames.length,1);
    assert.equal(f.calls.find(q=>q.action==='theme').flag,theme==='dark');
    assert.equal(f.calls.filter(q=>q.action==='history').length,0);
    f.frames.shift()();
    await f.timers.shift().fn();
    await new Promise(resolve=>setImmediate(resolve));
    const commands=f.calls.map(q=>q.action);
    assert.ok(commands.indexOf('firstFrame') < commands.indexOf('history'));
    assert.equal(commands.filter(a=>a==='firstFrame').length,1);
  }
});

test('Dev18 all edges reset, retain same-side steps, center and restore', async ()=>{
  const f = fixture(), g = f.get;
  await f.open();
  assert.equal(g('#dropAxis').textContent,'水平位置');
  assert.equal(g('#dropPercent').value,50);
  assert.equal(g('#dropMinus').textContent+g('#dropPlus').textContent,'←→');
  for (const edge of ['right','left','bottom','top']) {
    g('#dropPlus').onclick();
    assert.equal(g('#dropPercent').value,51);
    g(edge).onclick();
    assert.equal(g(edge)['aria-pressed'],'true');
    const vertical = edge==='right' || edge==='left';
    assert.equal(g('#dropAxis').textContent,vertical?'垂直位置':'水平位置');
    assert.equal(g('#dropMinus').textContent+g('#dropPlus').textContent,vertical?'↑↓':'←→');
    assert.equal(g('#dropPercent').value,50);
    g('#dropMinus').onclick();g(edge).onclick();
    assert.equal(g('#dropValue').textContent,'49%');
    g('#dropCenter').onclick();
    assert.deepEqual(f.preview().at(-1),{action:'dropPreview',state:'step',value:edge,mask:50});
  }
  assert.ok(!f.calls.some(q=>['dropzone','drop','picker','push'].includes(q.action)));
});

test('Dev18 continuous preview survives snapshots, then ends on back or navigation', async ()=>{
  const f = fixture({edge:'left',percent:0}), g = f.get;
  await f.open();
  assert.equal(g('#dropMinus').disabled,true);
  assert.equal(g('#dropAxis').textContent,'垂直位置');
  const before = g('#body').renders, slider = g('#dropPercent');
  for (const n of [5,75,100]) {
    slider.valueAsNumber=n;slider.oninput();
    f.snapshot({edge:'right',percent:49});
    assert.equal(g('#body').renders,before);
    assert.equal(slider.value,n);
  }
  assert.equal(g('#dropPlus').disabled,true);
  slider.onchange();
  assert.deepEqual(f.preview().map(q=>q.state),['begin','move','move','move','save']);
  assert.deepEqual(f.timers,[]);
  await f.action('pref-');
  assert.equal(f.sub(),'');
  assert.equal(f.preview().at(-1).state,'end');
  slider.oninput();
  assert.equal(f.preview().at(-1).state,'end');
  await f.action('pref-dropPosition');
  assert.equal(slider.value,100);
  f.show(3);
  assert.deepEqual(f.preview().slice(-2).map(q=>q.state),['begin','end']);
});

test('Dev22 drop window returns directly to settings and ends preview before accepting files', async () => {
  for (const key of ['Escape','ArrowLeft']) {
    const f = fixture();
    f.show(3);
    const main = f.get('main');
    main.scrollTop = 97;
    let focused = false, prevented = false;
    f.get('[data-action="pref-dropPosition"]').focus = () => focused = true;
    assert.match(f.get('#body').html, /pref-dropPosition/);
    await f.action('pref-dropPosition');
    assert.match(f.get('header').html, /aria-label="返回设置"/);
    assert.match(f.get('#body').html, /打开投递浮窗[\s\S]*拖拽快捷键[\s\S]*位置与实时预览/);
    f.document.onkeydown({key,altKey:key==='ArrowLeft',preventDefault:()=>prevented=true});
    assert.equal(f.sub(),'');
    assert.ok(focused && prevented);
    assert.equal(main.scrollTop,97);
    assert.deepEqual(f.preview().map(q=>q.state), ['begin','end']);
  }
  const f = fixture();
  await f.open();
  await f.action('dropzone');
  assert.deepEqual(f.calls.slice(-2).map(q=>q.state || q.action), ['end','dropzone']);
  assert.equal(f.sub(),'');
});

test('Dev18 delayed preview reply cannot reactivate the editor after exit', async ()=>{
  const f = fixture(undefined,true);
  await f.open();
  f.show(3);
  f.release();
  await new Promise(resolve=>setImmediate(resolve));
  assert.deepEqual(f.preview().map(q=>q.state),['begin','end']);
  assert.equal(f.get('#dropPlus').onclick,undefined);
});
