// ccmux push client: registers the service worker (makes the lens installable),
// is the Settings window's Notifications tab (the opt-in), and handles the
// deep-link when a notification is tapped. Kept separate from app.js — the
// terminal works with or without notifications. Both pages load it: the
// thread page gets the tab and the worker, but takes no deep-link here (it
// has no terminal to attach; threads.js follows a tap itself). Loads after
// settingsmodal.js, which gives it its tab, and identity.js.
"use strict";

(function () {
  const swSupported = "serviceWorker" in navigator;
  const pushSupported = swSupported && "PushManager" in window && "Notification" in window;
  const NAV_CACHE = "ccmux-nav";
  const PENDING_NAV = "/__ccmux_pending_nav";
  let reg = null;

  window.ccmuxSettings.addTab({
    page: "notifications", label: "Notifications", opened: tabOpened,
    html:
      `<p id="whoami" class="hint"></p>` +
      `<p id="notif-status" class="status"></p>` +
      `<p id="ios-hint" class="hint hidden"></p>` +
      `<div class="sheet-actions">` +
      `<button id="notif-enable" class="primary hidden">Enable notifications</button>` +
      `<button id="notif-disable" class="hidden">Turn off</button>` +
      `</div>`,
  });
  document.getElementById("notif-enable").onclick = enableNotifications;
  document.getElementById("notif-disable").onclick = disableNotifications;

  // app.js resolves who this lens is before anything sends a presence name;
  // a deep-link attach from here (navToURL) must wait for the same answer or
  // it opens the socket under a prompted name while the firehose carries the
  // vouched one. Only the attach waits: the service worker registration and
  // the settings sheet need no identity, and holding them behind a slow
  // daemon left the gear button dead for the whole timeout. Older app.js
  // exports no promise: nothing to wait for.
  function identityReady() {
    return (window.ccmux && window.ccmux.identityReady) || Promise.resolve();
  }

  async function boot() {
    if (swSupported) {
      try {
        reg = await navigator.serviceWorker.register("/sw.js");
      } catch (e) {
        console.warn("[ccmux] service worker registration failed", e);
      }
      if (window.ccmux) takeTaps();
      else dropOwnTap();
    }
  }

  // takeTaps has this page follow notification taps. Only a page that can
  // attach a workspace does (the lens, which sets window.ccmux): on any
  // other page the tap would be read, cleared from the stash and then
  // dropped, so the lens it was meant for never saw it.
  function takeTaps() {
    navigator.serviceWorker.addEventListener("message", onSWMessage);
    // Frozen/backgrounded PWAs (iOS) can drop the postMessage above, so also
    // pull any deep-link the SW stashed — on load and each time we're shown.
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "visible") consumePendingNav();
    });
    consumePendingNav();
  }

  // dropOwnTap: the worker stashes every tap, and a tap for the thread page
  // ends with that page loading. Left in the stash, it would move the next
  // lens window that is looked at. A tap for the lens is left for the lens.
  async function dropOwnTap() {
    if (!window.caches) return;
    try {
      const stashed = await (await caches.open(NAV_CACHE)).match(PENDING_NAV);
      if (stashed && !(await stashed.text()).startsWith("/?")) await clearPendingNav();
    } catch (e) {
      console.warn("ccmux: could not read the stashed notification tap:", e);
    }
  }

  // Attach to the workspace named by a deep-link URL (/?ws=<id>), or go to
  // the page it names when that is another one (a session on the thread page).
  async function navToURL(url) {
    if (!url) return;
    const to = new URL(url, location.origin);
    if (to.pathname !== "/") { location.href = to.pathname + to.search; return; }
    const ws = to.searchParams.get("ws");
    if (!ws || !window.ccmux) return;
    await identityReady();
    window.ccmux.attach(ws, null);
  }

  // Notification tap → the SW asks an open window to deep-link (fast path).
  function onSWMessage(ev) {
    const m = ev.data || {};
    if (m.type === "ccmux-navigate") {
      // This window took the tap, so the stash for a missed message is spent:
      // left in place, the next window to become visible would take it too.
      clearPendingNav();
      navToURL(m.url);
    }
  }

  async function clearPendingNav() {
    try {
      await (await caches.open(NAV_CACHE)).delete(PENDING_NAV);
    } catch (e) {
      console.warn("ccmux: could not clear the stashed notification tap:", e);
    }
  }

  // Read + clear a deep-link the SW stashed for a client that may have dropped
  // the postMessage. Idempotent: the entry is deleted once consumed. The stash
  // is a plain URL (/?w=&ws=&t=), so a page from before per-window pages still
  // reads its ws; route.js's takesNav drops one nobody took in time.
  async function consumePendingNav() {
    try {
      const cache = await caches.open(NAV_CACHE);
      const resp = await cache.match(PENDING_NAV);
      if (!resp) return;
      const url = await resp.text();
      const verdict = window.ccmuxRoute ? window.ccmuxRoute.takesNav(url, Date.now()) : "take";
      await cache.delete(PENDING_NAV);
      if (verdict === "take") navToURL(url);
      else console.info("ccmux: dropped a notification tap nobody took within a minute:", url);
    } catch (_) {}
  }

  // --- the Notifications tab ---

  // Each time Settings opens: who the daemon takes this page for (the line
  // is drawn here because the tab is made after identity may have answered,
  // and the thread page asks only now), and where this device stands.
  function tabOpened() {
    askIdentityOnce().then(renderWhoAmI);
    refreshState();
  }

  const isStandalone = () =>
    window.matchMedia("(display-mode: standalone)").matches || window.navigator.standalone === true;
  const isIOS = () => /iphone|ipad|ipod/i.test(navigator.userAgent);

  async function refreshState() {
    const status = document.getElementById("notif-status");
    const iosHint = document.getElementById("ios-hint");
    const enable = document.getElementById("notif-enable");
    const disable = document.getElementById("notif-disable");
    enable.classList.add("hidden");
    disable.classList.add("hidden");
    iosHint.classList.add("hidden");

    if (!pushSupported) {
      status.textContent = "Push notifications aren't supported in this browser.";
      return;
    }
    // iOS only delivers push to a Home-Screen install (a standalone PWA).
    if (isIOS() && !isStandalone()) {
      status.textContent = "Add ccmux to your Home Screen to turn on notifications.";
      iosHint.textContent = "Tap the Share button, choose “Add to Home Screen”, then open ccmux from the new icon and come back here.";
      iosHint.classList.remove("hidden");
      return;
    }
    if (Notification.permission === "denied") {
      status.textContent = "Notifications are blocked. Re-enable them for this site in your browser settings.";
      return;
    }
    const sub = reg && (await reg.pushManager.getSubscription());
    if (sub) {
      status.textContent = "Notifications are on for this device.";
      disable.classList.remove("hidden");
    } else {
      status.textContent = "Get a push when a session needs you — even with ccmux closed.";
      enable.classList.remove("hidden");
    }
  }

  // The name a subscription is filed under when the daemon cannot vouch for
  // the caller: the same one on both pages (identity.js), asked for once if
  // nothing is stored, never a silent "anon".
  async function user() {
    await askIdentityOnce();
    return getUser();
  }

  async function enableNotifications() {
    try {
      if (!reg) reg = await navigator.serviceWorker.ready;
      const perm = await Notification.requestPermission();
      if (perm !== "granted") return refreshState();

      const { key } = await (await fetch("/v1/push/vapid")).json();
      const sub = await reg.pushManager.subscribe({
        userVisibleOnly: true,
        applicationServerKey: urlB64ToUint8Array(key),
      });
      const r = await fetch("/v1/push/subscriptions?user=" + encodeURIComponent(await user()), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(sub.toJSON()),
      });
      if (!r.ok) console.warn("[ccmux] subscription POST failed", r.status);
    } catch (e) {
      console.warn("[ccmux] enabling notifications failed", e);
    }
    refreshState();
  }

  async function disableNotifications() {
    try {
      const sub = reg && (await reg.pushManager.getSubscription());
      if (sub) {
        await fetch("/v1/push/subscriptions", {
          method: "DELETE",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ endpoint: sub.endpoint }),
        });
        await sub.unsubscribe();
      }
    } catch (e) {
      console.warn("[ccmux] disabling notifications failed", e);
    }
    refreshState();
  }

  // VAPID keys travel as base64url; PushManager wants a Uint8Array.
  function urlB64ToUint8Array(base64) {
    const pad = "=".repeat((4 - (base64.length % 4)) % 4);
    const b64 = (base64 + pad).replace(/-/g, "+").replace(/_/g, "/");
    const raw = atob(b64);
    const arr = new Uint8Array(raw.length);
    for (let i = 0; i < raw.length; i++) arr[i] = raw.charCodeAt(i);
    return arr;
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", boot);
  else boot();
})();
