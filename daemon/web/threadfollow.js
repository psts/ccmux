// threadfollow.js: the conversation follows its newest words until the
// reader scrolls up.
//
// Whether it follows is the reader's choice, so it is taken from what the
// reader does, never from where the box happens to stand. It used to be
// "within 80 px of the end at the last scroll event", and a scroll event
// also comes when only the layout moved: a block off screen measured anew
// (content-visibility), the task tray opening over the message box, a late
// picture. One such event more than 80 px from the end, and the page stopped
// following with nobody having touched it (seen live 2026-12-16, at the
// first words after a prompt).
//
// Every change of size, of the box or of what is in it, puts a following
// page back at the end before the frame is painted.
//
// decide is plain (threadfollow_test.js); create wires it to the box.
(function (root) {
  "use strict";

  const NEAR = 80; // a reader who scrolls down to this close to the end follows again
  const AT_END = 2; // rounding
  const INTENT_MS = 600; // how long a wheel turn or a key may go on moving the box

  // decide is whether the page follows after a scroll event:
  //   pinned  it did before
  //   gap     how far the end is below what is on screen
  //   delta   how far the box moved since the last event (down is more)
  //   up      the reader is scrolling up (a wheel, a finger, a key, the bar)
  //   same    the box and its content have the size they had at the end
  // With nothing seen of the reader and the same sizes, something else that
  // is theirs moved it (find in page, a screen reader): that lets go too.
  function decide({ pinned, gap, delta, up, same }) {
    if (gap <= AT_END) return true;
    if (up && delta < 0) return false;
    if (pinned) return gap <= NEAR || !same;
    return delta > 0 && gap <= NEAR;
  }

  const upKeys = new Set(["ArrowUp", "PageUp", "Home"]);
  const typing = (el) => !!el && /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName || "");

  // create follows in box, whose content is in the elements contents.
  function create({ box, contents, now = Date.now }) {
    let pinned = true;
    let last = 0; // where the box stood at the last event
    let size = ""; // the sizes when it was last at its end
    let upUntil = 0, dragging = false, fingerY = null;

    const gapNow = () => box.scrollHeight - box.scrollTop - box.clientHeight;
    const sizes = () => box.scrollHeight + "/" + box.clientHeight;
    const goesUp = () => { upUntil = now() + INTENT_MS; };

    // mark takes where the box stands as known: the page moved it itself.
    const mark = () => { last = box.scrollTop; };

    // pin goes to the end and follows from here.
    function pin() {
      pinned = true;
      if (Math.abs(gapNow()) >= 1) box.scrollTop = box.scrollHeight;
      size = sizes();
      mark();
    }

    function heard() {
      if (!box.clientHeight) return; // not on screen (the queue is open over it)
      const gap = gapNow();
      const was = pinned;
      pinned = decide({ pinned, gap, delta: box.scrollTop - last, up: dragging || now() < upUntil, same: sizes() === size });
      mark();
      if (pinned && gap <= AT_END) size = sizes();
      else if (was && pinned) pin(); // only the layout moved
    }

    const hold = () => { if (pinned && box.clientHeight) pin(); };

    function wire() {
      box.addEventListener("scroll", heard);
      box.addEventListener("load", hold, true); // a picture's load does not bubble: heard on the way down
      box.addEventListener("wheel", (e) => { if (e.deltaY < 0) goesUp(); }, { passive: true });
      box.addEventListener("touchstart", (e) => { fingerY = e.touches[0].clientY; }, { passive: true });
      box.addEventListener("touchmove", (e) => {
        const y = e.touches[0].clientY;
        if (fingerY !== null && y > fingerY) goesUp();
        fingerY = y;
      }, { passive: true });
      // The scroll bar belongs to the box itself, a block to its content.
      box.addEventListener("pointerdown", (e) => { dragging = e.target === box && e.pointerType === "mouse"; });
      for (const type of ["pointerup", "pointercancel", "blur"]) root.addEventListener(type, () => { dragging = false; });
      root.addEventListener("keydown", (e) => { if (upKeys.has(e.key) && !typing(e.target)) goesUp(); });
      if (typeof root.ResizeObserver !== "function") return;
      const seen = new root.ResizeObserver(hold);
      for (const el of [box, ...contents]) seen.observe(el);
    }

    return { wire, pin, mark, pinned: () => pinned, release: () => { pinned = false; } };
  }

  const api = { decide, create };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadFollow = api;
})(typeof window !== "undefined" ? window : globalThis);
