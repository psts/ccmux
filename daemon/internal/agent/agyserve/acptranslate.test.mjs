import { test } from "node:test";
import assert from "node:assert/strict";
import {
  ACPTranscript,
  effortConfigIdFromSessionResult,
  infoFromSessionResult,
  modesFromSessionResult,
  parseCodexModelsCache,
  parseModelsCLI,
  parseOpenCodeModelsCLI,
  permissionFromACP,
  questionFromACP,
  diffFromACP,
  mergeDiffsFromACP,
  acpToCcmuxMode,
  ccmuxToAcpMode,
  ccmuxToCodexMode,
  toolNameOf,
} from "./acptranslate.mjs";

test("parseModelsCLI groups effort suffixes into base models", () => {
  const out = [
    "gemini-4-neon-high             Gemini 4 Neon (High)",
    "gemini-4-neon-xhigh            Gemini 4 Neon (XHigh)",
    "gemini-4-neon-low              Gemini 4 Neon (Low)",
    "gemini-pro-orchestrator-neon   Orchestrator (Neon)",
  ].join("\n");
  const models = parseModelsCLI(out);
  assert.equal(models.length, 2);
  assert.deepEqual(models[0], { value: "gemini-4-neon", name: "Gemini 4 Neon", model: "gemini-4-neon", efforts: ["high", "xhigh", "low"] });
  assert.deepEqual(models[1], { value: "gemini-pro-orchestrator-neon", name: "Orchestrator (Neon)", model: "gemini-pro-orchestrator-neon", efforts: [] });
});

test("infoFromSessionResult reads configOptions models, thought_level, and mode", () => {
  const info = infoFromSessionResult({
    configOptions: [
      { id: "model", currentValue: "gemini-4-neon", options: [{ value: "gemini-4-neon", name: "Gemini 4 Neon" }, { value: "gemini-4-hydrogen", name: "Gemini 4 Hydrogen" }] },
      { id: "thought_level", currentValue: "high", options: [{ value: "low" }, { value: "medium" }, { value: "high" }, { value: "xhigh" }] },
      { id: "mode", currentValue: "accept-edits", options: [{ value: "default" }, { value: "accept-edits" }, { value: "plan" }] },
    ],
  }, "1.5.25");
  assert.equal(info.runtime, "antigravity");
  assert.equal(info.model, "gemini-4-neon");
  assert.equal(info.effort, "high");
  assert.equal(info.permissionMode, "acceptEdits");
  assert.deepEqual(info.models[0].efforts, ["low", "medium", "high", "xhigh"]);
  assert.equal(acpToCcmuxMode("accept-edits"), "acceptEdits");
  assert.equal(ccmuxToAcpMode("acceptEdits"), "accept-edits");
});

test("ACPTranscript streams thoughts, text, tool calls with diffs, plan todos, and context", () => {
  const t = new ACPTranscript("s1", () => 1000);
  const u1 = t.applyUpdate({ sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "Thinking " } });
  const u2 = t.applyUpdate({ sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "more." } });
  assert.equal(u1.events.length, 2);
  assert.equal(u2.events[0].type, "message.part.delta");

  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Hello!" } });
  t.applyUpdate({
    sessionUpdate: "tool_call",
    toolCallId: "tc1",
    kind: "edit",
    title: "Edit main.go",
    status: "in_progress",
    rawInput: { file_path: "main.go" },
  });
  t.applyUpdate({
    sessionUpdate: "tool_call_update",
    toolCallId: "tc1",
    status: "completed",
    content: [{ type: "diff", path: "main.go", oldText: "a\n", newText: "b\nc\n" }],
  });
  const plan = t.applyUpdate({
    sessionUpdate: "plan",
    entries: [{ content: "Step 1", status: "completed" }, { content: "Step 2", status: "in_progress" }],
  });
  assert.equal(plan.events[0].type, "session.todos");
  assert.equal(t.todos.length, 2);

  const usage = t.applyUpdate({ sessionUpdate: "usage_update", used: 250000, size: 1000000 });
  assert.deepEqual(usage.context, { used: 250000, max: 1000000, percent: 25 });

  const msgs = t.messages();
  assert.equal(msgs.length, 1);
  assert.equal(msgs[0].parts.length, 3);
  assert.equal(msgs[0].parts[0].type, "reasoning");
  assert.equal(msgs[0].parts[0].text, "Thinking more.");
  assert.equal(msgs[0].parts[1].type, "text");
  assert.equal(msgs[0].parts[2].type, "tool");
  assert.equal(msgs[0].parts[2].state.status, "completed");
  assert.equal(msgs[0].parts[2].state.diff.added, 2);
  assert.equal(msgs[0].parts[2].state.diff.removed, 1);
  assert.ok(diffFromACP({ path: "x.go", oldText: "old", newText: "new" }));
});

