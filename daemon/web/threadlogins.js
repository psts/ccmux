// threadlogins.js: the rules of the Logins page beside Keys, with no page
// in them (threadloginsctl.js draws it). A saved site login is one site,
// kept signed in by chrome-pool in a browser of its own, on a level as a
// key is: a repo, a window (the sidebar's group) or everywhere, and the
// closest level that has a name wins. A typed password is saved safely in
// Keys automatically by the daemon; or a person may pick an existing key.
(() => {
  "use strict";
  const enc = encodeURIComponent;

  const NAME = /^[a-z0-9][a-z0-9-]*$/;
  const MAX_NAME = 24; // "mcp__login-<name>__<tool>" stays a tool name Claude takes
  const ADDRESS = /^https?:\/\/[^\s/]+/i;
  // rank is how far a level is from a session: a password key is looked
  // for on the login's own level and wider ones, never a closer one.
  const RANK = { repo: 0, window: 1, global: 2 };

  // basePath is where a target's logins are read and added; a target is
  // what the Keys dialog was opened on (threadkeys.js).
  function basePath(target) {
    if (target.kind === "repo") return `/v1/workspaces/${enc(target.id)}/logins`;
    if (target.kind === "window") return `/v1/windows/${enc(target.id)}/logins`;
    return "/v1/logins";
  }

  // levels are the Keys dialog's levels, each with where its logins are
  // added.
  function levels(keyLevels) {
    return keyLevels.map((l) => ({ ...l, path: l.path.replace(/\/keys$/, "/logins") }));
  }

  const tabs = (lv, list) => lv.map((l) => ({ ...l, count: list.filter((x) => x.scope === l.scope).length }));

  // site is an address as people say it: its host.
  function site(address) {
    const m = /^https?:\/\/([^/?#]+)/i.exec(address || "");
    return m ? m[1] : address || "";
  }

  // state is how a login's state reads. Unknown is never signed in, and
  // neither is a login with nothing to tell it by, whatever was said before.
  function state(l) {
    if (l.check && !l.check.signedInSelector) return { kind: "unknown", text: "Not set up yet: click Log in to sign in once" };
    if (l.state === "signed_in") return { kind: "in", text: "Signed in" };
    if (l.state === "signed_out") return { kind: "out", text: "Signed out" };
    return { kind: "unknown", text: l.lastChecked ? "Unknown: the site could not be checked" : "Unknown: not checked yet" };
  }

  // rows are one level's logins as they read.
  function rows(list, scope, lv, ago) {
    return list.filter((l) => l.scope === scope).map((l) => {
      const by = l.replacedBy && lv.find((x) => x.scope === l.replacedBy);
      const used = l.lastUsed ? `Last used ${ago(l.lastUsed)}${l.lastUsedBy ? ` by ${l.lastUsedBy}` : ""}` : "Never used";
      return {
        id: l.id, name: l.name, address: l.address, site: site(l.address), ask: !!l.ask, off: !!by,
        hasCheck: !!(l.check && l.check.signedInSelector),
        state: state(l), checked: l.lastChecked ? `checked ${ago(l.lastChecked)}` : "",
        // A lasting cookie means something only once someone is signed in.
        shortLived: state(l).kind === "in" && !l.lastingCookie,
        used: by ? `Not used here: ${by.name} has its own.` : used,
        login: l,
      };
    });
  }

  // keyNames are the keys a login on a level may take its password from:
  // that level's and the wider ones', each name once.
  function keyNames(keys, scope) {
    const names = (keys || []).filter((k) => RANK[k.scope] >= RANK[scope]).map((k) => k.name);
    return [...new Set(names)].sort();
  }

  // blank is a new login's form on a level, and fromLogin an edit's, which
  // keeps what was there to send only what changed.
  const blank = (level) => ({ name: "", level, address: "", username: "", password: "", passwordKey: "", pickKey: false, advOpen: false, checkUrl: "", signedIn: "", userField: "", passField: "", button: "", ask: false });
  function fromLogin(l) {
    const c = l.check || {}, f = l.form || {};
    const form = { id: l.id, name: l.name, level: l.scope, address: l.address, username: l.username || "",
      password: "", passwordKey: l.passwordKey || "", pickKey: false, advOpen: false,
      checkUrl: c.url && c.url !== l.address ? c.url : "", signedIn: c.signedInSelector || "",
      userField: f.usernameSelector || "", passField: f.passwordSelector || "", button: f.submitSelector || "", ask: !!l.ask };
    return { ...form, was: { ...form } };
  }

  const t = (s) => String(s || "").trim();
  const FORM = ["userField", "passField", "button"];

  // check is why a form cannot be saved, "" when it can. The daemon checks
  // again.
  const check = (f) => (f.id ? "" : nameProblem(t(f.name))) || siteProblem(f) || formProblem(f);

  function nameProblem(name) {
    if (!name) return "Give it a name.";
    if (!NAME.test(name)) return "A name has only small letters, numbers and -, and does not start with -.";
    return name.length > MAX_NAME ? `A name has at most ${MAX_NAME} characters.` : "";
  }

  function siteProblem(f) {
    if (!ADDRESS.test(t(f.address))) return "The site's address starts with https:// or http://.";
    if (t(f.checkUrl) && !ADDRESS.test(t(f.checkUrl))) return "The page to check starts with https:// or http://.";
    return "";
  }

  function formProblem(f) {
    const filled = FORM.filter((k) => t(f[k])).length;
    if (filled && filled < 3) return "The login form is all three: the user name's field, the password's field and the button. Fill in all of them, or none.";
    return "";
  }

  // An empty page to check is the site's own address (the daemon and
  // chrome-pool both read it so), and stays empty when the address moves.
  const checkOf = (f) => ({ url: t(f.checkUrl), signedInSelector: t(f.signedIn) });
  const formOf = (f) => (FORM.some((k) => t(f[k])) ? { usernameSelector: t(f.userField), passwordSelector: t(f.passField), submitSelector: t(f.button) } : {});
  const differs = (f, keys) => keys.some((k) => t(f[k]) !== t(f.was[k]));

  // body is what a form sends. An edit sends only what changed, and the
  // page check and the form each whole or not at all.
  function body(f) {
    if (!f.id) {
      const b = { name: t(f.name), address: t(f.address), username: t(f.username) };
      if (t(f.password)) b.password = f.password;
      else if (t(f.passwordKey)) b.passwordKey = t(f.passwordKey);
      if (t(f.checkUrl) || t(f.signedIn)) b.check = checkOf(f);
      if (FORM.some((k) => t(f[k]))) b.form = formOf(f);
      return f.ask ? { ...b, ask: true } : b;
    }
    const out = {};
    if (differs(f, ["address"])) out.address = t(f.address);
    if (differs(f, ["checkUrl", "signedIn"])) out.check = checkOf(f);
    if (differs(f, FORM)) out.form = formOf(f);
    if (differs(f, ["username"])) out.username = t(f.username);
    if (t(f.password)) out.password = f.password;
    else if (differs(f, ["passwordKey"])) out.passwordKey = t(f.passwordKey);
    return out;
  }

  // needsTouch says whether a change wants the person's passkey: on a login
  // that asks first, switching that off or changing where it goes or its
  // password. The daemon judges it again.
  function needsTouch(asked, b) {
    if (!asked) return false;
    return b.ask === false || ["address", "check", "form", "username", "passwordKey", "password"].some((k) => k in b);
  }

  const DID = { added: "added by", changed: "changed by", deleted: "deleted by", used: "used by", released: "given back by",
    "re-login": "logged in again from its key for", opened: "opened on the server's screen by", "ask-on": "set to ask first by",
    "ask-off": "set to ask no more by", asked: "asked for by", allowed: "allowed by", "logged-in": "logged in by", denied: "denied by",
    expired: "no longer waits: the card ended unanswered, from" };

  // uses are the use log's lines: when, which login and (with more than
  // one level) whose, and who did what.
  function uses(list, lv, ago) {
    const of = (u) => (lv.length > 1 && (lv.find((l) => l.scope === u.scope) || {}).name) || "";
    return (list || []).map((u) => ({ when: ago(u.at), at: u.at, name: u.name, level: of(u), text: `${DID[u.action] || u.action} ${u.who || "someone"}${u.device ? ` on ${u.device}` : ""}`, note: u.note || "" }));
  }

  const api = { basePath, levels, tabs, site, state, rows, keyNames, blank, fromLogin, check, body, needsTouch, uses, MAX_NAME };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadLogins = api;
})();
