// settingspublic.js: the Settings window's Public links tab: the Tailscale
// client secret that shares of dev hostnames join with (write-only: the
// daemon says only that there is one), and every open share with Stop.
// Loads after settingsmodal.js and dom.js. docs/public-shares.md.
(function (root) {
  "use strict";
  const esc = (s) => String(s == null ? "" : s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));

  function shareRow(share, now) {
    const min = Math.max(0, Math.ceil((share.expiresAt - now) / 60000));
    return `<div class="entry-card"><div class="entry-line"><span class="tun-name grow">${esc(share.name)}</span>` +
      `<span class="tun-muted">${esc(share.state)}</span>` +
      `<button class="tun-btn" type="button" data-stop="${esc(share.id)}">Stop</button></div>` +
      `<div class="tun-muted">Made public by ${esc(share.createdBy)}, ${Math.floor(min / 60)} h ${min % 60} min left</div></div>`;
  }
  const listHTML = (shares, now) => (shares.length ? shares.map((s) => shareRow(s, now)).join("") : `<p class="hint setting-hint">Nothing is public right now.</p>`);

  const api = { shareRow, listHTML };
  if (typeof module !== "undefined" && module.exports) { module.exports = api; return; }

  let timer = null;
  root.ccmuxSettings.addTab({
    page: "public", label: "Public links", opened, closed,
    html:
      `<p class="hint setting-hint">A saved dev hostname can be made public for 24 hours from a repo's Hostnames dialog. That needs a Tailscale OAuth client with the scope <code>auth_keys</code> and the tag <code>tag:ccmux-public</code>.</p>` +
      `<div class="entry-line"><label class="entry-label" for="public-secret">Client secret</label><input id="public-secret" class="setting-input grow" type="password" autocomplete="off" spellcheck="false" placeholder="tskey-client-…">` +
      `<button id="public-save" class="rule-add" type="button">Save</button><button id="public-clear" class="rule-add" type="button">Remove</button></div>` +
      `<p id="public-state" class="hint setting-hint"></p><div id="public-list" class="rules-list"></div>`,
  });
  const el = { secret: $("public-secret"), save: $("public-save"), clear: $("public-clear"), state: $("public-state"), list: $("public-list") };
  const say = (text) => { el.state.textContent = text; };
  const isSet = (got) => (got.publicShareClientSecretSet ? "A client secret is saved." : "No client secret is saved, so nothing can be made public.");

  async function draw() {
    try {
      const r = await fetch("/v1/public-shares");
      const got = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(got.error || `HTTP ${r.status}`);
      el.list.innerHTML = listHTML(got.shares || [], Date.now());
    } catch (e) { el.list.textContent = "Could not read the public links: " + e.message; }
  }

  async function put(value) {
    try {
      const got = await root.ccmuxSettings.put({ publicShareClientSecret: value });
      el.secret.value = "";
      say(isSet(got));
    } catch (e) { say("Not saved: " + e.message); }
  }

  function opened() {
    el.secret.value = "";
    root.ccmuxSettings.read().then((got) => say(isSet(got)), (e) => say("Could not read the settings: " + e.message));
    draw();
    if (timer) clearInterval(timer);
    timer = setInterval(draw, 5000);
  }
  function closed() {
    el.secret.value = "";
    if (timer) clearInterval(timer);
    timer = null;
  }

  el.save.addEventListener("click", () => { const v = el.secret.value.trim(); if (v) put(v); else say("Paste the client secret first."); });
  el.clear.addEventListener("click", () => put(""));
  el.list.addEventListener("click", async (ev) => {
    const id = ev.target && ev.target.dataset ? ev.target.dataset.stop : "";
    if (!id) return;
    const r = await fetch(`/v1/public-shares/${encodeURIComponent(id)}`, { method: "DELETE" }).catch((e) => ({ ok: false, status: e.message }));
    say(r.ok ? "Stopped." : `Not stopped: ${r.status}`);
    draw();
  });
})(typeof window !== "undefined" ? window : this);
