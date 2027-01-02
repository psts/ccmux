import { test } from "node:test";
import assert from "node:assert/strict";
import { callOf } from "./asking.mjs";
import { denied, gate, openCodePermission, parseRules, settle, unplaced } from "./gates.mjs";

const rules = (o = {}) => parseRules(JSON.stringify({
  ...o,
  tools: { read: "allow", glob: "allow", grep: "allow", edit: "allow", bash: "ask", webfetch: "ask", websearch: "ask", task: "allow", skill: "allow", ...o.tools },
}));
const say = (r, tool, input = {}, kind) => gate(callOf(tool, input, { kind }), r, kind);
const run = (r, CommandLine) => say(r, "run_command", { CommandLine });

test("rules that cannot be read stop the start", () => {
  for (const bad of ["", "{}", '{"tools":{"bash":"maybe"}}', "null"]) assert.throws(() => parseRules(bad), undefined, bad);
});

test("a command runs on an allow pattern only when every part of it matches", () => {
  const r = rules({ bashAllow: ["/bin/post.sh", "/bin/post.sh *", "echo *"] });
  for (const ok of ["/bin/post.sh", "/bin/post.sh a 'b c'", "echo a && /bin/post.sh x", "echo a | echo b", "ls -la"]) assert.equal(run(r, ok), "allow", ok);
  for (const no of ["/bin/post.shx", "echo a && touch b", "echo a > b", "echo $(touch b)", "echo $HOME", "echo a\ntouch b", "echo a & touch b", "", "X=1 /bin/post.sh"]) {
    assert.equal(run(r, no), "ask", no);
  }
});

test("a denied command is refused, in a chain, behind a variable, and where it cannot be read", () => {
  const r = rules({ tools: { bash: "allow" }, bashDeny: ["git push", "git push *"] });
  for (const no of ["git push", "ls && git push origin", "A=1 git push -f", "echo $(git push)"]) assert.equal(run(r, no), "deny", no);
  for (const ok of ["git status", "git pushd"]) assert.equal(run(r, ok), "allow", ok);
  assert.equal(run(rules({ tools: { bash: "deny" }, bashAllow: ["ls"] }), "ls"), "deny");
});

test("each tool answers to its kind", () => {
  const r = rules({ tools: { edit: "deny", read: "ask", websearch: "deny" } });
  const table = [
    ["write_file", { Path: "/a" }, "deny"], ["edit_file", { Path: "/a" }, "deny"], ["read_file", { Path: "/a" }, "ask"],
    ["list_directory", {}, "allow"], ["grep_search", {}, "allow"], ["search_web", {}, "deny"], ["read_url_content", {}, "ask"],
    ["invoke_subagent", { Workspace: "inherit" }, "allow"], ["invoke_subagent", { Workspace: "branch" }, ""], ["brand_new", {}, ""], ["ask_question", {}, "allow"],
  ];
  for (const [tool, input, want] of table) assert.equal(say(r, tool, input), want, tool + JSON.stringify(input));
  assert.equal(say(r, "webfetch", { url: "x" }, "fetch"), "ask");
  assert.equal(say(r, "patch", {}, "edit"), "deny");
});

test("a base without sub-agents gets none in a workspace of their own either", () => {
  const table = [
    ["deny", "branch", "deny"], ["deny", "share", "deny"], ["deny", "inherit", "deny"],
    ["ask", "branch", "ask"], ["allow", "branch", ""], ["allow", "inherit", "allow"],
  ];
  for (const [task, Workspace, want] of table) {
    const r = rules({ tools: { task } });
    for (const tool of ["invoke_subagent", "swarm"]) {
      const call = callOf(tool, tool === "swarm" ? { workspace: Workspace } : { Workspace });
      assert.equal(gate(call, r), want, `${task} ${tool} ${Workspace}`);
      assert.equal(denied(call, r) !== "", want === "deny", `${task} ${tool} ${Workspace}`);
    }
  }
});

test("agy's servers follow their own rules, and a deny wins", () => {
  const r = rules({ mcpAllow: ["hq", "kb/read*"], mcpDeny: ["hq/delete"] });
  const lazy = (ServerName, ToolName) => say(r, "call_mcp_tool", { ServerName, ToolName });
  assert.equal(lazy("hq", "send"), "allow");
  assert.equal(lazy("hq", "delete"), "deny");
  assert.equal(lazy("kb", "read_page"), "allow");
  assert.equal(lazy("kb", "write_page"), "");
  assert.equal(say(r, "mcp_hq_send"), "allow");
  assert.equal(say(r, "mcp_hq_delete"), "deny");
  assert.equal(say(r, "mcp__kb__write"), "");
});

