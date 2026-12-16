// threadclipboard.js: putting on the clipboard what is not here yet. A
// browser takes a copy only as part of a person's press, and Safari forgets
// the press while the page waits for the daemon. So the copy is started in
// the press and given a promise of the text; where that does not work the
// caller is told, with the text, and offers a button that copies at once.
// It never says "copied" of a copy the browser did not make.
(() => {
  "use strict";
  const root = typeof window !== "undefined" ? window : globalThis;
  const board = () => root.navigator && root.navigator.clipboard;

  // now copies text that is here, and says whether it was.
  async function now(text) {
    try { await board().writeText(text); return true; } catch { return false; }
  }

  // promised starts a copy with the text still on its way. false is a
  // browser that cannot, or would not.
  function promised(coming) {
    try {
      const blob = coming.then((t) => new root.Blob([t], { type: "text/plain" }));
      blob.catch(() => {}); // the caller hears it from coming
      const item = new root.ClipboardItem({ "text/plain": blob });
      return board().write([item]).then(() => true, () => false);
    } catch { return Promise.resolve(false); }
  }

  // press copies what coming gives. Call it in the press itself. It answers
  // {copied, text}, and fails only as coming does.
  async function press(coming) {
    const started = promised(coming);
    const text = await coming;
    return { copied: (await started) || (await now(text)), text };
  }

  const api = { now, press };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadClipboard = api;
})();
