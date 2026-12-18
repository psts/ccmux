// threaddash.js: pure formatting and state helpers for the 2-column Repo
// Dashboard, Dashboard doc actions, and the + Co-worker modal.
// DOM and requests live in threaddashctl.js; threaddash_test.js tests this
// module directly without a browser.
(function (root) {
  "use strict";
  const node = typeof module !== "undefined" && module.exports;
  const Model = node ? require("./threadmodel.js") : root.ccmuxThreadModel;

  const STATUS_CLASSES = { active: "active", draft: "draft", done: "done" };
  const SOURCE_LABELS = { brain: "agy brain", plans: "Claude plan", scratchpad: "scratchpad" };

  // folderSubtitle names where the repo's shared docs live.
  function folderSubtitle(repoName, tracked) {
    return tracked ? `${repoName || "repo"}/docs/ (tracked in git)` : ".ccmux/docs/ (excluded from git)";
  }

  function emptyDocsText(tracked) {
    return `No docs saved yet. Any co-worker can write .md files to ${tracked ? "docs/" : ".ccmux/docs/"}.`;
  }

  // statusBadge returns { text, cls } for a doc's frontmatter status, or null.
  function statusBadge(status) {
    const raw = String(status || "").trim();
    if (!raw) return null;
    const key = raw.toLowerCase();
    return { text: raw, cls: STATUS_CLASSES[key] || "" };
  }

  // docMeta formats a saved doc's metadata line for the Dashboard and reader.
  function docMeta(doc, now, agoFn) {
    const ago = agoFn || Model.ago;
    const ts = doc.updated || doc.modifiedAt || 0;
    const when = ago(ts, now);
    const author = String(doc.author || "").trim();
    return {
      badge: statusBadge(doc.status),
      tracked: !!doc.tracked,
      byline: author ? `${author} · ${when}` : when,
    };
  }

  // recentMeta formats an unsaved session doc's source and relative age.
  function recentMeta(item, now, agoFn) {
    const ago = agoFn || Model.ago;
    const src = SOURCE_LABELS[item.source] || item.source || "session";
    return item.modifiedAt ? `${src} · ${ago(item.modifiedAt, now)}` : src;
  }

  // docRelPath turns a repo doc's full path into a repo-relative path for
  // prompts (e.g. ".ccmux/docs/plan.md" or "docs/plan.md").
  function docRelPath(doc, repoPath) {
    const full = String((doc && doc.path) || "");
    const rootDir = String(repoPath || "").replace(/\/+$/, "");
    if (rootDir && full.startsWith(rootDir + "/")) return full.slice(rootDir.length + 1);
    if (doc && doc.name) return (doc.tracked ? "docs/" : ".ccmux/docs/") + doc.name;
    return full;
  }

  function reviewPrompt(doc, repoPath) {
    return `Review ${docRelPath(doc, repoPath)} and share your thoughts.`;
  }

  function taskTodoText(doc, repoPath) {
    const rel = docRelPath(doc, repoPath);
    const title = String((doc && doc.title) || (doc && doc.name) || "").trim();
    return title ? `Implement ${title} (${rel})` : `Implement plan in ${rel}`;
  }

  // reviewTargets lists the co-worker/lead sessions of repo r that can review
  // a doc, or a draft Claude lead when the repo has no live session yet.
  function reviewTargets(r, ws) {
    if (!r) return [];
    const out = [];
    if (r.lead) {
      out.push({ id: r.lead.id, label: Model.tabLabel(r.lead, ws), draft: false, session: r.lead });
    }
    for (const t of (r.threads || []).filter((x) => x.session.kind === "coworker")) {
      out.push({ id: t.session.id, label: Model.tabLabel(t.session, ws), draft: false, session: t.session });
    }
    if (!out.length) {
      out.push({ id: "lead-draft", label: "Claude", draft: true, session: null });
    }
    return out;
  }

  // pickReviewer chooses the default co-worker to ask for a review: prefer a
  // co-worker who is not the doc's author, falling back to the first target.
  function pickReviewer(targets, author) {
    if (!targets || !targets.length) return null;
    const who = String(author || "").trim().toLowerCase();
    if (who && targets.length > 1) {
      const other = targets.find((t) => {
        const lbl = t.label.toLowerCase();
        const tag = t.session ? Model.harnessTag(t.session.sdk) : "claude";
        return !who.includes(lbl) && !who.includes(tag);
      });
      if (other) return other;
    }
    return targets[0];
  }

  // defaultCoworkerForm returns initial field values and options for the
  // "+ Co-worker" modal given the repo's live sessions and daemon SDK catalog.
  function defaultCoworkerForm(sessions, sdks) {
    const raw = Array.isArray(sdks) && sdks.length
      ? sdks.filter((s) => s.available !== false).map((s) => ({ value: s.id, label: s.name || s.id }))
      : Model.SDKS.map((s) => ({ value: s.value, label: s.label }));
    const options = raw.length ? raw : Model.SDKS.map((s) => ({ value: s.value, label: s.label }));
    const hasAgy = (sessions || []).some((s) => s.state !== "done" && (
      String(s.title || "").toLowerCase() === "agy" ||
      String(s.name || "").toLowerCase().endsWith("-agy") ||
      s.sdk === "antigravity"
    ));
    const canAgy = options.some((o) => o.value === "antigravity");
    const sdk = canAgy && !hasAgy ? "antigravity" : options[0].value;
    const name = sdk === "antigravity" && !hasAgy ? "agy" : "";
    const mv = Model.modelView({ sdk, model: Model.defaultModelForSDK(sdk, sdks) }, null, sdks);
    return { name, sdk, sdks: options, models: mv.options, model: mv.wanted };
  }

  function sortDocs(docs) {
    return (docs || []).slice().sort((a, b) => {
      const au = a.updated || a.modifiedAt || 0;
      const bu = b.updated || b.modifiedAt || 0;
      if (au !== bu) return bu - au;
      return String(a.name || "").localeCompare(String(b.name || ""));
    });
  }

  // Pure state reducers for docs mutations (used by controller & tests).
  function applySettingsUpdate(state, res) {
    return {
      ...state,
      dir: res && res.dir !== undefined ? res.dir : state.dir,
      tracked: !!(res && res.tracked),
    };
  }

  function applyPromote(state, doc, sourcePath) {
    const rest = (state.docs || []).filter((d) => d.name !== doc.name);
    const docs = sortDocs([doc, ...rest]);
    const recent = (state.recent || []).filter((r) => r.path !== sourcePath);
    return { ...state, docs, recent };
  }

  function applyDelete(state, name) {
    return { ...state, docs: (state.docs || []).filter((d) => d.name !== name) };
  }

  function plannerOf(sessions, wsId) {
    return (sessions || []).find((s) => s.workspaceId === wsId && s.kind === "planner" && s.state !== "done") || null;
  }

  const api = {
    folderSubtitle, emptyDocsText, statusBadge, docMeta, recentMeta, docRelPath,
    reviewPrompt, taskTodoText, reviewTargets, pickReviewer, defaultCoworkerForm,
    sortDocs, applySettingsUpdate, applyPromote, applyDelete, plannerOf,
  };
  if (node) module.exports = api;
  else root.ccmuxThreadDash = api;
})(typeof window !== "undefined" ? window : this);
