const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = fs.readFileSync(path.join(__dirname, '..', 'desktop.js'), 'utf8');
const paint = source.slice(source.indexOf('function afterStartupPaint('), source.indexOf('function animatePage('));

function fixture({painted = false, supported = true, throws = false} = {}) {
  const frames = [], tasks = [], events = [];
  let notify;
  class Observer {
    static supportedEntryTypes = ['paint'];
    constructor(callback) { notify = callback; }
    observe(options) {
      assert.equal(options.type, 'paint');
      assert.equal(options.buffered, true);
      if (throws) throw new Error('paint observation unavailable');
      events.push('observe');
    }
    disconnect() { events.push('disconnect'); }
  }
  vm.runInNewContext(paint + `\nafterStartupPaint(reveal);`, {
    window: {
      performance: {getEntriesByName(name, type) {
        assert.equal(name, 'first-contentful-paint');
        assert.equal(type, 'paint');
        return painted ? [{}] : [];
      }},
      PerformanceObserver: supported ? Observer : undefined,
    },
    requestAnimationFrame(fn) { frames.push(fn); },
    setTimeout(fn, ms) { assert.equal(ms, 0); tasks.push(fn); },
    reveal() { events.push('reveal'); },
  });
  assert.deepEqual(events, []);
  frames.shift()();
  assert.deepEqual(events, []);
  tasks.shift()();
  return {events, frames, report: name => notify({getEntriesByName: key => key === name ? [{}] : []})};
}

test('Dev20 already painted or unsupported: release on the first render task', () => {
  for (const options of [{painted:true}, {supported:false}]) {
    const {events, frames} = fixture(options);
    assert.deepEqual(events, ['reveal']);
    assert.equal(frames.length, 0);
  }
});

test('Dev20 observer setup failure releases the cover without another frame', () => {
  const {events, frames} = fixture({throws:true});
  assert.deepEqual(events, ['disconnect', 'reveal']);
  assert.equal(frames.length, 0);
});

test('Dev20 content paint releases immediately, once, even with a late frame callback', () => {
  const f = fixture();
  f.report('first-paint');
  assert.deepEqual(f.events, ['observe']);
  f.report('first-contentful-paint');
  assert.deepEqual(f.events, ['observe', 'disconnect', 'reveal']);
  f.frames.shift()();
  assert.deepEqual(f.events, ['observe', 'disconnect', 'reveal']);
});

test('Dev20 missing paint report never holds the cover past the next render opportunity', () => {
  const f = fixture();
  f.frames.shift()();
  f.report('first-contentful-paint');
  assert.deepEqual(f.events, ['observe', 'disconnect', 'reveal']);
  assert.equal(f.frames.length, 0);
});
