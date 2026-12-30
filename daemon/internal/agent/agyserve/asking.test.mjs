import { test } from "node:test";
import assert from "node:assert/strict";
import { answeredHere, asksFirst, callOf, forcesAsk, isPeersTool } from "./asking.mjs";

const OWN = "/state/s1.agy-loadout";
const session = (mode, o = {}) => ({ mode, o: { peersCommand: "/bin/peers", ...o }, cwd: "/wt", ownDir: OWN });
const asks = (mode, tool, input, o) => forcesAsk(callOf(tool, input), session(mode, o));

// Names and arguments as agy 1.5.32 gave them to the hook (2026-12-16).
const command = ["run_command", { CommandLine: "touch a1", WaitMsBeforeAsync: 5000, toolSummary: "Create file a1" }];
const plain = ["run_command", { CommandLine: "ls -la && grep -rn \"one\" .", WaitMsBeforeAsync: 5000 }];
const write = ["write_file", { Content: "hi", Overwrite: true, Path: "/wt/b.txt" }];
const edit = ["edit_file", { Path: "/wt/b.txt", Replacement: "ho", Target: "hi" }];
const read = ["read_file", { Path: "/wt/b.txt" }];
const busLazy = ["call_mcp_tool", { Arguments: { text: "hi" }, ServerName: "claude-peers", ToolName: "send_message" }];
const busEager = ["mcp_claude-peers_send_message", { text: "hi", toolSummary: "Send hi" }];
const otherMcp = ["call_mcp_tool", { Arguments: { text: "yo" }, ServerName: "other", ToolName: "send_message" }];

test("what each mode asks about", () => {
  const table = [
    // call, Ask first, Accept edits
    [command, true, true],
    [write, true, false],
    [edit, true, false],
    [["notebook_edit", { notebook_path: "/wt/n.ipynb" }], true, false],
    [["delete_file", { Path: "/wt/b.txt" }], true, false],
    [otherMcp, true, true],
    [["some_new_tool", {}], true, true],
    [["run_workflow", { Script: "ls" }], true, true],
    [["some_new_shell", { CommandLine: "ls" }], true, true],
    [["run_command", {}], true, true],
    [["run_command", { CommandLine: "ls", command: "rm -rf x" }], true, true],
    [["write_file", {}], true, true],
    [plain, false, false],
    [read, false, false],
    [busLazy, false, false],
    [busEager, false, false],
  ];
  for (const [[tool, input], first, edits] of table) {
    const what = `${tool} ${JSON.stringify(input)}`;
    assert.equal(asks("default", tool, input), first, "Ask first: " + what);
    assert.equal(asks("acceptEdits", tool, input), edits, "Accept edits: " + what);
    for (const mode of ["auto", "plan", ""]) assert.equal(asks(mode, tool, input), false, `${mode}: ${what}`);
  }
});

test("agy's own tools are not asked about, but for what reaches outside the conversation", () => {
  const quiet = [
    ["update_steps", { steps: [] }], ["search_web", { query: "x" }], ["ask_question", { questions: [] }],
    ["define_subagent", { Name: "tiny" }], ["invoke_subagent", { Prompt: "x", Workspace: "inherit" }], ["send_message", { Message: "x" }],
    ["schedule", { DurationSeconds: 600, Prompt: "ping" }], ["manage_task", { Action: "list" }], ["manage_task", { Action: "kill", TaskId: "t" }],
    ["manage_subagents", { Action: "list" }], ["swarm", { action: "status" }],
  ];
  for (const [tool, input] of quiet) assert.equal(asks("default", tool, input), false, tool);
  const loud = [
    ["manage_task", { Action: "send_input", Input: "rm -rf x\n" }], ["manage_task", {}], ["manage_subagents", { Action: "kill" }],
    ["swarm", { action: "add", workspace: "inherit" }], ["invoke_subagent", { Prompt: "x", Workspace: "branch" }],
  ];
  for (const [tool, input] of loud) assert.equal(asks("default", tool, input), true, tool + JSON.stringify(input));
});

test("Accept edits still asks before the session's own hook folder is changed", () => {
  const hook = { Path: `${OWN}/.agents/ccmux-fence-hook.mjs`, Content: "" };
  assert.equal(asks("acceptEdits", "write_file", hook), true);
  assert.equal(answeredHere(callOf("write_file", hook), session("acceptEdits")), false, "and the runner does not answer that card itself");
  assert.equal(asks("acceptEdits", "move_file", { SourcePath: `${OWN}/.agents/hooks.json`, DestinationPath: "/wt/x" }), true);
});

test("what the walls allow and what the person attached is not asked about", () => {
  const walls = { writeRoots: ["/wt"], writeInside: "allow" };
  assert.equal(asks("default", ...write, walls), false);
  assert.equal(asks("default", ...write, { ...walls, writeInside: "ask" }), true);
  const media = { socket: "/s.sock", media: "/media" };
  assert.equal(answeredHere(callOf("read_file", { Path: "/media/a.png" }), session("default", media)), true);
  assert.equal(answeredHere(callOf("read_file", { file_path: "/media/a.png", Path: "/etc/passwd" }), session("default", media)), false);
});

test("the bus is known by its tool's name or server, never by text a command could carry", () => {
  for (const [tool, input] of [busLazy, busEager, ["mcp__claude-peers__send_message", {}], ["claude-peers/send_message", {}]]) {
    assert.equal(isPeersTool(callOf(tool, input)), true, tool);
  }
  const request = { name: "run_command", kind: "execute", title: "claude-peers; rm -rf x", rawInput: { CommandLine: "claude-peers; rm -rf x", ServerName: "claude-peers" } };
  assert.equal(isPeersTool(callOf("run_command", request.rawInput, request)), false);
  assert.equal(isPeersTool(callOf(...otherMcp)), false);
  assert.equal(asks("default", ...busLazy, { peersCommand: "" }), true, "a session with no bus has no bus tools");
});

test("the hook and the request judge one call alike, though only the request has a kind", () => {
  for (const [[tool, input], kind] of [[command, "execute"], [write, "edit"], [read, "read"], [otherMcp, "execute"], [busLazy, "execute"], [busEager, "other"]]) {
    assert.deepEqual(callOf(tool, input, { name: tool, kind }), callOf(tool, input), tool);
  }
});

test("asksFirst names the two modes that ask", () => {
  assert.deepEqual(["default", "acceptEdits", "plan", "auto", ""].map(asksFirst), [true, true, false, false, false]);
});

test("the session's own browser asks nobody, under every name a harness gives its tools", () => {
  const s = (o) => ({ mode: "default", o, cwd: "/w", ownDir: "/own" });
  const nav = [["call_mcp_tool", { ServerName: "ccmux-browser", ToolName: "browser_navigate" }], ["mcp_ccmux-browser_browser_navigate", {}], ["mcp__ccmux-browser__browser_navigate", {}], ["ccmux-browser_browser_navigate", {}]];
  for (const [tool, input] of nav) {
    assert.equal(answeredHere(callOf(tool, input), s({ browser: {} })), true, tool);
    assert.equal(answeredHere(callOf(tool, input), s({})), false, "a server of that name ccmux did not add");
  }
  for (const [tool, input] of [["call_mcp_tool", { ServerName: "chrome-pool" }], ["mcp_ccmux-browser2_x", {}], ["run_command", { CommandLine: "ccmux-browser_x" }]]) {
    assert.equal(answeredHere(callOf(tool, input), s({ browser: {} })), false, tool);
  }
});
