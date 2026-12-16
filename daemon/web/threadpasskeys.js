// threadpasskeys.js: the rules of Copy and Show on the Keys screens, with
// no page in them (threadpasskeysctl.js has the dialog): what a browser's
// passkey calls take and give, as the daemon's JSON, and the words for why
// something cannot be done.
(() => {
  "use strict";

  // The daemon's JSON has bytes as base64url; a browser wants buffers.
  function bytes(text) {
    const raw = atob(String(text).replace(/-/g, "+").replace(/_/g, "/"));
    return Uint8Array.from(raw, (c) => c.charCodeAt(0));
  }
  function text(buffer) {
    const raw = Array.from(new Uint8Array(buffer), (b) => String.fromCharCode(b)).join("");
    return btoa(raw).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }
  const withIds = (list) => (list || []).map((c) => ({ ...c, id: bytes(c.id) }));

  // toCreate and toGet are what navigator.credentials.create and .get take.
  const toCreate = (o) => ({ ...o, challenge: bytes(o.challenge), user: { ...o.user, id: bytes(o.user.id) }, excludeCredentials: withIds(o.excludeCredentials) });
  const toGet = (o) => ({ ...o, challenge: bytes(o.challenge), allowCredentials: withIds(o.allowCredentials) });

  // created and gotten are a browser's answers as the daemon reads them.
  const answer = (cred, response) => ({ id: cred.id, rawId: text(cred.rawId), type: cred.type, response });
  const created = (cred) => answer(cred, {
    clientDataJSON: text(cred.response.clientDataJSON), attestationObject: text(cred.response.attestationObject),
    transports: cred.response.getTransports ? cred.response.getTransports() : [],
  });
  const gotten = (cred) => answer(cred, {
    clientDataJSON: text(cred.response.clientDataJSON), authenticatorData: text(cred.response.authenticatorData), signature: text(cred.response.signature),
    ...(cred.response.userHandle ? { userHandle: text(cred.response.userHandle) } : {}),
  });

  // off is why Copy and Show are not offered here, null when they are: the
  // daemon's refusal (error), a page at another address than the one
  // passkeys belong to, or a browser without them. link is where they work.
  const OFF = {
    "this-machine": "To copy or show a key, open ccmux on another device. It does not work in a browser on the server itself.",
    "not-vouched": "Copy and Show are for people the tailnet knows, and it does not know this device.",
    "no-address": "Copy and Show need an https address on the tailnet, and this ccmux has none.",
  };
  function off({ error, origin, here, able }) {
    if (error) return { text: OFF[error.code] || `Copy and Show are off: ${error.message}` };
    if (origin !== here) return { text: "Copy and Show work only at ", link: `${origin}/threads.html` };
    return able ? null : { text: "This browser has no passkeys, which Copy and Show need." };
  }

  // failed is what to say when a browser's own passkey dialog gave nothing.
  // It tells a person's "no" and a time-out apart from nothing else.
  function failed(error) {
    if (error.name === "InvalidStateError") return "This device has a passkey for ccmux already. A Mac and an iPhone on one Apple account share theirs.";
    if (error.name === "NotAllowedError" || error.name === "AbortError") return "Nothing was confirmed. Try again when you are ready.";
    return error.message || "The browser could not use a passkey.";
  }

  // clock is a time left, in milliseconds, as 4:05.
  function clock(ms) {
    const s = Math.max(0, Math.ceil(ms / 1000));
    return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
  }

  const devices = (list, ago) => (list || []).map((d) => ({ id: d.id, label: d.label, state: `Added ${ago(d.createdAt)}. ${d.lastUsedAt ? `Last used ${ago(d.lastUsedAt)}` : "Never used"}.` }));

  const api = { bytes, text, toCreate, toGet, created, gotten, off, failed, clock, devices };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadPasskeys = api;
})();
