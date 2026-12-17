// threadphone.js: the thread page on a phone (threads.css, max-width 900px)
// is two screens, like a messages app. The list (#side) is one; the view on
// screen (a conversation, the task queue, a to-do list: #main) slides in over
// it, with "‹ Threads" to go back. The header's pickers, actions, gauge and
// the Git/Helpers/Steps panel move into a bottom sheet the ⓘ button opens:
// the same elements, moved and moved back, so every id and handler the page
// has stays where the page's code looks for it.
//
// Going from the list to a view always leaves a history entry under it, so
// the phone's own Back returns to the list rather than leaving the page.
(function (root) {
  "use strict";

  // What moves into the sheet on a phone, by the sheet's part it goes to.
  const PARTS = [
    ["sheet-picks", ["settings-pill"]],
    // "Restart" to apply a model change put off with Later: in the bar it
    // would leave the title no room beside Stop.
    ["sheet-acts", ["restart-later", "past", "new-thread", "notes", "more"]],
    ["sheet-gauge", ["gauge"]],
    ["sheet-detail", ["detail"]],
  ];
  const DOWN_PX = 60; // a drag on the sheet's grip this far down closes it

  // screen is which of the two a phone shows.
  const screen = (viewOpen) => (viewOpen ? "view" : "list");

  // needsEntry says the list → view move has no history entry of its own
  // yet: opening a conversation pushes one (marked {view: 1}), opening the
  // task queue or a to-do list changes no address and pushes none.
  const needsEntry = (was, now, state) => was === "list" && now === "view" && !(state && state.view);

  // entry is the history state a pushed address carries, given the state
  // of the entry it goes on top of: a view's says how many views deep it
  // is above the list, so "‹ Threads" goes all the way back to it (a
  // helper's conversation opened from a lead's is two deep).
  const entry = (isView, below) => (isView ? { view: ((below && below.view) || 0) + 1 } : null);

  // mover moves PARTS' elements into the sheet and back where they were.
  function mover(doc) {
    let moved = []; // [{node, parent, next}], in the order they were moved
    const $ = (id) => doc.getElementById(id);
    function intoSheet() {
      if (moved.length) return;
      for (const [part, ids] of PARTS) {
        for (const id of ids) {
          const node = $(id);
          if (!node || !$(part)) continue;
          moved.push({ node, parent: node.parentNode, next: node.nextSibling });
          $(part).appendChild(node);
        }
      }
    }
    function back() {
      for (const m of moved.reverse()) {
        const next = m.next && m.next.parentNode === m.parent ? m.next : null;
        m.parent.insertBefore(m.node, next);
      }
      moved = [];
    }
    return { intoSheet, back, inSheet: () => moved.length > 0 };
  }

  // create wires the page. d: {doc, media (a MediaQueryList or null),
  // history, viewOpen(), toList(), over() (closes what lies over the view, true
  // when something did), swipe (drawerswipe.js or null)}.
  function create(d) {
    const $ = (id) => d.doc.getElementById(id);
    const st = { screen: screen(d.viewOpen()), key: null, sheet: false };
    const parts = mover(d.doc);
    const phone = () => !!(d.media && d.media.matches);

    function sync(key) {
      const now = screen(d.viewOpen());
      if (phone() && needsEntry(st.screen, now, d.history.state)) d.history.pushState(entry(true, d.history.state), "");
      st.screen = now;
      $("page").classList.toggle("phone-view", now === "view");
      if (key !== st.key) { st.key = key; closeSheet(); }
    }

    // land gives an address opened straight at a view (a link, a
    // notification) the list beneath it, so Back stays on the page.
    function land(listHref) {
      const h = d.history;
      if (!phone() || !d.viewOpen() || (h.state && h.state.view) || !h.replaceState) return;
      const here = d.location.href;
      h.replaceState(null, "", listHref);
      h.pushState(entry(true, null), "", here);
    }

    function back() {
      closeSheet();
      if (d.over && d.over()) return;
      const depth = (d.history.state && d.history.state.view) || 0;
      if (depth && d.history.go) d.history.go(-depth);
      else d.toList();
    }

    function openSheet() {
      if (!phone()) return;
      if ($("more")) $("more").open = true; // its entries are a list in the sheet
      $("info-layer").classList.remove("hidden");
      st.sheet = true;
    }
    function closeSheet() {
      if (!st.sheet) return;
      $("info-layer").classList.add("hidden");
      st.sheet = false;
    }

    function arrange() {
      if (phone()) parts.intoSheet();
      else { closeSheet(); parts.back(); if ($("more")) $("more").open = false; }
    }

    wire(d, $, { openSheet, closeSheet, back, phone, st });
    arrange();
    $("page").classList.toggle("phone-view", st.screen === "view"); // a link opened at a view shows it from the start
    if (d.media && d.media.addEventListener) d.media.addEventListener("change", arrange);
    return { sync, land, back, openSheet, closeSheet, arrange, entry: (isView) => entry(isView, d.history.state), sheetOpen: () => st.sheet, inSheet: parts.inSheet };
  }

  // wire hangs the buttons, the sheet's closers and the swipes on the page.
  function wire(d, $, p) {
    $("info").onclick = p.openSheet;
    $("info-close").onclick = p.closeSheet;
    $("info-scrim").onclick = p.closeSheet;
    // An action in the sheet runs and the sheet goes: what it opens (a
    // pop-up, a new thread, a question) is then in plain sight.
    $("sheet-acts").addEventListener("click", (e) => { if (e.target && e.target.closest && e.target.closest("button")) p.closeSheet(); });
    grip($("info-grab"), p.closeSheet);
    if (!d.swipe) return;
    // In a view a swipe in from the left edge goes back to the list; with
    // the sheet open, a swipe to the left closes it.
    d.swipe.attach(d.doc, {
      isMobile: p.phone,
      isOpen: () => p.st.screen === "list" || p.st.sheet,
      open: p.back,
      close: p.closeSheet,
    });
  }

  // grip closes the sheet when it is dragged down by its top.
  function grip(el, close) {
    let y = null;
    el.addEventListener("touchstart", (e) => { y = e.touches.length === 1 ? e.touches[0].clientY : null; }, { passive: true });
    el.addEventListener("touchend", (e) => {
      if (y !== null && e.changedTouches[0].clientY - y >= DOWN_PX) close();
      y = null;
    }, { passive: true });
  }

  const api = { create, screen, needsEntry, entry, PARTS, DOWN_PX };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadPhone = api;
})(typeof window !== "undefined" ? window : this);