test("permissionFromACP and questionFromACP map card shapes and replies", () => {
  const perm = permissionFromACP("abcde", "s1", {
    toolCall: { toolCallId: "c1", kind: "execute", title: "go test ./...", rawInput: { CommandLine: "go test ./..." } },
    options: [
      { optionId: "opt_once", kind: "allow_once", name: "Allow once" },
      { optionId: "opt_always", kind: "allow_always", name: "Always allow" },
      { optionId: "opt_deny", kind: "reject_once", name: "Deny" },
    ],
  });
  assert.equal(perm.request.permission, "run_command");
  assert.deepEqual(perm.request.always, ["*"]);
  assert.deepEqual(perm.resolveReply("once"), { outcome: { outcome: "selected", optionId: "opt_once" } });
  assert.deepEqual(perm.resolveReply("always"), { outcome: { outcome: "selected", optionId: "opt_always" } });
  assert.deepEqual(perm.resolveReply("reject"), { outcome: { outcome: "selected", optionId: "opt_deny" } });

  const q = questionFromACP("fghij", "s1", {
    message: "Choose one",
    requestedSchema: { properties: { choice: { title: "Pick", enum: ["A", "B"] } } },
  });
  assert.equal(q.request.questions[0].options.length, 2);
  assert.deepEqual(q.resolveAnswers([["B"]]), { action: "accept", content: { choice: "B" } });
  assert.deepEqual(q.reject(), { action: "decline" });
});

test("a card agy was made to ask has no always, and says the whole of what would run", () => {
  // The options and shapes of a forced request on agy 1.5.32.
  const options = [{ optionId: "allow", name: "Allow", kind: "allow_once" }, { optionId: "deny", name: "Deny", kind: "reject_once" }];
  const ask = (toolCall) => permissionFromACP("abcde", "s1", { toolCall, options });
  const line = "touch x\nrm -rf y";
  const card = ask({ name: "run_command", kind: "execute", title: "touch x", rawInput: { CommandLine: line } });
  assert.deepEqual(card.request.always, []);
  assert.deepEqual(card.request.patterns, [line]);
  assert.deepEqual(card.resolveReply("always"), { outcome: { outcome: "selected", optionId: "allow" } });
  assert.deepEqual(card.resolveReply("reject"), { outcome: { outcome: "selected", optionId: "deny" } });
  const long = ask({ name: "run_command", rawInput: { CommandLine: "x".repeat(2500) } }).request.patterns[0];
  assert.match(long, /500 more characters/);
  const mcp = ask({ name: "call_mcp_tool", kind: "execute", title: "MCP Tool send_message", rawInput: { Arguments: { text: "yo" }, ServerName: "other", ToolName: "send_message" } });
  assert.deepEqual(mcp.request.patterns, ['other: send_message {"text":"yo"}']);
  const eager = ask({ name: "mcp_other_send", kind: "other", title: "Run mcp_other_send", rawInput: { text: "yo" } });
  assert.deepEqual(eager.request.patterns, ['mcp_other_send {"text":"yo"}']);
  assert.deepEqual(ask({ name: "write_file", kind: "edit", title: "File b.txt", rawInput: { Path: "/wt/b.txt" } }).request.patterns, ["File b.txt"]);
});

test("toolNameOf reads agy's own name first, then the kind, then the title", () => {
  assert.equal(toolNameOf({ name: "invoke_subagent", kind: "other", title: "Run invoke_subagent" }), "invoke_subagent");
  assert.equal(toolNameOf({ name: "write_file", kind: "edit", title: "Edit a.go" }), "write_file");
  assert.equal(toolNameOf({ kind: "execute", title: "go test ./..." }), "run_command");
  assert.equal(toolNameOf({ kind: "other", title: "ask_question" }), "ask_question");
  assert.equal(toolNameOf({ kind: "other", title: "Run something", rawInput: { CommandLine: "ls" } }), "run_command");
  assert.equal(toolNameOf(null), "tool");
});