test("a tool nobody knows is refused only where something is denied", () => {
  const no = (r, tool, input = {}) => (denied(callOf(tool, input), r) || unplaced(callOf(tool, input), r)) !== "";
  const strict = rules({ tools: { webfetch: "deny" } });
  assert.equal(no(strict, "fetch_page_v2"), true);
  assert.equal(no(strict, "read_url_content"), true);
  for (const tool of ["update_steps", "manage_task", "call_mcp_tool", "run_command", "read_file", "invoke_subagent"]) assert.equal(no(strict, tool), false, tool);
  assert.equal(no(rules(), "fetch_page_v2"), false);
});

test("Plan lets a read through and asks about the rest, whatever the base allows", () => {
  const all = { read: "allow", edit: "allow", bash: "allow", webfetch: "allow", websearch: "ask", task: "allow" };
  const r = rules({ tools: all, bashAllow: ["post *"], mcpAllow: ["hq"] });
  const s = (mode) => ({ mode, o: { peersCommand: "/p", writeInside: "allow", writeRoots: ["/w"] }, cwd: "/w", ownDir: "/own" });
  const cmd = (CommandLine) => ["run_command", { CommandLine }];
  // tool, arguments, the request's kind, then the answer in Plan and in Ask first.
  const table = [
    ["read_file", { Path: "/a" }, "", "allow", "allow"], ["grep_search", {}, "", "allow", "allow"], ["read_url_content", {}, "", "allow", "allow"],
    [...cmd("ls -la"), "", "allow", "allow"], ["search_web", {}, "", "ask", "ask"], ["update_steps", {}, "", "allow", ""],
    ["call_mcp_tool", { ServerName: "claude-peers", ToolName: "send_message" }, "execute", "allow", ""],
    ["invoke_subagent", { Workspace: "inherit" }, "", "allow", "allow"], ["invoke_subagent", { Workspace: "branch" }, "", "ask", ""],
    ["write_file", { Path: "/w/a", Content: "" }, "", "ask", "allow"], ["patch", { path: "/w/a" }, "edit", "ask", "allow"],
    [...cmd("post a"), "", "ask", "allow"], [...cmd("ls > a"), "", "ask", "allow"], ["run_command", {}, "", "ask", "allow"],
    ["call_mcp_tool", { ServerName: "hq", ToolName: "send" }, "execute", "ask", "allow"],
    ["manage_task", { Action: "send_input" }, "", "ask", ""], ["brand_new", {}, "other", "ask", ""],
  ];
  for (const [tool, input, kind, plan, first] of table) {
    const call = callOf(tool, input, { kind });
    assert.equal(settle(call, r, kind, s("plan")), plan, `plan ${tool} ${JSON.stringify(input)}`);
    assert.equal(settle(call, r, kind, s("default")), first, `default ${tool} ${JSON.stringify(input)}`);
  }
  const asks = rules({ tools: { edit: "ask" } });
  const write = callOf("write_file", { Path: "/x", Content: "" });
  assert.deepEqual(["default", "acceptEdits", "auto"].map((m) => settle(write, asks, "", { ...s(m), o: {} })), ["ask", "allow", ""]);
});

test("OpenCode's Plan agent asks where the base allows a change, and a deny stays", () => {
  const r = rules({ tools: { bash: "allow", webfetch: "allow" }, bashDeny: ["git push*"], mcpAllow: ["hq"], mcpDeny: ["hq/delete"] });
  const p = openCodePermission(r, { servers: ["hq", "claude-peers"], free: ["claude-peers"], plan: true });
  assert.deepEqual([p.read, p.webfetch, p.edit, p["hq_*"], p["claude-peers_*"], p.hq_delete], ["allow", "allow", "ask", "ask", "allow", "deny"]);
  assert.deepEqual(p.bash, { "*": "ask", "git push*": "deny" });
  const shut = openCodePermission(rules({ tools: { edit: "deny", bash: "deny" } }), { plan: true });
  assert.deepEqual([shut.edit, shut.bash], ["deny", "deny"]);
});

test("OpenCode's settings: servers ask, then what is allowed, then what is denied", () => {
  const p = openCodePermission(
    rules({ tools: { webfetch: "deny" }, bashAllow: ["ls *"], bashDeny: ["git push*"], mcpAllow: ["h.q", "kb/read"], mcpDeny: ["h.q", "kb/read_all"] }),
    { servers: ["h.q", "kb", "claude-peers"], free: ["claude-peers"] },
  );
  assert.equal(p.webfetch, "deny");
  assert.equal(p.edit, "allow");
  // The allow patterns are this runner's to match: OpenCode lets a redirect through.
  assert.deepEqual(p.bash, { "*": "ask", "git push*": "deny" });
  assert.equal(p["claude-peers_*"], "allow");
  assert.deepEqual(Object.entries(p).slice(-4), [["claude-peers_*", "allow"], ["kb_read", "allow"], ["h_q_*", "deny"], ["kb_read_all", "deny"]]);
  assert.equal(openCodePermission(rules({ tools: { bash: "deny" } })).bash, "deny");
});
