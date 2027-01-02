// threaddevserver.js: what a repo's dev server line shows, with no page in
// it (threaddevserverctl.js draws it). ccmux runs one dev server per repo
// as a unit of its own, for the person and the repo's sessions alike
// (docs/dev-server.md). A state is the daemon's answer to
// GET /v1/workspaces/{id}/dev-server; the lists carry a short form of it
// on each workspace (ws.devServer) while a server is on.
(() => {
  "use strict";

  const LABELS = {
    stopped: "Stopped", starting: "Starting…", running: "Running", stopping: "Stopping…",
    failed: "Failed", unknown: "State unknown", external: "Running in a session",
  };
  const VERBS = { start: "Started", stop: "Stopped", restart: "Restarted" };

  // ago says how long since a time in unix milliseconds.
  function ago(at, now) {
    const min = Math.floor((now - at) / 60000);
    if (min < 1) return "just now";
    if (min < 60) return `${min} min ago`;
    if (min < 48 * 60) return `${Math.floor(min / 60)} h ago`;
    return `${Math.floor(min / 1440)} days ago`;
  }

  // lastText is who changed it last: a person by name, a session as such.
  function lastText(last, now) {
    if (!last || !last.by) return "";
    const who = last.kind === "session" ? `session ${last.by}` : last.by;
    return `${VERBS[last.action] || last.action} by ${who} · ${ago(last.at, now)}`;
  }

  // label is the state in a few words.
  function label(st) {
    if (st.state === "failed") return `Failed (exit ${st.exitCode || 0})`;
    if (st.state === "external" && st.held) return `Running in ${st.held.name}`;
    return LABELS[st.state] || String(st.state || "");
  }

  // places is where the server answers: each port it holds, as the
  // hostname that leads to it when the repo maps one, else as the port.
  function places(st, ws) {
    const byPort = new Map(((ws && ws.hostnames) || []).map((h) => [h.livePort || h.port, h]));
    const held = st.state === "external" && st.held ? [st.held.port] : (st.ports || []);
    return held.map((port) => {
      const h = byPort.get(port);
      return h && h.url ? { text: `${h.name} : ${port}`, url: h.url } : { text: `port ${port}`, url: "" };
    });
  }

  // note is the line under the state: what stands in the way, or what a
  // person should know.
  function note(st) {
    if (st.state === "external" && st.held) return `Started by hand there (port ${st.held.port}). Stop it there, and ccmux can run it.`;
    if (st.held) return `Port ${st.held.port} is held by ${st.held.name}.`;
    if (!st.command && st.state === "stopped" && (!st.why || st.why.startsWith("No dev command"))) {
      return "No dev command set yet. Click Start to ask the main session to detect and start it, or set one manually.";
    }
    if (st.why) return st.why;
    if (st.stale) return "The repo's sandbox changed since it started. Restart to apply.";
    if (st.state === "stopped" && st.wanted) return "It ended by itself.";
    return "";
  }

  // buttons are the actions the state offers, in order.
  function buttons(st) {
    switch (st.state) {
      case "running": case "starting": return ["restart", "stop"];
      case "stopped": case "failed": return ["start"];
      default: return []; // stopping, unknown, and a server a session runs
    }
  }

  // view is the whole line. st is the daemon's answer, null while it is
  // being read, or {error} when the read failed: a failed read is never
  // "stopped".
  function view(st, ws, now) {
    if (!st) return { dot: "unknown", label: "Reading…", command: "", places: [], who: "", note: "", buttons: [], noCommand: false, tail: [], log: false };
    if (st.error) return { dot: "unknown", label: "Could not be read", command: "", places: [], who: "", note: st.error, buttons: [], noCommand: false, tail: [], log: false };
    return {
      dot: st.state === "external" ? "running" : st.state,
      label: label(st),
      command: st.command || "",
      walls: st.walls || "",
      places: places(st, ws),
      who: lastText(st.last, now),
      note: note(st),
      buttons: buttons(st),
      noCommand: !st.command && st.state !== "external",
      tail: st.state === "failed" ? (st.tail || []) : [],
      log: true,
    };
  }

  const BUTTON_LABELS = { start: "Start", stop: "Stop", restart: "Restart" };
  const buttonLabel = (action, st) => (action === "start" && st && st.state === "failed" ? "Start again" : BUTTON_LABELS[action]);

  // menuActions is what a repo's right-click menu offers, from the short
  // state the lists carry: Stop while one is on, else Start.
  function menuActions(ws) {
    const st = (ws && ws.devServer) || null;
    const on = !!st && ["running", "starting", "stopping"].includes(st.state);
    return on ? [{ action: "stop", label: "Stop dev server" }] : [{ action: "start", label: "Start dev server" }];
  }

  // stamp is the part of a workspace the line is read again for: when it
  // differs from the last one seen, the daemon has said something changed.
  const stamp = (ws) => JSON.stringify([(ws && ws.devServer) || null, (ws && ws.devCommand) || "", ((ws && ws.hostnames) || []).map((h) => [h.port, h.livePort || 0, h.heldBy || "", !!h.listening])]);

  const api = { view, label, places, note, buttons, buttonLabel, lastText, ago, menuActions, stamp };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadDevServer = api;
})();