test("a transcript names agy's tool calls by their own names", () => {
  const t = new ACPTranscript("s1", () => 1000);
  t.applyUpdate({ sessionUpdate: "tool_call", toolCallId: "c1", name: "invoke_subagent", kind: "other", title: "Run invoke_subagent", status: "in_progress", rawInput: { Role: "Lister" } });
  assert.equal(t.messages()[0].parts[0].tool, "invoke_subagent");
});

test("ACPTranscript serialize and restore round-trips turns, tools, diffs, images, notes, todos, and seq", () => {
  const media = { put: () => "img-1.png" };
  const t = new ACPTranscript("s1", () => 1000, media);
  t.userTurn("please edit main.go", "u-1", [{ mime: "image/png", name: "shot.png" }]);
  t.applyUpdate({ sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "Checking file" } });
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Editing now." } });
  t.applyUpdate({
    sessionUpdate: "tool_call",
    toolCallId: "tc-edit",
    kind: "edit",
    title: "Edit main.go",
    status: "in_progress",
    rawInput: { file_path: "main.go" },
  });
  t.applyUpdate({
    sessionUpdate: "tool_call_update",
    toolCallId: "tc-edit",
    status: "completed",
    content: [
      { type: "diff", path: "main.go", oldText: "a\n", newText: "b\n" },
      { type: "content", content: { type: "image", data: "AAAA", mimeType: "image/png" } },
    ],
  });
  t.note("read-only warning", "warning");
  t.applyUpdate({ sessionUpdate: "plan", entries: [{ content: "Edit file", status: "completed" }] });
  t.endAssistantTurn();

  const saved = t.serialize("acp-sess-1");
  const restored = new ACPTranscript("s1", () => 2000, media);
  assert.equal(restored.restore(saved, "acp-sess-1"), true);
  assert.deepEqual(restored.messages(), t.messages());
  assert.deepEqual(restored.todos, t.todos);
  assert.equal(restored.seq, t.seq);

  // Rebuilt byCall lets a subsequent update modify an existing tool call in place.
  restored.applyUpdate({ sessionUpdate: "tool_call_update", toolCallId: "tc-edit", status: "failed", rawOutput: "boom" });
  const toolPart = restored.messages()[1].parts.find((p) => p.type === "tool");
  assert.equal(toolPart.state.status, "error");
  assert.equal(toolPart.state.error, "boom");

  // Subsequent turns continue seq without colliding with restored IDs.
  const prevSeq = restored.seq;
  restored.userTurn("next question");
  restored.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Next answer." } });
  assert.ok(restored.seq > prevSeq);
  const ids = restored.messages().map((m) => m.info.id);
  assert.equal(new Set(ids).size, ids.length);
});

test("ACPTranscript restore rejects invalid, wrong-version, or mismatched-session data cleanly", () => {
  const t = new ACPTranscript("s1", () => 1000);
  t.userTurn("keep me", "u-keep");
  const before = t.messages();

  assert.equal(t.restore(null, "acp-1"), false);
  assert.equal(t.restore({}, "acp-1"), false);
  assert.equal(t.restore({ version: 99, acpSessionId: "acp-1", seq: 1, turns: [] }, "acp-1"), false);
  assert.equal(t.restore({ version: 1, acpSessionId: "acp-other", seq: 1, turns: [] }, "acp-1"), false);
  assert.equal(t.restore({ version: 1, acpSessionId: "acp-1", seq: 1, turns: [{ bad: true }] }, "acp-1"), false);
  assert.deepEqual(t.messages(), before, "failed restore must not mutate existing transcript");
});

test("mergeDiffsFromACP combines multiple diff hunks and ACPTranscript merges multi-hunk edit_file updates", () => {
  const merged = mergeDiffsFromACP([
    { type: "diff", path: "a.go", oldText: "old1\n", newText: "new1\nnew2\n" },
    { type: "diff", path: "a.go", oldText: "old2\n", newText: "new3\n" },
  ]);
  assert.equal(merged.path, "a.go");
  assert.equal(merged.added, 3);
  assert.equal(merged.removed, 2);
  assert.equal(merged.hunks.length, 2);

  const t = new ACPTranscript("s1", () => 1000);
  t.applyUpdate({ sessionUpdate: "tool_call", toolCallId: "e1", name: "edit_file", status: "in_progress" });
  t.applyUpdate({
    sessionUpdate: "tool_call_update",
    toolCallId: "e1",
    status: "completed",
    content: [
      { type: "diff", path: "a.go", oldText: "x\n", newText: "y\n" },
      { type: "diff", path: "a.go", oldText: "p\n", newText: "q\nr\n" },
    ],
  });
  const diff = t.messages()[0].parts[0].state.diff;
  assert.equal(diff.hunks.length, 2);
  assert.equal(diff.added, 3);
  assert.equal(diff.removed, 2);
});

