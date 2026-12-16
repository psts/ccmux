// node --test threadfollow_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const F = require("./threadfollow.js");

const at = (over) => F.decide({ pinned: true, gap: 0, delta: 0, up: false, same: true, ...over });

test("a page that follows goes on following when only the layout moved it, however far", () => {
  assert.equal(at({ gap: 731, delta: -670, same: false }), true, "the jump seen live");
  assert.equal(at({ gap: 731, delta: 0, same: false }), true);
});

test("the reader scrolling up lets go at once, also by a few pixels while words stream in", () => {
  assert.equal(at({ gap: 6, delta: -6, up: true, same: false }), false);
  assert.equal(at({ gap: 500, delta: -500, up: true }), false);
});

test("something else that is the reader's (find in page) lets go: nothing changed size", () => {
  assert.equal(at({ gap: 900, delta: -900 }), false);
});

test("a reader who left follows again at the end, or scrolling down to near it, never by standing near it", () => {
  assert.equal(at({ pinned: false, gap: 1 }), true);
  assert.equal(at({ pinned: false, gap: 60, delta: 40 }), true);
  assert.equal(at({ pinned: false, gap: 60, delta: 0 }), false);
  assert.equal(at({ pinned: false, gap: 60, delta: -5, up: true }), false);
  assert.equal(at({ pinned: false, gap: 400, delta: 40 }), false);
});

// rig is a box as a browser has it: it never stands past its end, and says
// when it moved or changed size.
function rig() {
  const on = {}, win = {};
  let top = 0, resized = null, clock = 1000;
  const box = {
    scrollHeight: 1000, clientHeight: 400,
    get scrollTop() { return top; },
    set scrollTop(v) { top = Math.max(0, Math.min(v, box.scrollHeight - box.clientHeight)); },
    addEventListener: (type, fn) => { on[type] = fn; },
  };
  global.ResizeObserver = function (fn) { resized = fn; this.observe = () => {}; };
  global.addEventListener = (type, fn) => { win[type] = fn; };
  const f = F.create({ box, contents: [{}, {}], now: () => clock });
  f.wire();
  f.pin();
  return { box, on, win, f, resize: () => resized(), later: (ms) => { clock += ms; }, gap: () => box.scrollHeight - box.scrollTop - box.clientHeight };
}
const done = () => { delete global.ResizeObserver; delete global.addEventListener; };

test("every change of size puts a following page back at its end; one the reader left stays", (t) => {
  t.after(done);
  const r = rig();
  r.box.scrollHeight = 1600;
  r.resize();
  assert.equal(r.gap(), 0);
  r.box.clientHeight = 355; // the tray opened over the message box
  r.resize();
  assert.equal(r.gap(), 0);
  r.on.wheel({ deltaY: -30 });
  r.box.scrollTop -= 30;
  r.on.scroll();
  assert.equal(r.f.pinned(), false);
  const stood = r.box.scrollTop;
  r.box.scrollHeight = 2000;
  r.resize();
  assert.equal(r.box.scrollTop, stood);
});

test("a scroll event with no reader behind it and a new height goes back to the end", (t) => {
  t.after(done);
  const r = rig();
  r.box.scrollHeight = 1700;
  r.box.scrollTop = 300;
  r.on.scroll();
  assert.equal(r.f.pinned(), true);
  assert.equal(r.gap(), 0);
});

test("an old wheel turn, a wheel down and a key typed in a field are not the reader going up", (t) => {
  t.after(done);
  const r = rig();
  const jump = () => { r.box.scrollHeight += 300; r.box.scrollTop -= 200; r.on.scroll(); return r.f.pinned(); };
  r.on.wheel({ deltaY: -30 });
  r.later(1000);
  assert.equal(jump(), true);
  r.on.wheel({ deltaY: 30 });
  assert.equal(jump(), true);
  r.win.keydown({ key: "ArrowUp", target: { tagName: "TEXTAREA" } });
  assert.equal(jump(), true);
  r.win.keydown({ key: "PageUp", target: { tagName: "BODY" } });
  assert.equal(jump(), false);
});

test("a finger going down the screen and the scroll bar held are the reader going up", (t) => {
  t.after(done);
  const r = rig();
  r.on.touchstart({ touches: [{ clientY: 100 }] });
  r.on.touchmove({ touches: [{ clientY: 130 }] });
  r.box.scrollTop -= 30;
  r.on.scroll();
  assert.equal(r.f.pinned(), false);
  r.later(1000);
  r.f.pin();
  r.on.pointerdown({ target: r.box, pointerType: "mouse" });
  r.box.scrollHeight = 1300;
  r.box.scrollTop -= 100;
  r.on.scroll();
  assert.equal(r.f.pinned(), false);
  r.win.pointerup();
});

test("a box that is not on screen says nothing about the reader", (t) => {
  t.after(done);
  const r = rig();
  Object.assign(r.box, { scrollHeight: 0, clientHeight: 0 });
  r.box.scrollTop = 0;
  r.on.scroll();
  Object.assign(r.box, { scrollHeight: 1000, clientHeight: 400 });
  r.resize();
  assert.equal(r.gap(), 0, "and comes back at its end");
});
