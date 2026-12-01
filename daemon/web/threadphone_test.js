// Rules and wiring of threadphone.js: which screen a phone shows, when going
// to a view leaves a history entry, and that the sheet's elements go back
// where they were when the screen is wide again.
// Run: node --test daemon/web/threadphone_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const P = require("./threadphone.js");

test("a view is anything picked; nothing picked is the list", () => {
  assert.strictEqual(P.screen(true), "view");
  assert.strictEqual(P.screen(false), "list");
});

test("only a list → view move with no entry of its own pushes one", () => {
  assert.strictEqual(P.needsEntry("list", "view", null), true, "the task queue: no address of its own");
  assert.strictEqual(P.needsEntry("list", "view", { view: 1 }), false, "a conversation pushed its address already");
  assert.strictEqual(P.needsEntry("view", "view", null), false);
  assert.strictEqual(P.needsEntry("view", "list", null), false);
  assert.deepStrictEqual(P.entry(true, null), { view: 1 }, "a view over the list");
  assert.deepStrictEqual(P.entry(true, { view: 1 }), { view: 2 }, "a helper opened from a lead's conversation");
  assert.strictEqual(P.entry(false, { view: 2 }), null);
});

// A small DOM: elements by id, a parent and an ordered list of children.
function fakeDoc(ids) {
  const byId = new Map();
  const make = (id) => {
    const el = {
      id, children: [], parentNode: null, open: false, handlers: {},
      classes: new Set(["hidden"]),
      classList: { add: (c) => el.classes.add(c), remove: (c) => el.classes.delete(c), toggle: (c, on) => (on ? el.classes.add(c) : el.classes.delete(c)), contains: (c) => el.classes.has(c) },
      get nextSibling() { const s = el.parentNode ? el.parentNode.children : []; return s[s.indexOf(el) + 1] || null; },
      insertBefore(node, before) {
        if (node.parentNode) node.parentNode.children.splice(node.parentNode.children.indexOf(node), 1);
        node.parentNode = el;
        const i = before ? el.children.indexOf(before) : -1;
        if (i < 0) el.children.push(node); else el.children.splice(i, 0, node);
      },
      appendChild(node) { el.insertBefore(node, null); },
      addEventListener(type, fn) { el.handlers[type] = fn; },
    };
    byId.set(id, el);
    return el;
  };
  ids.forEach(make);
  const head = byId.get("head");
  head.appendChild(byId.get("restart-later")); // in the title row, really; the order is what is kept
  ["settings-pill", "gauge", "past", "new-thread", "notes", "more", "info"].forEach((id) => head.appendChild(byId.get(id)));
  byId.get("page").appendChild(head);
  byId.get("page").appendChild(byId.get("detail"));
  return { getElementById: (id) => byId.get(id) || null, addEventListener() {} };
}

const IDS = ["page", "head", "restart-later", "settings-pill", "gauge", "past", "new-thread", "notes", "more", "info", "detail",
  "info-layer", "info-scrim", "info-close", "info-grab", "sheet-picks", "sheet-acts", "sheet-gauge", "sheet-detail"];

function phone(opts = {}) {
  const doc = fakeDoc(IDS);
  const media = { matches: opts.wide ? false : true, listeners: [], addEventListener(_t, fn) { this.listeners.push(fn); } };
  const book = { pushed: [], replaced: [], back: 0, toList: 0 };
  const history = {
    state: opts.state || null,
    pushState(s, _t, url) { this.state = s; book.pushed.push(url); },
    replaceState(s, _t, url) { this.state = s; book.replaced.push(url); },
    go(n) { book.back = n; },
  };
  let open = !!opts.open;
  const ui = P.create({ doc, media, history, location: { href: "/threads.html?s=a" }, swipe: null, viewOpen: () => open, toList: () => { book.toList++; } });
  return { ui, doc, media, history, book, setOpen: (v) => { open = v; } };
}

