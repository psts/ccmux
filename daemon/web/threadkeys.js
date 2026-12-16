// threadkeys.js: the rules of the Keys dialog on the thread page, with no
// page in them (threadkeysctl.js draws it). A key is kept on a level: a
// repo, a window (the sidebar calls it a group) or everywhere, and the
// closest level that has a name wins. The only value here is the one the
// person is typing: lists and the use log have none.
(() => {
  "use strict";
  const enc = encodeURIComponent;

  const NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;
  const MAX_NOTE = 80;

  // basePath is where a target's keys are read and added. A target is what
  // was right-clicked, {kind: "repo" | "window", id, name}, or {kind: "all"}.
  function basePath(target) {
    if (target.kind === "repo") return `/v1/workspaces/${enc(target.id)}/keys`;
    if (target.kind === "window") return `/v1/windows/${enc(target.id)}/keys`;
    return "/v1/keys";
  }

  // levels are a target's levels, closest first, from the daemon's scopes:
  // what each is called on its tab, what it says under it, how it reads in
  // "Who can use it", and where a key for it is added. windowName answers
  // for an id.
  function levels(target, scopes, windowName) {
    return (scopes || []).map((s) => {
      if (s.scope === "repo") return { scope: "repo", name: target.name, pick: `Only ${target.name}`, hint: "Used by this project only.", path: basePath(target) };
      if (s.scope === "window") {
        const name = (target.kind === "window" && target.name) || windowName(s.scopeId) || "its group";
        return { scope: "window", name, pick: `Every project in ${name}`, hint: `Used by every project in ${name}.`, path: basePath({ kind: "window", id: s.scopeId }) };
      }
      return { scope: "global", name: "Everywhere", pick: "Everywhere", hint: "Used by every project.", path: basePath({ kind: "all" }) };
    });
  }

  // tabs are the levels with how many keys each has.
  const tabs = (lv, keys) => lv.map((l) => ({ ...l, count: keys.filter((k) => k.scope === l.scope).length }));

  // rows are one level's keys as they read: the note, when it was last
  // used, or which closer level has its own key of that name.
  function rows(keys, scope, lv, ago) {
    return keys.filter((k) => k.scope === scope).map((k) => {
      const by = k.replacedBy && lv.find((l) => l.scope === k.replacedBy);
      const used = k.lastUsedAt ? `Last used ${ago(k.lastUsedAt)}` : "Never used";
      return { id: k.id, name: k.name, note: k.note || "", ask: !!k.ask, off: !!by, state: by ? `Not used here: ${by.name} has its own.` : used };
    });
  }

  // check is why a form cannot be saved, "" when it can. The daemon checks
  // again, and knows which names it keeps for itself.
  function check(form) {
    if (!form.id) {
      const name = form.name.trim();
      if (!name) return "Give it a name.";
      if (!NAME.test(name)) return "A name can only have letters, numbers and _, and cannot start with a number.";
      if (!form.value) return "Paste the value.";
    }
    const over = [...form.note.trim()].length - MAX_NOTE;
    return over > 0 ? `The note is ${over} character${over === 1 ? "" : "s"} too long: ${MAX_NOTE} at most.` : "";
  }

  // body is what a form sends. An edit leaves out what did not change; an
  // empty value means the one that is there stays. ask is "Ask me first",
  // asked how it was.
  function body(form) {
    const note = form.note.trim();
    if (!form.id) return { name: form.name.trim(), note, value: form.value, ...(form.ask ? { ask: true } : {}) };
    return { ...(note !== form.was ? { note } : {}), ...(form.value ? { value: form.value } : {}), ...(!!form.ask !== !!form.asked ? { ask: !!form.ask } : {}) };
  }

  // needsTouch says whether a change wants the person's passkey: a key that
  // asks first must not be made to stop asking, or get another value, by
  // whoever merely reaches this page. The daemon judges it again.
  const needsTouch = (form) => !!form.id && !!form.asked && (!form.ask || !!form.value);

  // pasteProblem is why a pasted text cannot be a value here: a password
  // field drops line breaks without a word, so what was saved would not be
  // what was copied. One at the end is only how it was copied.
  const pasteProblem = (text) => (/[\r\n]/.test(String(text || "").replace(/[\r\n]+$/, "")) ? "That text has more than one line. A key here is one line." : "");

  const DID = { added: "added by", changed: "changed by", deleted: "deleted by", used: "used by", copied: "copied by", shown: "shown to",
    "ask-on": "set to ask first by", "ask-off": "set to ask no more by", asked: "asked for by", allowed: "allowed once by", denied: "denied by", expired: "no longer waits: the ask ended unused, from" };

  // uses are the use log's lines: when, which key and (with more than one
  // level) whose, who did what, and the command a session ran (the daemon
  // has taken every value out of it).
  function uses(list, lv, ago) {
    const of = (u) => (lv.length > 1 && (lv.find((l) => l.scope === u.scope) || {}).name) || "";
    return (list || []).map((u) => ({ when: ago(u.at), at: u.at, name: u.name, level: of(u), text: `${DID[u.action] || u.action} ${u.who || "someone"}${u.device ? ` on ${u.device}` : ""}`, command: u.command || "" }));
  }

  const api = { basePath, levels, tabs, rows, check, body, needsTouch, pasteProblem, uses, MAX_NOTE };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadKeys = api;
})();
