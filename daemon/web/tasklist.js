// tasklist.js: how the task queue reads on screen, as plain functions over
// the daemon's GET /v1/tasks answer, so tasklist_test.js can drive them
// without a browser. taskview.js owns the DOM and the daemon calls. What a task
// may do next (its moves, editable, removable) comes from the daemon with
// each task: the rules live in daemon/internal/taskq and are not copied here.
(function (root) {
  "use strict";

  // The lists in the order the page shows them: what needs a person first,
  // then what is moving, then the queue, then history.
  const SECTIONS = [
    ["needs_you", "Needs you"],
    ["merge_failed", "Merge failed"],
    ["ready_to_merge", "Ready to merge"],
    ["merging", "Merging"],
    ["running", "Running"],
    ["waiting", "Waiting"],
    ["planning", "Planning"],
    ["done", "Done"],
    ["cancelled", "Cancelled"],
  ];

  // The words a move button carries, by the status it moves to.
  const MOVE_LABELS = {
    waiting: "Ready to run", planning: "Back to planning", cancelled: "Cancel",
    done: "Mark merged", ready_to_merge: "Try merge again",
  };

  const partsOf = (t) => t.parts || [];

  // sections splits the tasks by status, keeping those with a part in repo
  // when repo is set, and drops the empty lists. Done reads newest first and
  // Waiting next-to-start first (SORTS); the rest keep queue order.
  function sections(tasks, repo) {
    const out = [];
    for (const [key, title] of SECTIONS) {
      const list = tasks.filter((t) => t.status === key && (!repo || partsOf(t).some((p) => p.repo === repo)));
      if (SORTS[key]) SORTS[key](list);
      if (list.length) out.push({ key, title, tasks: list });
    }
    return out;
  }

  // place is a waiting task's place in line from the daemon's ahead (the
  // unfinished tasks it waits on, taskq.Ahead): -1, held until a person
  // acts, goes last. The daemon's ↑/↓ trade within one place in line, so
  // they move the row next to it in this order.
  const place = (t) => (t.ahead >= 0 ? t.ahead : Infinity);

  // Array.prototype.sort is stable, so ties keep queue order.
  const SORTS = {
    done: (list) => list.sort((a, b) => (b.finishedAt || 0) - (a.finishedAt || 0)),
    waiting: (list) => list.sort((a, b) => (place(a) === place(b) ? 0 : place(a) - place(b))),
  };

  // repos lists the repos that have a part in any task, by name.
  function repos(tasks) {
    return [...new Set(tasks.flatMap((t) => partsOf(t).map((p) => p.repo)))].sort();
  }

  // PART_WORDS are a part's statuses as the page says them.
  const PART_WORDS = { pending: "not started", running: "working", needs_you: "needs you", ready: "done", failed: "failed" };
  function partWord(status) { return PART_WORDS[status] || status; }

  // builtWith says what a part's builder is started with (taskq.Run): for a
  // part yet to start, what the daemon resolved it would start with now
  // (willRun: its own pick, the Settings -> Tasks mode, its filer);
  // otherwise the SDK, model and effort saved on the part. "" for a part
  // from before parts had them.
  const SDK_LABELS = { antigravity: "Antigravity", opencode: "OpenCode", codex: "Codex" };
  function builtWith(part) {
    const run = part.willRun || part;
    const sdkLabel = SDK_LABELS[run.sdk] || "";
    const parts = [];
    if (sdkLabel) parts.push(sdkLabel);
    if (run.model) parts.push(run.model);
    if (run.effort && (run.model || sdkLabel)) parts.push(`${run.effort} effort`);
    return parts.join(" · ");
  }

  // summary is the sidebar row's line: what runs, merges, waits and
  // finished, and how many need a person (the row's highlighted count). A
  // built feature merges on its own, so it is no person's job, but it keeps
  // its window's slot until it is merged: without "merging" a row would read
  // "2 waiting" with nothing at work while the checks run.
  function summary(counts) {
    const c = counts || {};
    const running = c.running || 0;
    const merging = (c.ready_to_merge || 0) + (c.merging || 0);
    const waiting = c.waiting || 0;
    const done = c.done || 0;
    const parts = [];
    if (running) parts.push(`${running} running`);
    if (merging) parts.push(`${merging} merging`);
    if (waiting) parts.push(`${waiting} waiting`);
    if (done) parts.push(`${done} done`);
    // merge_stuck: built ones whose merge waits on a repo's folder long
    // enough to ask a person (the daemon counts them).
    return {
      text: parts.join(" · "),
      alert: (c.needs_you || 0) + (c.merge_failed || 0) + (c.merge_stuck || 0),
      running,
      merging,
      active: running + merging,
      waiting,
      done,
    };
  }

  // waitsOn says what a task waits for: nothing, the tasks it starts after
  // (all of them have to finish), or the ones among them that were
  // cancelled or removed, which hold it until someone acts.
  function waitsOn(task, tasks) {
    const deps = (task.afterIds || []).map((id) => depOf(id, tasks));
    if (!deps.length) return null;
    const dead = deps.filter((d) => d.blocked);
    if (dead.length) return { text: "blocked: " + dead.map((d) => d.text).join(", "), blocked: true };
    return { text: "after " + deps.map((d) => d.text).join(", "), blocked: false };
  }

  // depOf is one task another starts after, as its label names it.
  function depOf(id, tasks) {
    const dep = tasks.find((t) => t.id === id);
    if (!dep) return { text: `#${id} (removed)`, blocked: true };
    const label = `#${dep.id} ${dep.title}`;
    if (dep.status === "cancelled") return { text: `${label} is cancelled`, blocked: true };
    return { text: dep.status === "done" ? `${label} (done)` : label, blocked: false };
  }

  function moveLabel(to) { return MOVE_LABELS[to] || to; }

  // slotChoices is the Tasks header's "how many at once" picker for a window
  // whose number is n: Paused (0) to MAX_SLOTS, the daemon's own bound
  // (manager.MaxTaskSlots). No number (no task runner on the daemon) means
  // no picker.
  const MAX_SLOTS = 3;
  function slotChoices(n) {
    if (typeof n !== "number") return [];
    const out = [];
    for (let v = 0; v <= MAX_SLOTS; v++) {
      out.push({ value: v, label: v === 0 ? "Paused" : `${v} at a time`, selected: v === n });
    }
    return out;
  }

  // priorityChoices is the Tasks header's priority picker beside the slots
  // one, for a window whose slots are slots and priority is prio: none (0,
  // served after every numbered window) and 1 to MAX_PRIORITY, the daemon's
  // own bound (manager.MaxTaskPriority). No slots number means no task
  // runner, and so no picker either.
  const MAX_PRIORITY = 9;
  function priorityChoices(slots, prio) {
    if (typeof slots !== "number") return [];
    const now = typeof prio === "number" ? prio : 0;
    const out = [{ value: 0, label: "No priority", selected: now === 0 }];
    for (let v = 1; v <= MAX_PRIORITY; v++) out.push({ value: v, label: `Priority ${v}`, selected: v === now });
    return out;
  }

  // ORDER is each status's place in the page's sections; FINISHED is what
  // a repo's row leaves out.
  const ORDER = new Map(SECTIONS.map(([key], i) => [key, i]));
  const FINISHED = new Set(["done", "cancelled"]);

  // repoTasks is what a repo's row on the thread page lists: the unfinished
  // tasks of window windowId with a part in the repo at repoPath, whoever
  // filed them, in the order the queue's sections read (what needs a
  // person first). A task with parts in two repos is under both.
  function repoTasks(tasks, windowId, repoPath) {
    const mine = (tasks || []).filter((t) => t.windowId === windowId && !FINISHED.has(t.status) &&
      partsOf(t).some((p) => p.repoPath === repoPath));
    return mine.sort((a, b) => (ORDER.get(a.status) ?? 99) - (ORDER.get(b.status) ?? 99));
  }

  // builderTasks says which of a repo's tasks are already in its sidebar
  // as a builder's conversation: for each task in tasks whose part in the
  // repo at repoPath is built by a session in listed (a Set of session
  // ids), that session's id maps to the task. Only the repo's own part
  // counts, so a task with parts in two repos is matched in each by its own
  // builder. A part with no sessionId (a terminal worker, or one whose
  // builder has ended) matches nothing, and its task keeps its own row.
  function builderTasks(tasks, repoPath, listed) {
    const out = new Map();
    for (const t of tasks || []) {
      const p = partsOf(t).find((x) => x.repoPath === repoPath && x.sessionId && listed.has(x.sessionId));
      if (p) out.set(p.sessionId, t);
    }
    return out;
  }

  // statusWord is a task's status as its section's title says it.
  const TITLES = new Map(SECTIONS);
  function statusWord(status) { return TITLES.get(status) || status; }

  // needsPerson is whether a task waits on a person (the row's highlight):
  // it asks, its merge failed, or its merge has waited on a repo's folder
  // long enough that the daemon says so (taskq.MergeBlock).
  function needsPerson(t) {
    return t.status === "needs_you" || t.status === "merge_failed" || !!(t.block && t.block.needsPerson);
  }

  // repoNeedsPerson scopes needsPerson to one repo's folder: a multi-repo
  // needs_you task only flags the repo whose own part needs you (falling back
  // to all parts if none is marked), and a merge block flags its named repo.
  function repoNeedsPerson(t, repoPath) {
    if (!needsPerson(t)) return false;
    if (!repoPath) return true;
    const parts = partsOf(t);
    const mine = parts.find((p) => p.repoPath === repoPath);
    if (!mine) return false;
    if (t.status === "merge_failed") return true;
    if (t.block && t.block.needsPerson) return !t.block.repo || mine.repo === t.block.repo;
    const stuck = parts.filter((p) => p.status === "needs_you" || p.status === "failed");
    return stuck.length ? stuck.includes(mine) : true;
  }

  // activeRepoTask picks the compact pill a repo's 1-line sidebar row shows:
  // a spinning green pill when the repo has an actively building or merging
  // task (merging prioritized over running/ready_to_merge), else an amber
  // pill when a task needs a person. Queued/planning-only tasks return null.
  const SPIN_RANK = { merging: 0, running: 1, ready_to_merge: 2 };
  function activeRepoTask(tasks, repoPath) {
    const list = tasks || [];
    const isNeedy = (t) => repoNeedsPerson(t, repoPath);
    const spinning = list.filter((t) => SPIN_RANK[t.status] !== undefined && !needsPerson(t))
      .sort((a, b) => SPIN_RANK[a.status] - SPIN_RANK[b.status]);
    if (spinning.length) {
      return { task: spinning[0], count: spinning.length, extra: spinning.length - 1, spinning: true, needsPerson: false };
    }
    const needy = list.filter(isNeedy);
    if (needy.length) {
      return { task: needy[0], count: needy.length, extra: needy.length - 1, spinning: false, needsPerson: true };
    }
    return null;
  }

  // blockText says what holds a built task's merge once that asks a person,
  // "" before. when(ms) writes a time the way the page does.
  function blockText(t, when) {
    const b = t.block;
    if (!b || !b.needsPerson) return "";
    const since = when(b.since);
    if (b.kind === "lock") {
      const git = b.gitRunning ? "and a git command is running there"
        : b.gitUnknown ? "and this host cannot tell whether a git command is running there"
          : "and no git command is running there";
      return `Merge waits: ${b.repo} has a git lock file from ${since}, ${git}.`;
    }
    if (b.kind === "elsewhere") return `Merge waits: ${b.repo} has its trunk checked out in another worktree, since ${since}.`;
    if (b.kind === "uncommitted") return `Merge waits: ${b.repo} has uncommitted changes on its trunk, since ${since}.`;
    return `Merge waits on ${b.repo}, since ${since}.`;
  }

  // buttons is what a task's details offer, in order, each {act, label,
  // to}: only what the daemon says the task may do now (its moves come
  // from taskq.Rules, so "Mark merged" is there only on a daemon that
  // merges nothing itself).
  function buttons(t) {
    const out = [];
    const add = (act, label, to) => out.push(to === undefined ? { act, label } : { act, label, to });
    if (t.editable) add("save", "Save");
    if (t.canUp) add("up", "↑");
    if (t.canDown) add("down", "↓");
    for (const dep of (t.orderable && t.afterIds) || []) add("unwait", `Stop waiting on #${dep}`, dep);
    if (t.marked) add("read", "Mark as read");
    if (t.block && t.block.clearable) add("clearlock", "Remove the stale lock");
    for (const to of t.moves || []) add("move", moveLabel(to), to);
    if (t.removable) add("remove", "Remove");
    return out;
  }

  // forYou is what a task's builders say a person must check before it
  // ships, its parts' lines in order; a task of several parts names the
  // repo on each (taskq.ForYouOf words them the same way for the tool).
  function forYou(t) {
    const mine = partsOf(t);
    return mine.flatMap((p) => (p.forYou || []).map((line) => (mine.length > 1 ? `${p.repo}: ${line}` : line)));
  }

  // preview is a note as a row shows it: its first line, cut short. The
  // whole note is under "Full report".
  const PREVIEW_CUT = 120;
  function preview(note) {
    const first = String(note || "").split("\n").map((l) => l.trim()).find((l) => l) || "";
    return first.length > PREVIEW_CUT ? first.slice(0, PREVIEW_CUT - 1).trimEnd() + "…" : first;
  }

  // reportHtml draws a builder's report as markup, from threadmd.js's
  // blocks (parse). Every text and link goes through esc, so a report can
  // never become markup of its own. A link to a file is its words: this page
  // has no reader for files.
  const spanTags = { code: "code", b: "strong", i: "em", s: "del" };
  function reportHtml(blocks, esc) {
    const inline = (list) => list.map((sp) => {
      const words = sp.kids ? inline(sp.kids) : esc(sp.text);
      if (sp.t === "a") return `<a href="${esc(sp.href)}" target="_blank" rel="noopener noreferrer">${words}</a>`;
      if (sp.t === "doc") return `<span title="${esc(sp.path)}">${words}</span>`;
      return spanTags[sp.t] ? `<${spanTags[sp.t]}>${words}</${spanTags[sp.t]}>` : words;
    }).join("");
    const mark = (b) => (b.done === undefined ? esc(b.marker) : b.done ? "☑" : "☐");
    const draw = {
      p: (b) => `<p class="md-p">${b.lines.map(inline).join("<br>")}</p>`,
      h: (b) => `<div class="md-h md-h${Math.min(b.level, 3)}">${inline(b.spans)}</div>`,
      li: (b) => `<div class="md-li" style="margin-left:${b.depth * 16}px"><span class="md-mark">${mark(b)}</span>` +
        `<span class="md-item">${inline(b.spans)}</span></div>`,
      hr: () => '<hr class="md-hr">',
      front: (b) => `<div class="md-front">${esc(b.text)}</div>`,
      quote: (b) => `<div class="md-quote">${b.alert ? `<div class="md-alert-name">${esc(b.alert[0].toUpperCase() + b.alert.slice(1))}</div>` : ""}${all(b.blocks)}</div>`,
      code: (b) => `<pre class="md-code"><code>${esc(b.text)}</code></pre>`,
      table: (b) => {
        const cell = (tag, c, i) => `<${tag}${b.align[i] ? ` style="text-align:${b.align[i]}"` : ""}>${inline(c)}</${tag}>`;
        const head = b.head ? `<thead><tr>${b.head.map((c, i) => cell("th", c, i)).join("")}</tr></thead>` : "";
        const rows = b.rows.map((r) => `<tr>${r.map((c, i) => cell("td", c, i)).join("")}</tr>`).join("");
        return `<div class="md-table-wrap"><table class="md-table">${head}<tbody>${rows}</tbody></table></div>`;
      },
    };
    const all = (list) => list.map((b) => draw[b.type](b)).join("");
    return all(blocks);
  }

  const api = {
    sections, repos, summary, waitsOn, moveLabel, partWord, builtWith, slotChoices, priorityChoices,
    repoTasks, activeRepoTask, builderTasks, statusWord, needsPerson, repoNeedsPerson, blockText, buttons, forYou, preview, reportHtml, SECTIONS,
  };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxTaskList = api;
})(typeof window !== "undefined" ? window : this);
