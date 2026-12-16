// threadkeysvalue.js: Copy and Show on a key's row. A value is here only
// while it is on screen, or while a copy the browser refused waits for a
// second press; forget drops it, and its screen calls that when the dialog
// closes, the list changes, the page goes out of sight or the unlock ends.
(() => {
  "use strict";
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const SHOWN_FOR = 30000;

  // create: d.passkeys is the touch and the route (threadpasskeysctl.js),
  // d.redraw draws the screen again, d.done and d.fail say how it went.
  function create(d) {
    const Clip = window.ccmuxThreadClipboard;
    let has = null; // {id, value, shown}: the one value here
    let turn = 0; // what was asked for before the last forget is not shown

    // forget drops the value, and says whether there was one.
    function forget() {
      const had = !!has;
      has = null;
      turn++;
      return had;
    }
    const hidden = () => document.visibilityState === "hidden";

    // keep holds on to a value, unless the screen was told to forget or went
    // out of sight while the value was on its way.
    function keep(mine, next) {
      if (mine !== turn || hidden()) return false;
      has = next;
      return true;
    }

    function copy(r) {
      forget();
      d.redraw();
      return d.passkeys.withTouch({
        what: `copy ${r.name}`, fail: d.fail,
        go: async (ready) => {
          const mine = turn;
          const got = await Clip.press(ready.then(() => d.passkeys.reveal(r.id, "copy")));
          if (got.copied) d.done(`${r.name} is copied.`);
          else if (keep(mine, { id: r.id, value: got.text, shown: false })) d.redraw();
          else d.fail(`${r.name} was not copied. Press Copy again.`);
        },
      });
    }

    // again copies the value that is here, in a press that waits for nothing.
    async function again(r) {
      if (!has) return;
      const copied = await Clip.now(has.value);
      if (copied) forget();
      if (copied) d.done(`${r.name} is copied.`);
      else d.fail("The browser still refuses to copy. Use Show, and copy it by hand.");
    }

    function show(r) {
      const open = has && has.shown && has.id === r.id;
      forget();
      d.redraw();
      if (open) return undefined;
      return d.passkeys.withTouch({
        what: `show ${r.name}`, fail: d.fail,
        go: async (ready) => {
          const mine = turn;
          await ready;
          const value = await d.passkeys.reveal(r.id, "show");
          if (!keep(mine, { id: r.id, value, shown: true })) return;
          d.done("");
          setTimeout(() => { if (mine === turn) { forget(); d.redraw(); } }, SHOWN_FOR);
        },
      });
    }

    function button(label, r, onclick) {
      const b = el("button", "plain small", label);
      b.type = "button";
      b.onclick = onclick;
      b.setAttribute("aria-label", `${label} ${r.name}`);
      return b;
    }

    // buttons are a row's, none where Copy and Show cannot be used.
    function buttons(r) {
      if (!d.passkeys.can()) return [];
      const open = has && has.shown && has.id === r.id;
      return [button("Copy", r, () => copy(r)), button(open ? "Hide" : "Show", r, () => show(r))];
    }

    // box is the value under its row, or the second press a copy needs.
    function box(r) {
      if (!has || has.id !== r.id) return null;
      if (has.shown) return add(el("div", "key-shown"), el("code", "", has.value), el("span", "", "Hides by itself after 30 seconds."));
      const b = button("Copy now", r, () => again(r));
      b.className = "primary small";
      return add(el("div", "key-shown"), el("span", "", "Not copied yet: the browser wants one more press."), b);
    }

    return { buttons, box, forget };
  }

  window.ccmuxThreadKeysValue = { create };
})();
