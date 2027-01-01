// Rules and wiring of drawerswipe.js: which swipes open or close the session
// drawer on a phone, and that an edge swipe never reaches what is under it.
// Run: node --test daemon/web/drawerswipe_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const D = require("./drawerswipe.js");

test("a swipe in from the left edge opens; one to the left closes", () => {
  assert.strictEqual(D.gesture({ x: 5, y: 300 }, { x: 120, y: 310 }, false), "open");
  assert.strictEqual(D.gesture({ x: 200, y: 300 }, { x: 60, y: 305 }, true), "close");
});

test("everything else leaves the drawer alone", () => {
  assert.strictEqual(D.gesture({ x: 80, y: 300 }, { x: 250, y: 300 }, false), ""); // not from the edge
  assert.strictEqual(D.gesture({ x: 5, y: 300 }, { x: 40, y: 300 }, false), ""); // too short
  assert.strictEqual(D.gesture({ x: 5, y: 100 }, { x: 70, y: 400 }, false), ""); // mostly down: a scroll
  assert.strictEqual(D.gesture({ x: 120, y: 300 }, { x: 5, y: 300 }, false), ""); // left while closed
  assert.strictEqual(D.gesture({ x: 60, y: 300 }, { x: 200, y: 300 }, true), ""); // right while open
});

// A document stand-in: capture listeners on it, then the page's own listener,
// in that order, stopping where a listener called stopPropagation.
function fakeDoc() {
  const doc = { handlers: {}, addEventListener(type, fn) { (this.handlers[type] ||= []).push(fn); } };
  doc.fire = (type, x, y, under) => {
    let stopped = false;
    const point = { clientX: x, clientY: y };
    const e = { touches: type === "touchend" ? [] : [point], changedTouches: [point], stopPropagation() { stopped = true; } };
    for (const fn of doc.handlers[type] || []) fn(e);
    if (!stopped && under) under(type);
  };
  return doc;
}

test("an edge swipe opens the drawer and never reaches what is under it", () => {
  const doc = fakeDoc();
  let open = false;
  const seen = [];
  D.attach(doc, { isMobile: () => true, isOpen: () => open, open: () => { open = true; }, close: () => { open = false; } });
  const under = (type) => seen.push(type);
  doc.fire("touchstart", 4, 300, under);
  doc.fire("touchmove", 60, 302, under);
  doc.fire("touchend", 130, 305, under);
  assert.strictEqual(open, true);
  assert.deepStrictEqual(seen, []);
  // A swipe left over the open drawer closes it. (The drawer covers the
  // page while open, so on a phone this touch never lands on it.)
  doc.fire("touchstart", 200, 300, under);
  doc.fire("touchend", 40, 300, under);
  assert.strictEqual(open, false);
});

test("a touch away from the edge is the page's, and a desktop has no drawer swipe", () => {
  const doc = fakeDoc();
  let opened = 0;
  let mobile = true;
  const seen = [];
  D.attach(doc, { isMobile: () => mobile, isOpen: () => false, open: () => { opened++; }, close() {} });
  const under = (type) => seen.push(type);
  doc.fire("touchstart", 150, 300, under);
  doc.fire("touchmove", 150, 200, under);
  doc.fire("touchend", 150, 150, under);
  assert.deepStrictEqual(seen, ["touchstart", "touchmove", "touchend"]);
  mobile = false;
  doc.fire("touchstart", 4, 300, under);
  doc.fire("touchend", 200, 300, under);
  assert.strictEqual(opened, 0);
});