test("the header's extras move into the sheet on a phone, and back in their order when wide", () => {
  const t = phone();
  const $ = (id) => t.doc.getElementById(id);
  assert.deepStrictEqual($("sheet-acts").children.map((c) => c.id), ["restart-later", "past", "new-thread", "notes", "more"]);
  assert.deepStrictEqual($("head").children.map((c) => c.id), ["info"]);
  assert.strictEqual($("detail").parentNode, $("sheet-detail"));
  t.media.matches = false;
  t.media.listeners.forEach((fn) => fn());
  assert.deepStrictEqual($("head").children.map((c) => c.id), ["restart-later", "settings-pill", "gauge", "past", "new-thread", "notes", "more", "info"]);
  assert.deepStrictEqual($("page").children.map((c) => c.id), ["head", "detail"]);
  assert.strictEqual($("more").open, false, "⋯ is a closed menu again");
});

test("a wide screen moves nothing", () => {
  const t = phone({ wide: true });
  assert.strictEqual(t.doc.getElementById("head").children.length, 8);
  t.ui.openSheet();
  assert.strictEqual(t.ui.sheetOpen(), false, "ⓘ has no sheet there");
});

test("going to a view with no address of its own pushes one entry, once", () => {
  const t = phone();
  t.ui.sync("k");
  assert.strictEqual(t.doc.getElementById("page").classList.contains("phone-view"), false);
  t.setOpen(true);
  t.ui.sync("k");
  t.ui.sync("k");
  assert.strictEqual(t.book.pushed.length, 1);
  assert.strictEqual(t.doc.getElementById("page").classList.contains("phone-view"), true);
  t.ui.back();
  assert.strictEqual(t.book.back, -1, "back is the browser's Back while the list is under it");
  t.history.state = { view: 3 };
  t.ui.back();
  assert.strictEqual(t.book.back, -3, "three views deep, all the way to the list");
});

test("a page opened at a view shows it at once", () => {
  const t = phone({ open: true });
  assert.strictEqual(t.doc.getElementById("page").classList.contains("phone-view"), true);
  t.ui.sync("k");
  assert.strictEqual(t.book.pushed.length, 0, "land, not sync, gives it the list under it");
});

test("back with no list entry under the view goes to the list itself", () => {
  const t = phone({ open: true, state: null });
  t.ui.sync("k");
  t.history.state = null; // say the page was wide when it was opened
  t.ui.back();
  assert.strictEqual(t.book.toList, 1);
  assert.strictEqual(t.book.back, 0);
});

test("an address opened straight at a view gets the list under it", () => {
  const t = phone({ open: true });
  t.ui.land("/threads.html");
  assert.deepStrictEqual(t.book.replaced, ["/threads.html"]);
  assert.deepStrictEqual(t.book.pushed, ["/threads.html?s=a"]);
  assert.deepStrictEqual(t.history.state, { view: 1 });
  t.ui.land("/threads.html");
  assert.strictEqual(t.book.pushed.length, 1, "a reload of it adds nothing");
  const list = phone({ open: false });
  list.ui.land("/threads.html");
  assert.strictEqual(list.book.replaced.length, 0, "the list needs nothing under it");
});

test("the sheet opens with ⋯ laid out, and closes on the scrim, ✕, a drag down, an action, or another pick", () => {
  const t = phone({ open: true });
  const $ = (id) => t.doc.getElementById(id);
  t.ui.sync("a");
  const opened = () => { $("info").onclick(); assert.strictEqual(t.ui.sheetOpen(), true); assert.strictEqual($("more").open, true); };
  opened(); $("info-scrim").onclick(); assert.strictEqual(t.ui.sheetOpen(), false);
  opened(); $("info-close").onclick(); assert.strictEqual(t.ui.sheetOpen(), false);
  opened();
  $("info-grab").handlers.touchstart({ touches: [{ clientY: 100 }] });
  $("info-grab").handlers.touchend({ changedTouches: [{ clientY: 100 + P.DOWN_PX }] });
  assert.strictEqual(t.ui.sheetOpen(), false);
  opened();
  $("sheet-acts").handlers.click({ target: { closest: () => ({}) } });
  assert.strictEqual(t.ui.sheetOpen(), false);
  opened();
  t.ui.sync("a");
  assert.strictEqual(t.ui.sheetOpen(), true, "a redraw of the same view keeps it");
  t.ui.sync("b");
  assert.strictEqual(t.ui.sheetOpen(), false);
  assert.strictEqual($("info-layer").classList.contains("hidden"), true);
});
