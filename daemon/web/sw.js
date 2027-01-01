// ccmux service worker: receives Web Push notifications and hands a tap to
// an open page. It caches nothing of the lens: every load asks the
// daemon, so a deploy lands on the very next load and a page never mixes two
// builds. The daemon tags each file with its build (web.go), so an unchanged
// file costs a 304, not the bytes. With the daemon out of reach the browser
// says so; without the daemon the lens has nothing to show anyway.
"use strict";

// A pending deep-link target, stashed on notificationclick so a client that was
// frozen/backgrounded (and may drop the postMessage) can still pick it up when it
// regains visibility.
const NAV_CACHE = "ccmux-nav";
const PENDING_NAV = "/__ccmux_pending_nav";
// What earlier pages kept beside it: which browser window showed which
// session. Nothing reads it now.
const OLD_WS_WINDOWS = "/__ccmux_ws_windows";
// Earlier workers kept the lens in caches named ccmux-shell-*; nothing reads
// them now.
const OLD_SHELL_PREFIX = "ccmux-shell-";

self.addEventListener("install", () => self.skipWaiting());

self.addEventListener("activate", (e) => {
  e.waitUntil(dropOld().then(() => self.clients.claim()));
});

async function dropOld() {
  const old = (await caches.keys()).filter((k) => k.startsWith(OLD_SHELL_PREFIX));
  await Promise.all(old.map((k) => caches.delete(k)));
  await (await caches.open(NAV_CACHE)).delete(OLD_WS_WINDOWS);
}

// A push arrives even with the PWA closed and the phone locked. The payload is
// the daemon's pushPayload JSON; tag = workspace id so a newer notification
// replaces an older one for the same session rather than stacking.
self.addEventListener("push", (e) => {
  let d = {};
  try {
    d = e.data ? e.data.json() : {};
  } catch (_) {
    d = { title: "ccmux", body: e.data ? e.data.text() : "" };
  }
  const title = d.title || "ccmux";
  e.waitUntil(
    self.registration.showNotification(title, {
      body: d.body || "",
      tag: d.tag || undefined,
      renotify: true,
      icon: "/icons/icon-192.png",
      badge: "/icons/badge-72.png",
      data: { url: d.url || "/" },
    })
  );
});

// Tapping the notification deep-links to what it names. iOS PWAs are unreliable
// here — a backgrounded page may be frozen and drop a postMessage — so we cover
// every case: (1) stash the target in NAV_CACHE, which the page reads when it
// regains visibility (survives a dropped message or a relaunch); (2) postMessage
// the open page as the fast path; (3) focus it, else open a new one at the
// deep-link URL. With several pages open only one is told, the one in focus
// first, so a tap never moves them all.
self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  const url = (e.notification.data && e.notification.data.url) || "/";
  e.waitUntil(routeTap(url));
});

async function routeTap(url) {
  const target = new URL(url, self.location.origin);
  const href = target.pathname + target.search;
  try {
    const cache = await caches.open(NAV_CACHE);
    // t is when it was tapped: a page drops one nobody took in time (route.js).
    await cache.put(PENDING_NAV, new Response(`${href}${href.includes("?") ? "&" : "?"}t=${Date.now()}`));
  } catch (e) {
    console.warn("ccmux sw: could not stash the tap; a page that misses the message will not open it:", e);
  }
  const wins = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
  const client = wins.find((c) => c.focused) || wins[0];
  if (client) {
    client.postMessage({ type: "ccmux-navigate", url: href });
    if ("focus" in client) await client.focus();
    return;
  }
  if (self.clients.openWindow) await self.clients.openWindow(href);
}
