// ccmux web lens — "What It Owns…" on the old page: a view over
// threadowns.js, which has the rules and is the thread page's too.
(function () {
  "use strict";

  const editor = window.ccmuxThreadOwns.editor({ call, draw, fail: (why) => alert("What it owns was not saved: " + why) });
  const close = () => { editor.close(); $("owns-modal").classList.add("hidden"); };

  // The two buttons that write are off until the line is read.
  function draw(st) {
    $("owns-auto").textContent = st.auto;
    $("owns-manual").value = st.manual;
    $("owns-save").disabled = !st.ready;
    $("owns-clear").disabled = !st.ready;
    $("owns-error").textContent = st.error;
    $("owns-error").classList.toggle("hidden", !st.error);
  }

  function open(ws) {
    $("owns-title").textContent = `What ${ws.name} owns`;
    $("owns-modal").classList.remove("hidden");
    return editor.open(ws.id);
  }

  async function save(manual) {
    if (await editor.save(manual)) close();
  }

  async function call(method, path, body) {
    const r = await fetch(path, { method, headers: { "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(data.error || "HTTP " + r.status);
    return data;
  }

  $("owns-close").onclick = close;
  $("owns-modal").onclick = (e) => { if (e.target.id === "owns-modal") close(); };
  $("owns-save").onclick = () => save($("owns-manual").value);
  $("owns-clear").onclick = () => save("");
  $("owns-manual").addEventListener("keydown", (e) => { if (e.key === "Enter") save($("owns-manual").value); });

  window.ccmuxOwns = { open, save };
})();
