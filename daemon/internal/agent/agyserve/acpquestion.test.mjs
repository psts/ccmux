import { test } from "node:test";
import assert from "node:assert/strict";
import { questionFromACP } from "./acpquestion.mjs";

// The form agy 1.5.25 sent for one ask_question call with three questions
// (probe, 2026-12-06), word for word but for the session id.
const live = {
  sessionId: "s", toolCallId: "call_5261", mode: "form", message: "The agent has 3 questions.",
  requestedSchema: {
    type: "object",
    properties: {
      q1: { type: "string", title: "What is your favourite colour?", oneOf: [{ const: "1", title: "Red" }, { const: "2", title: "Green" }, { const: "3", title: "Blue" }] },
      q1_other: { type: "string", title: "Other", description: "Optional free-form answer to: What is your favourite colour?" },
      q2: { type: "array", title: "Which fruits do you like?", items: { anyOf: [{ const: "1", title: "Apple" }, { const: "2", title: "Pear" }, { const: "3", title: "Plum" }] } },
      q2_other: { type: "string", title: "Other", description: "Optional free-form answer to: Which fruits do you like?" },
      q3: { type: "string", title: "What is your name?", oneOf: [{ const: "1", title: "Prefer not to say" }] },
      q3_other: { type: "string", title: "Other", description: "Optional free-form answer to: What is your name?" },
    },
  },
};

test("agy's form is one card question per field, its _other the typed answer", () => {
  const q = questionFromACP("abcde", "sess", live);
  assert.equal(q.request.tool.callID, "call_5261");
  assert.deepEqual(q.request.questions.map((x) => [x.question, x.header, x.options.map((o) => o.label), x.multiple, x.custom]), [
    ["What is your favourite colour?", "", ["Red", "Green", "Blue"], false, true],
    ["Which fruits do you like?", "", ["Apple", "Pear", "Plum"], true, true],
    ["What is your name?", "", ["Prefer not to say"], false, true],
  ]);
});

test("labels go back as the form's const values, anything else as _other", () => {
  const q = questionFromACP("abcde", "sess", live);
  assert.deepEqual(q.resolveAnswers([["Green"], ["Apple", "Plum"], ["Pat"]]), {
    action: "accept", content: { q1: "2", q2: ["1", "3"], q3_other: "Pat" },
  });
  assert.deepEqual(q.resolveAnswers([["Green", "teal"], [], []]), { action: "accept", content: { q1: "2", q1_other: "teal" } }, "a pick and a typed word both go");
  assert.deepEqual(q.resolveAnswers([["purple"]]), { action: "accept", content: { q1_other: "purple" } }, "a bus answer in free words is typed text");
  assert.deepEqual(q.reject(), { action: "decline" });
});

test("enum, booleans, a free field and a form with no fields", () => {
  const q = questionFromACP("x", "s", {
    message: "Settings",
    requestedSchema: { properties: {
      mode: { type: "string", enum: ["fast", "slow"] },
      sure: { type: "boolean", title: "Sure?" },
      count: { type: "integer", title: "How many?" },
    } },
  });
  assert.deepEqual(q.request.questions.map((x) => [x.options.map((o) => o.label), x.custom]), [[["fast", "slow"], false], [["Yes", "No"], false], [[], true]]);
  assert.deepEqual(q.resolveAnswers([["slow"], ["No"], ["3"]]), { action: "accept", content: { mode: "slow", sure: false, count: 3 } });
  const bare = questionFromACP("y", "s", { message: "Say something" });
  assert.equal(bare.request.questions[0].question, "Say something");
  assert.deepEqual(bare.resolveAnswers([["hi"]]), { action: "accept", content: { answer: "hi" } });
});

test("a url elicitation shows its page and accepts", () => {
  const q = questionFromACP("u", "s", { mode: "url", message: "Sign in", url: "https://example.com/x" });
  assert.equal(q.request.questions[0].question, "Sign in\nhttps://example.com/x");
  assert.deepEqual(q.resolveAnswers([["Done"]]), { action: "accept", content: {} });
});
