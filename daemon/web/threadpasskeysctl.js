// threadpasskeysctl.js: the passkey side of the Keys screens: whether Copy
// and Show can be used here, the five minutes one touch gives, the dialog
// that asks for a touch or sets a device up, and the Passkeys block of the
// Settings tab. The words and the byte work are threadpasskeys.js; the keys
// themselves are threadkeysctl.js. No value passes through here but as the
// promise reveal gives its caller.
(() => {
  "use strict";
  const P = window.ccmuxThreadPasskeys;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const enc = encodeURIComponent;
  const ago = (t) => window.ccmuxThreadModel.ago(t, Date.now());
  const FRESH = 110000; // a challenge is good for two minutes: ask for a new one a little before

  function button(label, cls, onclick) {
    const b = el("button", cls, label);
    b.type = "button";
    b.onclick = onclick;
    return b;
  }

  // create: d.call is the page's fetch, d.overlay() and d.sheet() the
  // dialog's elements, d.later(fn, ms) a timer.
  function create(d) {
    const st = { info: null, off: null, until: 0, sure: "", said: "", error: "" };
    const screens = []; // {changed, ended}: the Keys screens that show any of this
    let ask = null; // the dialog: {want, step, options, at, label, busy, error}
    let chips = []; // the "Unlocked 4:32" on screen
    let turns = 0; // which count-down is the current one

    const left = () => Math.max(0, st.until - Date.now());
    const can = () => !!st.info && !st.off;
    const changed = () => screens.forEach((s) => s.changed());

    // load asks the daemon where this person stands. A screen that opens is
    // fresh: what an earlier one was told is not said again.
    async function load(fresh) {
      if (fresh) Object.assign(st, { said: "", error: "", sure: "" });
      const got = await d.call("GET", "/v1/passkeys").then((info) => ({ info }), (error) => ({ error }));
      st.info = got.info || null;
      const able = !!(window.PublicKeyCredential && navigator.credentials);
      st.off = P.off({ error: got.error, origin: st.info && st.info.origin, here: location.origin, able });
      opened(st.info && st.info.msLeft);
      changed();
    }

    // opened starts (or with no time, ends) the five minutes.
    function opened(ms) {
      const was = st.until;
      st.until = ms > 0 ? Date.now() + ms : 0;
      if (st.until && !was) tick(++turns);
      if (!st.until && was) ended();
    }
    function ended() { st.until = 0; chips = []; screens.forEach((s) => s.ended()); }
    function tick(mine) {
      if (!st.until || mine !== turns) return;
      if (!left()) { ended(); return; }
      chips = chips.filter((c) => c.isConnected);
      for (const c of chips) c.textContent = chipText();
      d.later(() => tick(mine), 1000);
    }

    async function lock() {
      ended(); // the page forgets at once, whatever the daemon answers
      st.error = await d.call("POST", "/v1/passkeys/lock").then(() => "", (e) => `The daemon could not be told to lock: ${e.message}. It locks by itself within five minutes.`);
      changed();
    }

    const reveal = (id, how) => d.call("POST", `/v1/keys/${enc(id)}/reveal`, { for: how }).then((got) => got.value);

    // withTouch does want.go(ready): at once while unlocked, else from the
    // dialog's button once a passkey has answered. go runs in the person's
    // press both times, with ready the promise that the daemon will agree,
    // so a copy can start inside it. want.what reads after "to"; want.fail
    // is told what went wrong.
    function withTouch(want) { return left() ? run(want, Promise.resolve()) : show(want); }
    async function run(want, ready) {
      try { await want.go(ready); } catch (e) {
        if (e.touch) return undefined; // the dialog is still there and says it
        if (e.code === "locked") { opened(0); return show(want); }
        want.fail(e.message);
      }
      return undefined;
    }

    // --- the dialog ---

    const none = () => !(st.info.devices || []).length;
    function show(want, step = none() ? "register" : "unlock") {
      ask = { want, step, label: st.info.device || "", options: null, at: 0, busy: false, error: "" };
      d.overlay().classList.remove("hidden");
      return prepare();
    }
    function close() { ask = null; d.sheet().textContent = ""; d.overlay().classList.add("hidden"); }
    const escape = () => { if (!ask) return false; close(); return true; };

    // prepare gets a challenge before the press, so that the press itself
    // can ask the device. The daemon may know better which step it is:
    // another device was added, or removed, or the time is up.
    async function prepare() {
      const mine = ask;
      mine.options = null;
      drawAsk();
      const got = await d.call("POST", `/v1/passkeys/${mine.step}/start`).catch((error) => ({ error }));
      if (ask !== mine) return undefined;
      const turn = got.error && { "no-passkey": "register", locked: "unlock" }[got.error.code];
      if (turn && turn !== mine.step) { mine.step = turn; return prepare(); }
      if (got.error) mine.error = got.error.message;
      else Object.assign(mine, { options: got.publicKey, at: Date.now() });
      drawAsk();
      const go = d.sheet().querySelector(".pk-go");
      if (go) go.focus();
      return undefined;
    }

    // touched asks the device for a passkey and the daemon to take it. A
    // failure is the dialog's to say, and needs a new challenge.
    async function touched(mine) {
      try {
        const cred = await navigator.credentials.get({ publicKey: P.toGet(mine.options) }).catch((e) => { throw new Error(P.failed(e)); });
        if (ask !== mine) throw new Error("cancelled");
        const got = await d.call("POST", "/v1/passkeys/unlock/finish", { response: P.gotten(cred) });
        if (ask === mine) close();
        opened(got.msLeft);
        changed();
      } catch (e) {
        again(mine, e.message);
        throw Object.assign(new Error(e.message), { touch: true });
      }
    }
    function again(mine, error) {
      if (ask !== mine) return;
      Object.assign(mine, { busy: false, error });
      prepare();
    }

    function unlockPress() {
      const mine = ask;
      if (!pressable(mine)) return undefined;
      const ready = touched(mine);
      drawAsk();
      return run(mine.want, ready);
    }

    // pressable is whether a press can go on; it marks the dialog busy.
    function pressable(mine) {
      if (mine.busy || !mine.options) return false;
      if (Date.now() - mine.at > FRESH) { again(mine, "That waited too long. Press once more."); return false; }
      Object.assign(mine, { busy: true, error: "" });
      return true;
    }

    async function registerPress() {
      const mine = ask;
      if (!pressable(mine)) return;
      const made = navigator.credentials.create({ publicKey: P.toCreate(mine.options) }).catch((e) => { throw new Error(P.failed(e)); });
      drawAsk();
      try {
        const cred = await made;
        if (ask !== mine) return;
        await d.call("POST", "/v1/passkeys/register/finish", { label: mine.label, response: P.created(cred) });
      } catch (e) { again(mine, e.message); return; }
      st.said = `${mine.label} is set up.`;
      await load();
      if (ask !== mine) return;
      if (mine.want.adds) { close(); return; }
      Object.assign(mine, { step: "unlock", busy: false, said: "This device is set up. One touch more:" });
      await prepare();
    }

    function drawAsk() {
      const sheet = d.sheet();
      sheet.textContent = "";
      if (!ask) return;
      const register = ask.step === "register";
      const error = el("div", "cap-error", ask.error);
      error.setAttribute("role", "alert");
      const go = button(ask.busy ? "Waiting for you…" : register ? "Set up this device" : "Use Touch ID or Face ID", "primary pk-go", register ? registerPress : unlockPress);
      go.disabled = ask.busy || !ask.options;
      add(sheet, add(el("div", "sheet-body pk-body"),
        el("h2", "sheet-title", register ? "Set up this device" : "Is it you?"),
        el("p", "pk-text", register ? setUpText() : `${ask.said ? ask.said + " use" : "Use"} your passkey to ${ask.want.what}. Copy and Show then stay unlocked for 5 minutes.`),
        register ? labelField() : null,
        ask.error ? error : null,
        add(el("div", "key-acts"), go, button("Cancel", "plain", close))));
    }
    const setUpText = () => (ask.want.adds ? "" : `To ${ask.want.what} you need a passkey. `) + "It uses Touch ID, Face ID or the device's own lock. Everyone in ccmux gets a notice that it was added.";

    function labelField() {
      const input = el("input", "nr-input pk-label");
      Object.assign(input, { value: ask.label, maxLength: 40, spellcheck: false, autocomplete: "off" });
      input.oninput = () => { ask.label = input.value; };
      return add(el("label", "key-field"), el("span", "", "Name of this device"), input);
    }

    // --- what the Keys screens show of it ---

    const chipText = () => `Unlocked ${P.clock(left())} · Lock now`;
    function chip() {
      if (!can() || !left()) return null;
      const c = button(chipText(), "pk-chip", lock);
      chips.push(c);
      return c;
    }

    // line says in one line why Copy and Show are not here.
    function line() {
      if (!st.off) return st.error ? el("div", "cap-error", st.error) : null;
      const box = el("div", "keys-hint pk-off", st.off.text);
      if (st.off.link) add(box, Object.assign(el("a", "", st.off.link.replace(/\/threads\.html$/, "")), { href: st.off.link }));
      return box;
    }

    function addDevice() {
      Object.assign(st, { said: "", error: "", sure: "" });
      const want = { what: "add a device", adds: true, fail };
      want.go = (ready) => ready.then(() => show(want, "register"));
      return none() ? show(want) : withTouch(want);
    }
    const fail = (message) => { st.error = message; changed(); };

    // remove asks for a second press first.
    function remove(dev) {
      Object.assign(st, { said: "", error: "" });
      if (st.sure !== dev.id) { st.sure = dev.id; changed(); return undefined; }
      st.sure = "";
      return withTouch({
        what: `remove ${dev.label}`, fail,
        go: (ready) => ready.then(() => d.call("DELETE", `/v1/passkeys/${enc(dev.id)}`)).then(() => { st.said = `${dev.label} is removed.`; return load(); }),
      });
    }

    // block is the person's own devices, in the Settings tab.
    function block() {
      if (!can()) return null;
      const list = el("div", "cap-list");
      const mine = P.devices(st.info.devices, ago);
      if (!mine.length) add(list, el("div", "quiet", "None yet. You are asked to set one up the first time you copy or show a key."));
      for (const dev of mine) {
        const b = button(st.sure === dev.id ? "Really remove?" : "Remove", "plain small", () => remove(dev));
        b.setAttribute("aria-label", `${b.textContent} ${dev.label}`);
        add(list, add(el("div", "key-row"), add(el("div", "key-text"), el("div", "pk-name", dev.label), el("div", "key-state", dev.state)), b));
      }
      return add(el("div", "pk-block"), el("div", "cap-label", "Your passkeys"),
        el("p", "keys-about", `The devices ${st.info.login} can copy and show keys with. The keys are everyone's; these are only yours.`),
        list, st.said ? el("div", "cap-note", st.said) : null, add(el("div", "keys-tools"), button("+ Add a device", "plain small", addDevice)));
    }

    d.overlay().onclick = (e) => { if (e.target === d.overlay() && !(ask && ask.busy)) close(); };
    return { load, can, left, reveal, withTouch, escape, chip, line, block, watch: (s) => screens.push(s) };
  }

  window.ccmuxThreadPasskeysCtl = { create };
})();
