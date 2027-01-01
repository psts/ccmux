// agentchat.js: the two cards a session waits on: a permission to give and a
// question to answer. threadview.js puts them in the conversation and on the
// "Waiting for you" board; an answer goes to the callback as a frame, which
// threadview.js frameAnswer turns into the card route's body.
(() => {
  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  };

  // permissionCard draws one permission request; a click hands the answer
  // frame to answer.
  function permissionCard(req, agent, answer) {
    const card = el("div", "ac-perm");
    card.appendChild(el("div", "ac-perm-text", `${agent} asks to run ${req.permission}: ${(req.patterns || []).join(", ") || "(no pattern)"}`));
    const row = el("div", "ac-perm-actions");
    // "Allow always" only when the card carries a rule to keep (always is
    // non-empty); the sidecar leaves it empty when the SDK says the rule
    // would grant more than this one ask.
    const choices = [["Allow once", "once"]];
    if (req.always && req.always.length) choices.push(["Allow always", "always"]);
    choices.push(["Reject", "reject"]);
    for (const [label, reply] of choices) {
      const b = el("button", "ac-perm-btn " + reply, label);
      b.onclick = () => answer({ t: "permission", id: req.id, reply });
      row.appendChild(b);
    }
    card.appendChild(row);
    return card;
  }

  // questionCard draws one question request; the answer (or the reject)
  // goes to answer as a frame, as permissionCard's does. A single-choice
  // question answers on the tap itself: the options are a vertical list,
  // label and description, full width so a phone can hit them. Several
  // choices (or a free answer) keep an Answer button.
  function questionCard(req, answer) {
    const card = el("div", "ac-perm ac-question");
    const qs = req.questions || [];
    const direct = qs.length === 1 && !qs[0].multiple && !qs[0].custom;
    const pickers = qs.map((q) => questionPicker(card, q, direct ? (label) => answer({ t: "question", id: req.id, answers: [[label]] }) : null));
    const row = el("div", "ac-perm-actions");
    if (!direct) {
      const ok = el("button", "ac-perm-btn once", "Answer");
      ok.onclick = () => answer({ t: "question", id: req.id, answers: pickers.map((p) => p.answers()) });
      row.appendChild(ok);
    }
    const reject = el("button", "ac-perm-btn reject", "Reject");
    reject.onclick = () => answer({ t: "question-reject", id: req.id });
    row.appendChild(reject);
    card.appendChild(row);
    return card;
  }

  // questionPicker renders one question: its options stacked, each with its
  // description. With onPick, a tap answers; otherwise taps toggle (one at a
  // time unless the question allows several) and answers() reads them.
  function questionPicker(card, q, onPick) {
    card.appendChild(el("div", "ac-perm-text", `${q.header ? q.header + ": " : ""}${q.question}`));
    const opts = el("div", "ac-q-options");
    const chosen = new Set();
    const buttons = [];
    for (const o of q.options || []) {
      const b = el("button", "ac-q-opt");
      b.appendChild(el("span", "ac-q-label", o.label));
      if (o.description) b.appendChild(el("span", "ac-q-desc", o.description));
      b.onclick = () => {
        if (onPick) { onPick(o.label); return; }
        if (!q.multiple) { chosen.clear(); buttons.forEach((x) => x.classList.remove("chosen")); }
        if (chosen.has(o.label)) { chosen.delete(o.label); b.classList.remove("chosen"); }
        else { chosen.add(o.label); b.classList.add("chosen"); }
      };
      buttons.push(b);
      opts.appendChild(b);
    }
    card.appendChild(opts);
    let custom = null;
    if (q.custom) {
      custom = el("input", "setting-input ac-q-custom");
      custom.placeholder = "Or type your own answer";
      card.appendChild(custom);
    }
    return { answers: () => { const a = [...chosen]; if (custom && custom.value.trim()) a.push(custom.value.trim()); return a; } };
  }

  window.ccmuxAgentChat = { permissionCard, questionCard };
})();
