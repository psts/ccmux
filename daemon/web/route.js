// route.js: the page's address, and what to do with a notification tap that
// waited. Plain functions, so route_test.js drives them without a browser.
(function (root) {
  "use strict";

  // A notification tap the service worker stashed for a page that may have
  // missed its message is good for this long; after that it is a tap nobody
  // took, and replaying it later would move the page somewhere unasked.
  const NAV_TTL_MS = 60000;

  const THREADS = "/"; // the page's path

  // threadHref is the address of what is on screen: /?s=<session> is one
  // session. A lead or a thread that is not made yet (it is made by its first
  // message) is ?ws=<workspace>&new=lead or &new=thread. A bare
  // ?ws=<workspace> is what an attention alert opens: "go to this repo", which
  // the page turns into a session or the Dashboard once it has read its
  // lists. It is never a draft. Saved links may hold a w= (the group, from
  // when each browser window showed one); it is not read.
  function threadHref(sel) {
    const p = new URLSearchParams();
    if (sel && sel.kind === "session" && sel.id) p.set("s", sel.id);
    if (sel && sel.kind === "dash" && sel.ws) { p.set("ws", sel.ws); p.set("tab", "dashboard"); }
    if (sel && sel.kind === "draft" && sel.ws) { p.set("ws", sel.ws); p.set("new", sel.as === "thread" ? "thread" : "lead"); }
    if (sel && sel.kind === "repo" && sel.ws) p.set("ws", sel.ws);
    const q = p.toString();
    return THREADS + (q ? "?" + q : "");
  }

  const DRAFTS = new Set(["lead", "thread"]);

  // parseThread reads that address back. Anything it does not hold is
  // {kind: "none"}: the page then shows its sidebar and waits for a pick.
  function parseThread(search) {
    const p = new URLSearchParams(search || "");
    if (p.get("s")) return { kind: "session", id: p.get("s") };
    if (p.get("ws") && p.get("tab") === "dashboard") return { kind: "dash", ws: p.get("ws") };
    if (p.get("ws") && DRAFTS.has(p.get("new"))) return { kind: "draft", ws: p.get("ws"), as: p.get("new") };
    if (p.get("ws")) return { kind: "repo", ws: p.get("ws") };
    return { kind: "none" };
  }

  // takesNav says what a page does with a stashed tap (a plain URL with t,
  // when it was tapped): "drop" a stale one, else "take" it. A page that
  // takes a tap by message clears the stash, so it is only read when that
  // message was missed (a page the phone had frozen).
  function takesNav(url, now) {
    const p = new URLSearchParams(String(url).split("?")[1] || "");
    const at = Number(p.get("t") || 0);
    return at && now - at > NAV_TTL_MS ? "drop" : "take";
  }

  const api = { threadHref, parseThread, takesNav, THREADS, NAV_TTL_MS };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxRoute = api;
})(typeof window !== "undefined" ? window : this);
