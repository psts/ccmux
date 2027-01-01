// threadpublic.js: what a public share of a dev hostname says on the page,
// with no page in it (threadpublicctl.js draws it). A share is one row of
// GET /v1/public-shares; docs/public-shares.md has the feature.
(() => {
  "use strict";

  // of is the open share of a repo's name, or null.
  function of(shares, wsId, name) {
    return (shares || []).find((s) => s.workspaceId === wsId && s.name === name) || null;
  }

  // left is the time a share has, as "23 h 10 min".
  function left(ms) {
    const min = Math.max(0, Math.ceil(ms / 60000));
    if (min < 60) return `${min} min left`;
    return `${Math.floor(min / 60)} h ${min % 60} min left`;
  }

  // says is a share's state in plain words. bad marks one that needs a look.
  function says(share) {
    const st = share.state || "";
    if (st === "live") return { text: "Public", bad: false };
    if (st.startsWith("waiting")) return { text: "Waiting for DNS, up to 10 minutes", bad: false };
    if (st.startsWith("error: ")) return { text: `Not working: ${st.slice(7)}. ccmux keeps trying.`, bad: true };
    return { text: "Starting", bad: false };
  }

  // elsewhere is the page Make public works on when it is not this one, or
  // "" when it is, or when none is known. origins has the best one first.
  const elsewhere = (origins, here) => (origins.length && !origins.includes(here) ? `${origins[0]}/threads.html` : "");

  // offered reports whether a row can be made public: only a saved name, as
  // it was saved.
  function offered(ws, row) {
    return ((ws && ws.hostnames) || []).some((h) => h.name === String(row.name).trim() && String(h.port) === String(row.port).trim());
  }

  const CONFIRM = "Anyone with the link can use this app for 24 hours.";
  const REFUSED = {
    "this-machine": "Make public does not work in a browser on the server itself. Open ccmux on another device.",
    "not-vouched": "Make public is for people the tailnet knows, and it does not know this device.",
  };
  const failed = (e) => REFUSED[e.code] || e.message;

  const api = { of, left, says, elsewhere, offered, failed, CONFIRM };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadPublic = api;
})();
