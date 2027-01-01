// The old page's read-only panel of a group's peer messages, opened from a
// group header's chat button. What it shows and how it stays live is
// threadpeers.js, which the thread page's "Messages…" uses too; this file
// only draws.
"use strict";
(() => {
  const $ = (id) => document.getElementById(id);
  const esc = (s) => String(s).replace(/[<>&]/g, (c) => ({ "<": "&lt;", ">": "&gt;", "&": "&amp;" }[c]));
  const drawn = new Map(); // message -> its row, so a redraw keeps what stands

  const bus = window.ccmuxThreadPeers.create({
    fetch: (url, init) => fetch(url, init), location, socket: (url) => new WebSocket(url),
    later: (fn, ms) => setTimeout(fn, ms), cancel: (t) => clearTimeout(t), retry: window.ccmuxRetry.backoff(),
    changed: draw, warn: (...a) => console.warn(...a), again: "Close and reopen to try again.", members: true,
  });

  function open(g) {
    $("peers-title").textContent = "Messages — " + g.toUpperCase();
    return bus.open(g);
  }

  function line(id, text) {
    $(id).textContent = text;
    $(id).classList.toggle("hidden", !text);
  }

  function draw() {
    const st = bus.state, box = $("peers-msgs");
    $("peers-modal").classList.toggle("hidden", !st.group);
    line("peers-status", st.status);
    line("peers-note", st.note);
    renderPeers(st.peers);
    for (const m of drawn.keys()) if (!st.rows.includes(m)) drawn.delete(m);
    for (const m of st.rows) if (!drawn.has(m)) drawn.set(m, msgRow(m));
    const follow = box.scrollTop + box.clientHeight >= box.scrollHeight - 30;
    box.replaceChildren(...st.rows.map((m) => drawn.get(m)));
    if (follow) box.scrollTop = box.scrollHeight;
  }

  function renderPeers(peers) {
    const ul = $("peers-list");
    ul.innerHTML = "";
    for (const p of peers) {
      const li = document.createElement("li");
      li.className = "peer-chip" + (p.connected ? "" : " off");
      li.innerHTML = `<span class="pdot"></span><span class="pname">${esc(p.name || p.id)}</span>` +
        (p.summary ? `<span class="psum">${esc(p.summary)}</span>` : "");
      li.title = p.cwd || "";
      ul.appendChild(li);
    }
  }

  function msgRow(m) {
    const div = document.createElement("div");
    div.className = "peer-msg";
    div.dataset.seq = String(m.seq ?? m.id ?? "");
    div.innerHTML =
      `<div class="pm-head">` +
      `<span class="pm-time">${esc(fmtTime(m.sent_at))}</span>` +
      `<span class="pm-from">${esc(m.from_name || m.from_id)}</span>` +
      `<span class="pm-arrow">→</span>` +
      `<span class="pm-to">${esc(m.to_name || m.to_id)}</span>` +
      `</div>` +
      `<div class="pm-text">${esc(m.text)}</div>`;
    return div;
  }

  function fmtTime(iso) {
    const d = new Date(iso);
    if (isNaN(d)) return "";
    return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  }

  $("peers-close").onclick = bus.close;
  $("peers-modal").onclick = (e) => { if (e.target.id === "peers-modal") bus.close(); };
  window.ccmuxPeers = { open };
})();
