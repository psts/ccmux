// ACP form elicitation (elicitation/create) as a ccmux question card, and the
// card's answers back as the form's content.
//
// What `agy acp` 1.5.25 sends for its ask_question tool (seen live,
// 2026-12-06), once the client declares clientCapabilities.elicitation.form:
//   { mode: "form", message: "The agent has 3 questions.", toolCallId,
//     requestedSchema: { type: "object", properties: {
//       q1:       { type: "string", title: "<question>", oneOf: [{ const: "1", title: "Red" }, ...] },
//       q1_other: { type: "string", title: "Other", description: "Optional free-form answer to: <question>" },
//       q2:       { type: "array", title: "<question>", items: { anyOf: [{ const: "1", title: "Apple" }, ...] } },
//       q2_other: { ... } } } }
// It takes back { action: "accept", content: { q1: "1", q2: ["1", "3"], q1_other: "typed" } }
// with any key left out (only q1, only q1_other: both read right), and
// { action: "decline" } as "User Skipped".

// choicesOf is a schema's options as { label, value }: enum, or oneOf/anyOf
// with const and title.
function choicesOf(schema) {
  if (!schema || typeof schema !== "object") return [];
  if (Array.isArray(schema.enum)) return schema.enum.map((v) => ({ label: String(v), value: v }));
  const list = schema.oneOf || schema.anyOf;
  if (!Array.isArray(list)) return [];
  return list.filter((o) => o && o.const !== undefined).map((o) => ({ label: String(o.title || o.const), value: o.const }));
}

// fieldOf is one property of the form as a question: its options, whether
// several may be picked, and the key a typed answer goes to.
function fieldOf(key, prop, keys, message) {
  const multiple = prop.type === "array";
  let choices = choicesOf(multiple ? prop.items : prop);
  if (!choices.length && prop.type === "boolean") choices = [{ label: "Yes", value: true }, { label: "No", value: false }];
  const other = keys.includes(key + "_other") ? key + "_other" : "";
  return {
    key, other, multiple, choices, type: prop.type || "string",
    question: String(prop.title || prop.description || message || key),
  };
}

// fieldsOf reads the form's properties as questions. A "<key>_other" whose
// "<key>" is there too is that question's typed answer, not a question.
function fieldsOf(params) {
  const props = (params && params.requestedSchema && params.requestedSchema.properties) || {};
  const keys = Object.keys(props);
  const message = params && params.message ? String(params.message) : "";
  return keys
    .filter((k) => !(k.endsWith("_other") && keys.includes(k.slice(0, -6))))
    .map((k) => fieldOf(k, props[k] || {}, keys, keys.length === 1 ? message : ""));
}

// typed is a typed answer as the property's own type wants it.
function typed(field, text) {
  if (field.type === "number" || field.type === "integer") {
    const n = Number(text);
    return Number.isFinite(n) ? n : text;
  }
  return text;
}

// fill puts one question's picked labels into the form's content: a label
// that is an option is its value, anything else is typed text (the card's
// own box, or an answer relayed over the bus in free words).
function fill(content, field, picked) {
  const values = [];
  const words = [];
  for (const label of picked) {
    const hit = field.choices.find((c) => c.label === label);
    if (hit) values.push(hit.value);
    else if (String(label).trim()) words.push(String(label).trim());
  }
  if (values.length) content[field.key] = field.multiple ? values : values[0];
  const text = words.join(", ");
  if (!text) return;
  if (field.other) content[field.other] = text;
  else if (!values.length) content[field.key] = field.multiple ? [text] : typed(field, text);
}

// urlCard is a url-mode elicitation: the agent wants the person to open
// a page. The card says where; answering it accepts.
function urlCard(params) {
  const text = [params.message, params.url].filter(Boolean).join("\n");
  return [{ question: text || "Open the page the agent asks for", header: "", options: [{ label: "Done", description: "" }], multiple: false, custom: false }];
}

// cardQuestions is the card's questions for the form's fields.
function cardQuestions(params, url, fields) {
  if (url) return urlCard(params);
  if (!fields.length) return [{ question: String((params && params.message) || "Input needed"), header: "", options: [], multiple: false, custom: true }];
  return fields.map((f) => ({
    question: f.question,
    header: "", // the card prints "header: question", and agy's title is the whole question
    options: f.choices.map((c) => ({ label: c.label, description: "" })),
    multiple: f.multiple,
    custom: !!f.other || !f.choices.length,
  }));
}

// questionFromACP maps an ACP elicitation request onto a ccmux question card.
export function questionFromACP(id, sessionID, params) {
  const url = !!params && params.mode === "url";
  const fields = url ? [] : fieldsOf(params);
  const questions = cardQuestions(params, url, fields);
  const request = { id, sessionID, questions, tool: { messageID: "", callID: String((params && params.toolCallId) || "") } };
  return {
    request,
    keys: fields.map((f) => f.key),
    resolveAnswers(answers) {
      const content = {};
      const first = Array.isArray(answers && answers[0]) ? answers[0] : [];
      if (!fields.length && !url) return { action: "accept", content: { answer: String(first[0] || "") } }; // a form that named no field
      fields.forEach((f, i) => fill(content, f, Array.isArray(answers && answers[i]) ? answers[i] : []));
      return { action: "accept", content };
    },
    reject() {
      return { action: "decline" };
    },
  };
}