test("ccmuxToAcpMode uses real auto mode when advertised, and ACPTranscript tracks acpMessageId and session_info_update", () => {
  assert.equal(ccmuxToAcpMode("auto", ["default", "accept-edits", "auto", "plan"]), "auto");
  assert.equal(ccmuxToAcpMode("auto", ["default", "accept-edits", "plan"]), "accept-edits");
  assert.deepEqual(modesFromSessionResult({ modes: { availableModes: [{ id: "default" }, { id: "auto" }] } }), ["default", "auto"]);

  const t = new ACPTranscript("s1", () => 1000);
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", messageId: "step-4", content: { type: "text", text: "Hi" } });
  assert.equal(t.messages()[0].info.acpMessageId, "step-4");
  const titleUpd = t.applyUpdate({ sessionUpdate: "session_info_update", title: "Auto Title" });
  assert.deepEqual(titleUpd.infoPatch, { title: "Auto Title" });
});

test("ACPTranscript stamps each text part with its own time and preserves it across cache restore", () => {
  let clock = 1000;
  const t = new ACPTranscript("s1", () => clock);
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Scheduled the check" } });
  clock = 2000;
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: " for morning." } });
  clock = 3000;
  t.applyUpdate({ sessionUpdate: "tool_call", toolCallId: "c1", name: "schedule", status: "completed" });
  clock = 36000000;
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Morning check-in." } });

  const texts = t.messages()[0].parts.filter((p) => p.type === "text");
  assert.equal(texts.length, 2);
  assert.equal(texts[0].at, 1000, "delta chunks keep the first chunk's timestamp");
  assert.equal(texts[1].at, 36000000, "later text part in the same open turn gets its own timestamp");

  const restored = new ACPTranscript("s2", () => 99999999);
  assert.equal(restored.restore(t.serialize("acp-1"), "acp-1"), true);
  assert.deepEqual(restored.messages()[0].parts.filter((p) => p.type === "text").map((p) => p.at), [1000, 36000000]);
});

test("parseOpenCodeModelsCLI prioritizes opencode/* free models and keeps verbatim slugs", () => {
  const out = [
    "",
    "Not a model header",
    "openai/gpt-6-sol",
    "openai/gpt-5.6-max",
    "opencode/flint-v1.1-free",
    "opencode/big-pickle",
    "opencode/deepseek-v4.1-flash-free",
    "opencode/deepseek-v4.1-flash-free",
    "anthropic/claude-opus-4-6",
  ].join("\n");
  const models = parseOpenCodeModelsCLI(out);
  assert.deepEqual(models.map((m) => m.value), [
    "opencode/deepseek-v4.1-flash-free",
    "opencode/big-pickle",
    "opencode/flint-v1.1-free",
    "anthropic/claude-opus-4-6",
    "openai/gpt-5.6-max",
    "openai/gpt-6-sol",
  ]);
  assert.deepEqual(models[0], {
    value: "opencode/deepseek-v4.1-flash-free",
    name: "opencode/deepseek-v4.1-flash-free",
    model: "opencode/deepseek-v4.1-flash-free",
  });
});

