// push.js: registers the service worker (makes the page installable), is the
// Settings window's Notifications tab (the opt-in), and hands a tapped
// notification to the page (threads.js, window.ccmuxTap). Loads after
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

  async function boot() {
    if (swSupported) {
      try {
        reg = await navigator.serviceWorker.register("/sw.js");
      } catch (e) {
        console.warn("[ccmux] service worker registration failed", e);
      }
      takeTaps();
    }
  }

  // takeTaps has this page follow notification taps.
  function takeTaps() {
    navigator.serviceWorker.addEventListener("message", onSWMessage);
    // Frozen/backgrounded PWAs (iOS) can drop the postMessage above, so also
    // pull any deep-link the SW stashed — on load and each time we're shown.
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "visible") consumePendingNav();
    });
    consumePendingNav(true);
  }

  // takeTap follows a tap and then clears it from the stash, so it is taken
  // once. Only when the page has arrived: a page coming back into view may
  // reload onto a new build (update.js) in the middle, and the loaded page
  // then finds the tap still there. Following one tap twice is harmless.
  async function takeTap(url, atBoot) {
    try {
      await window.ccmuxTap(url, !!atBoot);
    } finally {
      await clearPendingNav();
    }
  }

  // Notification tap → the SW asks an open page to deep-link (fast path).
  function onSWMessage(ev) {
    const m = ev.data || {};
    if (m.type === "ccmux-navigate" && m.url) {
      // This page took the tap, so the stash for a missed message is spent:
      // left in place, the next page to become visible would take it too.
      takeTap(m.url);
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
  // the postMessage: the entry is deleted once consumed. route.js's takesNav
  // drops one nobody took in time.
  async function consumePendingNav(atBoot) {
    if (!window.caches) return;
    try {
      const cache = await caches.open(NAV_CACHE);
      const resp = await cache.match(PENDING_NAV);
      if (!resp) return;
      const url = await resp.text();
      const verdict = window.ccmuxRoute.takesNav(url, Date.now());
      if (verdict === "take") return await takeTap(url, atBoot);
      await cache.delete(PENDING_NAV);
      console.info("ccmux: dropped a notification tap nobody took within a minute:", url);
    } catch (e) {
      console.warn("ccmux: could not follow the stashed notification tap:", e);
    }
  }

  // --- the Notifications tab ---

  // Each time Settings opens: who the daemon takes this page for (the line
  // is drawn here because the page asks only now), and where this device
  // stands.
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
  // the caller (identity.js), asked for once if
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
