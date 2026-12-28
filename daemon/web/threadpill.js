// threadpill.js: the header's settings pill (Model, Advisor, Effort, Mode). Each
// picker is a native select laid over a short label of its choice: the open
// list keeps its full words ("Opus 5.5 (default)", "Settings (Fable)"), the
// closed one reads "Opus 5.5", "Fable". shortLabel is pure, so
// threadpill_test.js drives it.
(function (root) {
  "use strict";

  const PICKERS = ["sdk", "account", "model", "advisor", "effort", "mode"];

  // shortLabel is an option's words as the closed picker shows them; id is
  // the picker's. Effort's Default reads as the level it runs at
  // ("Default (Medium)" closed is "Medium"), as Advisor's "Settings (Fable)"
  // reads "Fable"; the open list says which it is.
  function shortLabel(text, id) {
    const t = String(text || "").replace(/ \(default\)$/, "");
    if (id === "account") return t.replace(/ \([^)]+\)$/, "");
    const level = id === "effort" && /^Default \((.+)\)$/.exec(t);
    if (level) return level[1];
    const m = /^Settings \((.+)\)$/.exec(t);
    if (!m) return t;
    return m[1] === "none" ? "None" : m[1];
  }

  // allOptions flattens direct options and options inside <optgroup> elements.
  function allOptions(select) {
    const out = [];
    for (const c of Array.from(select.children || [])) {
      if (c.tagName === "OPTGROUP") out.push(...Array.from(c.children || []));
      else out.push(c);
    }
    return out;
  }

  // chosen is the select's picked option's words, "" when none is picked.
  function chosen(select) {
    const opt = allOptions(select).find((o) => o.value === select.value);
    return opt ? opt.textContent : "";
  }

  // sync sets every picker's shown label from its pick, and keeps it in step
  // while the person picks (oninput, so the page's own onchange stays its own).
  function sync($) {
    for (const id of PICKERS) {
      const select = $(id), shown = $(id + "-shown");
      if (!select || !shown) continue;
      const draw = () => { shown.textContent = shortLabel(chosen(select), id); };
      select.oninput = draw;
      draw();
    }
  }

  const api = { shortLabel, sync };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadPill = api;
})(typeof window !== "undefined" ? window : this);