test("infoFromSessionResult and effortConfigIdFromSessionResult handle opencode verbatim models and effort id", () => {
  const res = {
    configOptions: [
      { id: "model", category: "model", currentValue: "openai/gpt-5.6-max", options: [{ value: "openai/gpt-5.6-max", name: "GPT 5.6 Max" }] },
      { id: "effort", category: "thought_level", currentValue: "high", options: [{ value: "low" }, { value: "high" }, { value: "max" }, { value: "default" }] },
      { id: "mode", category: "mode", currentValue: "build", options: [{ value: "build" }, { value: "plan" }] },
    ],
  };
  assert.equal(effortConfigIdFromSessionResult(res), "effort");
  assert.equal(effortConfigIdFromSessionResult({ configOptions: [] }), "thought_level");

  const info = infoFromSessionResult(res, "2.2.5", "opencode");
  assert.equal(info.runtime, "opencode");
  assert.equal(info.opencodeVersion, "2.2.5");
  assert.equal(info.agyVersion, undefined);
  assert.equal(info.model, "openai/gpt-5.6-max");
  assert.equal(info.effort, "high");
  assert.deepEqual(info.models[0].efforts, ["low", "high", "max", "default"]);

  // Legacy models.availableModels path must also keep opencode slugs ending in -max intact.
  const legacy = infoFromSessionResult({
    models: {
      currentModelId: "openai/gpt-5.6-max",
      availableModels: [{ modelId: "openai/gpt-5.6-max", name: "GPT 5.6 Max" }],
    },
  }, "2.2.5", "opencode");
  assert.equal(legacy.model, "openai/gpt-5.6-max");
  assert.equal(legacy.models[0].value, "openai/gpt-5.6-max");
});

test("permissionFromACP with noAlways never binds allowOnce to always-allow option shapes", () => {
  const baseParams = { toolCall: { toolCallId: "tc-1", kind: "execute", title: "bash", rawInput: { command: "ls" } } };

  // Truthy non-always kind with always in optionId must not slip past isAlwaysOption.
  const c1 = permissionFromACP("p1", "s1", {
    ...baseParams,
    options: [
      { optionId: "allow_always", kind: "allow" },
      { optionId: "reject1", kind: "reject_once" },
    ],
  }, { noAlways: true });
  assert.deepEqual(c1.request.always, []);
  assert.deepEqual(c1.resolveReply("once"), { outcome: { outcome: "selected", optionId: "reject1" } });

  // Omitted kind with always in optionId must not bind allowOnce.
  const c2 = permissionFromACP("p2", "s1", {
    ...baseParams,
    options: [
      { optionId: "allow_always" },
      { optionId: "reject1", kind: "reject_once" },
    ],
  }, { noAlways: true });
  assert.deepEqual(c2.resolveReply("once"), { outcome: { outcome: "selected", optionId: "reject1" } });

  // Always in option name with generic kind/optionId must not bind allowOnce.
  const c3 = permissionFromACP("p3", "s1", {
    ...baseParams,
    options: [
      { optionId: "allow1", kind: "allow", name: "Always allow" },
      { optionId: "reject1", kind: "reject_once" },
    ],
  }, { noAlways: true });
  assert.deepEqual(c3.resolveReply("once"), { outcome: { outcome: "selected", optionId: "reject1" } });

  // Always-only payload with no reject_once cancels instead of selecting allow_always.
  const c4 = permissionFromACP("p4", "s1", {
    ...baseParams,
    options: [{ optionId: "always1", kind: "allow_always" }],
  }, { noAlways: true });
  assert.deepEqual(c4.resolveReply("once"), { outcome: { outcome: "cancelled" } });

  // Non-always custom allow option still works for allowOnce fallback.
  const c5 = permissionFromACP("p5", "s1", {
    ...baseParams,
    options: [
      { optionId: "allow_once_custom", kind: "allow" },
      { optionId: "reject1", kind: "reject_once" },
    ],
  }, { noAlways: true });
  assert.deepEqual(c5.resolveReply("once"), { outcome: { outcome: "selected", optionId: "allow_once_custom" } });
});

test("parseCodexModelsCache filters hidden models, reads reasoning levels, and falls back on missing/invalid JSON", () => {
  const raw = JSON.stringify({
    models: [
      {
        slug: "gpt-6-astra",
        display_name: "GPT-6-Astra",
        visibility: "list",
        supported_reasoning_levels: [{ effort: "low" }, { effort: "medium" }, { effort: "high" }, { effort: "ultra" }],
      },
      { slug: "internal-hidden", display_name: "Hidden", visibility: "hide" },
      { slug: "gpt-6-astra", display_name: "Duplicate", visibility: "list" },
      { slug: "gpt-5.5", visibility: "list", supported_reasoning_levels: [] },
    ],
  });
  const models = parseCodexModelsCache(raw);
  assert.deepEqual(models, [
    { value: "gpt-6-astra", name: "GPT-6-Astra", model: "gpt-6-astra", efforts: ["low", "medium", "high", "ultra"] },
    { value: "gpt-5.5", name: "gpt-5.5", model: "gpt-5.5" },
  ]);

  for (const bad of ["", "{bad", JSON.stringify({ models: [{ slug: "h", visibility: "hide" }] })]) {
    const fb = parseCodexModelsCache(bad);
    assert.ok(fb.length >= 7);
    assert.equal(fb[0].value, "gpt-6-astra");
    assert.equal(fb[fb.length - 1].value, "gpt-5.5");
  }
});

