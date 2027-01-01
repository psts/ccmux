// threadpeers.js: what a group's sessions say to each other, read only: the
// history and the live stream of the daemon's peers bus (/v1/peers/*), with
// no page in it. The thread page's "Messages…" draws it
// (threadpeersctl.js), and so does the old page's panel (peers.js). Strictly
// a viewer: nothing here sends.
(function (root) {
  "use strict";

  // How many messages a history read asks for. A read that comes back this
  // full may not reach back to what is on screen.
  const HISTORY_LIMIT = 200;

  // seqOf is a message's number: a live frame carries seq, a history row id.
  const seqOf = (m) => Number(m.seq ?? m.id) || 0;

  // merge puts a history read into the rows on screen by message number: a
  // message that arrived live while the read was in flight is neither lost
  // nor doubled. A row older than the history stays, unless the read came
  // back full: then more may have been sent than it covers, and keeping
  // those rows would draw an unmarked hole between them and the history, so
  // the list becomes what a fresh open shows. Rows with no number keep their
  // order at the end.
  function merge(rows, msgs, limit = HISTORY_LIMIT) {
    const floor = msgs.length >= limit ? Math.min(...msgs.map(seqOf)) : 0;
    const bySeq = new Map();
    for (const m of rows) if (seqOf(m) && seqOf(m) >= floor) bySeq.set(seqOf(m), m);
    for (const m of msgs) bySeq.set(seqOf(m), m);
    return [...bySeq.values()].sort((a, b) => seqOf(a) - seqOf(b)).concat(rows.filter((m) => !seqOf(m)));
  }

  // refusal is a refused read in words. A refusal is not data: taken for an
  // answer it holds no messages, which would read as silence.
  function refusal(status) {
    if (status === 503) return "ccmuxd can't reach the hub right now. The sessions live there, so this list would be wrong.";
    if (status === 401 || status === 403) return "ccmuxd refused this page's read of the peers bus.";
    return "The peers bus answered HTTP " + status + ".";
  }

  const UNREADABLE = "ccmuxd answered, but this page can't read the reply; the page and the daemon may be out of step";

  // create: d.fetch, d.location, d.socket(url) opens a WebSocket, d.later and
  // d.cancel are timers, d.retry a backoff (retry.js), d.changed() draws
  // again, d.warn logs, d.again is how to try a failed open again, and
  // d.members asks for who is on the group's bus too (state.peers).
  function create(d) {
    const st = {
      group: "", // the open group's name, "" while closed
      rows: [], peers: [],
      status: "", // the line in place of the list, or about all of it
      note: "", // a gap the list may have, above it
    };
    let sock = null;
    // Which bus to read and the read-only credential for it. On a hub (or a
    // lone node) bus is "" and the local routes answer; on a member host the
    // sessions have federated onto the hub, so the reads go through this
    // daemon's relay: the local registry there is empty while every session
    // it asks about is somewhere else.
    let viewer = { bus: "", token: "" };
    // Set when the daemon would not tell us which bus to read. The local
    // routes still answer, but on a member host for a registry nobody is in,
    // so an empty result after this is no evidence of silence.
    let busUnknown = false;
    // Bumped by every open, close and history read. A read that lands after
    // any of them writes nothing.
    let gen = 0;
    // The pending redial after a drop. Cleared by close and open: one left
    // from an earlier open would dial for the next one before its first read.
    let redial = null;
    // Whether a history read has worked since this open. Before one, a failed
    // read is the view's error and no stream is opened; after one it is a
    // possible gap, noted above the list.
    let loaded = false;

    function reset(group) {
      d.cancel(redial);
      redial = null;
      gen++;
      if (sock) { const s = sock; sock = null; s.close(); }
      loaded = false;
      Object.assign(st, { group, rows: [], peers: [], note: "", status: group ? "Loading…" : "" });
    }

    async function open(group) {
      reset(group);
      const mine = gen;
      d.retry.ok(); // each opening is a new connection: it counts its own failures
      d.changed();
      await askViewer();
      if (gen !== mine) return; // closed or reopened while we asked
      // History first, then the stream: a first read that fails stays the
      // view's error, with no live rows arriving to hide it.
      if (await refresh()) connect();
    }

    function close() { reset(""); d.changed(); }

    // askViewer asks on every open: a hub can appear or move while the page
    // is loaded.
    async function askViewer() {
      viewer = { bus: "", token: "" };
      busUnknown = false;
      try {
        const r = await d.fetch("/v1/peers/viewer");
        if (!r.ok) throw new Error("HTTP " + r.status);
        const got = await r.json();
        viewer = { bus: got.bus || "", token: got.token || "" };
        // partial: the daemon federates onto a hub but would not give this
        // page a credential for it (the normal answer on a member host), so
        // what follows is the local registry only.
        busUnknown = got.partial === true;
      } catch (e) {
        busUnknown = true;
        d.warn("peers: could not ask which bus to read:", e);
      }
    }

    // readList says which kind a failure is: no answer, a refusal, or an
    // answer this page cannot read.
    async function readList(path) {
      let r;
      const headers = viewer.token ? { Authorization: "Bearer " + viewer.token } : {};
      try { r = await d.fetch(viewer.bus + path, { headers }); } catch (e) {
        throw new Error("Cannot reach ccmuxd at " + d.location.host, { cause: e });
      }
      if (!r.ok) throw new Error(refusal(r.status));
      let got;
      try { got = await r.json(); } catch (e) { throw new Error(UNREADABLE, { cause: e }); }
      if (got === null) return [];
      if (!Array.isArray(got)) throw new Error(UNREADABLE);
      return got;
    }

    async function refresh() {
      if (!st.group) return false;
      const mine = ++gen;
      const q = "group=" + encodeURIComponent(st.group);
      let msgs, peers;
      try {
        [msgs, peers] = await Promise.all([readList("/v1/peers/messages?" + q + "&limit=" + HISTORY_LIMIT), d.members ? readList("/v1/peers?" + q) : []]);
      } catch (e) {
        if (mine === gen) readFailed(e);
        return false;
      }
      if (mine !== gen) return false; // closed, reopened or read again meanwhile
      loaded = true;
      Object.assign(st, { note: "", peers, rows: merge(st.rows, msgs) });
      // Rows on screen do not make an unconfirmed bus confirmed: a member
      // host's own registry usually holds old history from before it joined.
      st.status = busUnknown ? "Couldn't confirm which bus to read, so this may not be the whole picture." : st.rows.length ? "" : "No messages yet.";
      d.changed();
      return true;
    }

    function readFailed(e) {
      d.warn("peers: history read failed:", e, e.cause);
      // Nothing retries a failed open (no stream, so no hello): say the way out.
      if (!loaded) st.status = e.message.replace(/\.$/, "") + ". " + d.again;
      else st.note = "Couldn't read back the history (" + e.message + "). Messages sent while disconnected may be missing; reopen to reload.";
      d.changed();
    }

    function socketURL() {
      const proto = d.location.protocol === "https:" ? "wss" : "ws";
      // A WebSocket takes no headers, so the credential rides the query on
      // this hop, and only through the relay, which strips it: the local
      // route ignores it, and a token in a URL is one more place it can be
      // logged.
      const tok = viewer.bus && viewer.token ? "&viewer_token=" + encodeURIComponent(viewer.token) : "";
      return `${proto}://${d.location.host}${viewer.bus}/v1/peers/ws?mode=listen&group=${encodeURIComponent(st.group)}${tok}`;
    }

    function connect() {
      const ws = d.socket(socketURL());
      sock = ws;
      ws.onopen = () => d.retry.ok();
      ws.onmessage = (ev) => { if (ws === sock) heard(ev.data); };
      ws.onclose = () => {
        if (ws !== sock) return; // superseded or closed
        sock = null;
        redial = d.later(() => { redial = null; if (st.group) connect(); }, d.retry.next());
      };
    }

    function heard(data) {
      let m;
      try { m = JSON.parse(data); } catch (_) { return; }
      // Every hello reads history back and merges it in. The hello is written
      // only after the listener is registered, and the daemon saves a message
      // before it broadcasts it, so nothing falls between that read and the
      // live stream.
      if (m.type === "hello") { refresh(); return; }
      if (m.type !== "message") return;
      if (seqOf(m) && st.rows.some((x) => seqOf(x) === seqOf(m))) return; // read back before its live copy landed
      st.rows = st.rows.concat(m);
      if (!busUnknown) st.status = "";
      d.changed();
    }

    return { open, close, state: st };
  }

  // names maps the bus names of a group's sessions to what the sidebar calls
  // them: label(session, workspace). A session with no name of its own, or
  // one a repo has, is on the bus as <repo folder>-s-<its id's first 8>
  // (manager/runnerpanes.go). Live sessions win a name over ended ones. A
  // name that is none of theirs (a session on another host) is shown as the
  // bus has it.
  function names(sessions, workspaces, label) {
    const byWs = new Map(workspaces.map((w) => [w.id, w]));
    const out = new Map();
    const live = (s) => (s.state === "done" ? 0 : 1);
    for (const s of [...sessions].sort((a, b) => live(a) - live(b))) {
      const ws = byWs.get(s.workspaceId);
      if (!ws) continue;
      const folder = String(ws.repoPath || "").split("/").filter(Boolean).pop() || "";
      out.set(`${folder}-s-${s.id.slice(0, 8)}`, label(s, ws));
      if (s.name) out.set(s.name, label(s, ws));
    }
    return (name) => out.get(name) || name || "";
  }

  const api = { create, merge, names, seqOf, refusal, HISTORY_LIMIT };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadPeers = api;
})(typeof window !== "undefined" ? window : this);
