// threadloginsform.js: the form that adds or changes a saved site login on
// the Logins page (threadloginsctl.js draws the rest). Only Name and Site
// address are required; User name and Password are optional, and manual CSS
// selectors live under a collapsed Advanced section. What is typed is kept
// in the panel's form, so a redraw loses none of it.
(() => {
  "use strict";

  function create(c) {
    const { st, add, el, button, L } = c;

    // field is a label, its box and a line of help under it.
    function field(label, cls, name, set, help) {
      const input = el("input", "nr-input " + cls);
      Object.assign(input, { value: st.form[name], spellcheck: false, autocomplete: "off", autocapitalize: "off", ...set });
      input.oninput = () => { st.form[name] = input.value; };
      return add(el("label", "key-field"), el("span", "", label), input, help ? el("span", "login-help", help) : null);
    }

    function levelPick() {
      const pick = el("select", "nr-select login-level");
      for (const l of st.levels) add(pick, Object.assign(el("option", "", l.pick), { value: l.scope }));
      pick.value = st.form.level;
      // The keys it may take its password from depend on the level.
      pick.onchange = () => { st.form.level = pick.value; c.redraw(); };
      return add(el("label", "key-field"), el("span", "", "Who can use it"), pick);
    }

    // keyPick offers the keys of the login's level and the wider ones. A
    // name that is not among them (a key since deleted) stays picked and
    // says so.
    function keyPick() {
      const f = st.form;
      const names = L.keyNames(st.keys, f.level);
      const pick = el("select", "nr-select login-key");
      add(pick, Object.assign(el("option", "", "No key: a person logs in by hand"), { value: "" }));
      for (const n of names) add(pick, Object.assign(el("option", "", n), { value: n }));
      const missing = st.keysError ? f.passwordKey : `${f.passwordKey} (no such key here)`; // unread is not gone
      if (f.passwordKey && !names.includes(f.passwordKey)) add(pick, Object.assign(el("option", "", missing), { value: f.passwordKey }));
      pick.value = f.passwordKey;
      pick.onchange = () => { f.passwordKey = pick.value; f.password = ""; };
      const more = button("Add a key…", "plain small login-add-key", () => c.addKey(f.level));
      return add(el("div", "login-key-box"), add(el("div", "login-key-line"), pick, more),
        st.keysError ? el("span", "cap-error login-keys-error", st.keysError) : null);
    }

    function passwordBlock() {
      const f = st.form;
      const input = el("input", "nr-input login-password");
      Object.assign(input, {
        type: "password", value: f.password, spellcheck: false, autocomplete: "new-password", autocapitalize: "off",
        placeholder: f.passwordKey ? "Leave empty to keep current password" : "",
      });
      input.oninput = () => { f.password = input.value; };
      const help = f.passwordKey
        ? `Saved in key ${f.passwordKey}. Leave empty to keep current password.`
        : "Saved safely in Keys automatically. Leave empty to log in by hand.";
      const toggle = button(f.pickKey ? "Hide existing key picker" : "Or pick an existing key…", "plain small login-pick-key-toggle",
        () => { f.pickKey = !f.pickKey; c.redraw(); });
      return add(el("div", "key-field"),
        add(el("label", "key-field"), el("span", "", "Password"), input, el("span", "login-help", help)),
        toggle, f.pickKey ? keyPick() : null);
    }

    function askBox() {
      const tick = el("input", "login-ask-first");
      Object.assign(tick, { type: "checkbox", checked: st.form.ask });
      tick.onchange = () => { st.form.ask = tick.checked; };
      return add(el("label", "key-tick"), tick, add(el("span", ""), el("b", "", "Ask me first."), el("span", "", " A person allows each session's first use.")));
    }

    const part = (title, help, ...kids) => add(el("fieldset", "login-part"), el("legend", "", title), help ? el("p", "login-help", help) : null, ...kids);

    function signedInPart() {
      return part("How ccmux tells someone is signed in", "ccmux opens a page and looks for something only a signed-in person sees.",
        field("Page to check", "login-check-url", "checkUrl", { type: "url", placeholder: "Leave empty to use the site's address" }),
        field("What shows someone is signed in", "login-signed-in", "signedIn", { placeholder: "#account-menu" },
          "Optional CSS selector, like the account menu or a Log out link."));
    }

    function formPart() {
      return part("The login form", "So ccmux can log in again by itself, with the password key. Fill in all three, or leave all three empty.",
        field("The user name's box", "login-user-field", "userField", { placeholder: "#email" }),
        field("The password's box", "login-pass-field", "passField", { placeholder: "#password" }),
        field("The button that logs in", "login-button", "button", { placeholder: "button[type=submit]" }));
    }

    function advancedPart() {
      const f = st.form;
      const det = el("details", "login-advanced");
      det.open = !!f.advOpen;
      det.ontoggle = () => { f.advOpen = det.open; };
      return add(det,
        el("summary", "", "Advanced (manual selectors)"),
        el("p", "login-help", "ccmux detects these automatically when you sign in. Only fill these in if auto-detection misses a site."),
        signedInPart(), formPart());
    }

    function acts() {
      const f = st.form;
      const submit = el("button", "primary small", st.busy ? "Saving…" : "Save");
      Object.assign(submit, { type: "submit", disabled: st.busy });
      const gone = f.id ? button(st.sure ? "Really delete? Its browser profile goes too." : "Delete", "plain small key-delete", c.remove) : null;
      if (gone) gone.disabled = st.busy;
      return add(el("div", "key-acts"), submit, button("Cancel", "plain small", c.cancel), gone);
    }

    function form() {
      const f = st.form;
      const box = el("form", "key-form login-form");
      box.onsubmit = (e) => { e.preventDefault(); return c.save(); };
      const error = el("div", "cap-error", st.error);
      error.setAttribute("role", "alert");
      return add(box,
        f.id ? null : field("Name", "login-name", "name", { placeholder: "myheritage", maxLength: L.MAX_NAME }, "Sessions ask for the login by this name. Small letters, numbers and -."),
        f.id || st.levels.length < 2 ? null : levelPick(),
        field("Site address", "login-address", "address", { type: "url", placeholder: "https://www.example.com/login" }, "The page a person logs in on."),
        field("User name", "login-username", "username", { placeholder: "pat@example.com" }, "Optional. The name or email the site knows you by."),
        passwordBlock(),
        f.id ? null : askBox(),
        advancedPart(),
        error, acts());
    }

    return { form };
  }

  window.ccmuxThreadLoginsForm = { create };
})();
