// threadloginasks.js: what the page makes of the open cards of saved site
// logins, with no page in it (threadloginasksctl.js draws it). A card is
// {id, kind, sessionId, project, who, name, site, address, why, createdAt,
// endsAt}. kind "login" asks a person to log in on the site; "use" asks
// whether the session may use a login marked "Ask me first". No password is
// ever in one.
(() => {
  "use strict";

  // mark puts on each session whether it waits for a person at a login's
  // card: its row then says "Needs you" (threadmodel.js stateOf). Set anew
  // from the cards each time, as for a key's ask. It says whether any
  // changed.
  function mark(sessions, asks) {
    const open = new Set(asks.map((a) => a.sessionId));
    let changed = false;
    for (const s of sessions) {
      const on = open.has(s.id);
      if (!!s.loginAsk !== on) changed = true;
      s.loginAsk = on;
    }
    return changed;
  }

  const pathOf = (ask) => `/threads.html?s=${encodeURIComponent(ask.sessionId || "")}`;

  // card is a card as it reads: who needs what, why, and what to do.
  function card(ask, clock) {
    const who = ask.who && ask.who !== ask.project ? `${ask.who} (${ask.project})` : ask.project;
    const when = `asked ${clock(ask.createdAt)}, waits until ${clock(ask.endsAt)}`;
    const why = (ask.why || "").trim();
    if (ask.kind === "use") {
      return { title: `${who} wants to use the login ${ask.name}`, when, site: `${ask.name}: ${ask.address}`, why, how: "It gets a tab of its own in the browser that is signed in there, until it gives the login back." };
    }
    return {
      title: `${ask.project} needs a login for ${ask.site}`, when, site: `${ask.name}: ${ask.address}`, why,
      how: `${who} cannot go on until someone is signed in. Press Open: the site opens in the login's own browser on the server's screen. Log in there, tick "keep me logged in" if the site has it, then press Done.`,
    };
  }

  // buttons are what a person may do with a card, in order: the word the
  // daemon takes, the label, and the look.
  function buttons(ask) {
    if (ask.kind === "use") return [{ do: "allow", label: "Allow", cls: "once" }, { do: "no", label: "No", cls: "reject" }];
    return [{ do: "open", label: "Open", cls: "" }, { do: "done", label: "Done", cls: "once" }, { do: "no", label: "No", cls: "reject" }];
  }

  // closes says whether a card goes away when the daemon took a word: Open
  // leaves it, for the person to say Done.
  const closes = (word) => word !== "open";

  const api = { mark, pathOf, card, buttons, closes };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadLoginAsks = api;
})();