test("infoFromSessionResult and mode helpers support codex runtime", () => {
  const info = infoFromSessionResult({
    configOptions: [
      {
        id: "model", category: "model", currentValue: "gpt-6-astra-max",
        options: [{ value: "gpt-6-astra-max", name: "GPT-6-Astra Max" }, { value: "gpt-5.6-sol", name: "GPT-5.6-Sol" }],
      },
      { id: "thought_level", category: "thought_level", currentValue: "ultra", options: [{ value: "low" }, { value: "medium" }, { value: "high" }, { value: "ultra" }] },
      { id: "mode", category: "mode", currentValue: "agent-full-access", options: [{ value: "read-only" }, { value: "workspace-write" }, { value: "agent" }, { value: "agent-full-access" }] },
    ],
  }, "2.18.0", "codex");
  assert.equal(info.runtime, "codex");
  assert.equal(info.codexVersion, "2.18.0");
  assert.equal(info.model, "gpt-6-astra-max");
  assert.equal(info.effort, "ultra");
  assert.equal(info.permissionMode, "auto");
  assert.deepEqual(info.models[0].efforts, ["low", "medium", "high", "ultra"]);

  assert.equal(acpToCcmuxMode("read-only"), "plan");
  assert.equal(acpToCcmuxMode("workspace-write"), "default");
  assert.equal(acpToCcmuxMode("agent"), "auto");
  assert.equal(acpToCcmuxMode("agent-full-access"), "auto");
  assert.equal(acpToCcmuxMode("external-sandbox"), "auto");

  assert.equal(ccmuxToCodexMode("plan"), "read-only");
  assert.equal(ccmuxToCodexMode("default"), "workspace-write");
  assert.equal(ccmuxToCodexMode("acceptEdits"), "workspace-write");
  assert.equal(ccmuxToCodexMode("auto"), "agent");
  assert.equal(ccmuxToCodexMode("auto", { externalSandbox: true }), "agent-full-access");
  assert.equal(ccmuxToCodexMode("auto", { autoApprove: true }), "agent-full-access");
  assert.equal(ccmuxToCodexMode("auto", { externalSandbox: true, hasFence: true }), "workspace-write");
  assert.equal(ccmuxToCodexMode("plan", { hasFence: true }), "read-only");
  assert.equal(ccmuxToCodexMode("auto", { externalSandbox: true, availableModes: ["read-only", "workspace-write", "agent"] }), "agent");
  assert.equal(ccmuxToCodexMode("auto", { externalSandbox: false, availableModes: ["read-only", "agent-full-access"] }), "agent-full-access");
  assert.equal(ccmuxToCodexMode("auto", { availableModes: ["read-only", "workspace-write"] }), "workspace-write");

  const warnings = [];
  const fb = parseCodexModelsCache("{bad json", (w) => warnings.push(w));
  assert.ok(fb.length >= 5 && warnings.length === 1 && /not valid JSON/.test(warnings[0]));

  const cardCmd = permissionFromACP("p1", "s1", {
    toolCall: { toolCallId: "t1", name: "exec_command", rawInput: { cmd: "git status && echo line2" } },
    options: [{ optionId: "a1", kind: "allow_once" }, { optionId: "a2", kind: "allow_always" }],
  }, { noAlways: true });
  assert.equal(cardCmd.request.patterns[0], "git status && echo line2");
  assert.deepEqual(cardCmd.request.always, []);
  const cardArr = permissionFromACP("p2", "s1", {
    toolCall: { toolCallId: "t2", name: "shell_command", rawInput: { command: ["bash", "-lc", "ls -la"] } },
    options: [{ optionId: "a1", kind: "allow_once" }],
  });
  assert.equal(cardArr.request.patterns[0], "bash -lc ls -la");
});
