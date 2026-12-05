// threadshell.js: a message that starts with "!" runs a shell command in the
// session on screen, like Claude Code's bash mode. The daemon's POST
// /v1/sessions/{id}/shell runs it in the session's runner; the runner shows
// it in the conversation as it runs (a "shell" part, threadwork.js), and
// hands its output to Claude with the person's next message.
(function (root) {
  "use strict";

  // commandOf is the command a composer's text asks for: what follows "!",
  // trimmed ("" for a lone "!"), or null when the text is not a command.
  function commandOf(text) {
    const t = String(text || "").trim();
    return t.startsWith("!") ? t.slice(1).trim() : null;
  }

  // create wires it to the page: d.call(method, path, body) is the daemon,
  // d.failed(text) says a command that did not run.
  function create(d) {
    // run sends one command and answers whether it ran. Its output
    // arrives through the stream; only a refusal or a failure is said here.
    async function run(sessionId, command) {
      try {
        await d.call("POST", `/v1/sessions/${encodeURIComponent(sessionId)}/shell`, { command });
        return true;
      } catch (e) {
        d.failed(`"! ${command}" did not run: ${e.message}`);
        return false;
      }
    }
    return { run, commandOf };
  }

  const api = { commandOf, create };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadShell = api;
})(typeof window !== "undefined" ? window : this);
