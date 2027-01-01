// threadboard.js: the rules of "Waiting for you", the thread page's board of
// everything that waits for the person: who gets a tile, in what order, and
// what holds still while somebody is about to press. Plain functions over
// what the page's lists already carry (threadboard_test.js); the page's side
// is threadboardctl.js.
(function (root) {
  "use strict";

  // asksCard says a session waits at a card of its own, a question or a
  // permission. A turn that finished is not waiting, whatever word it ended
  // on. A session whose state could not be read counts: what it last said
  // still stands, and its tile says what is not known. One that is asleep
  // or ended has no card, for a card goes with its runner.
  function asksCard(s) {
    return s.attention === "needs_input" && s.attentionReason !== "finished" && (s.state === "running" || s.state === "unknown");
  }

  // oldest is the earliest of some times, 0 when one is not known: a wait
  // with no start counts as the longest.
  const oldest = (times) => (times.length && times.every((t) => t > 0) ? Math.min(...times) : 0);

  const taskSince = (t) => (t.block && t.block.since) || t.updatedAt || 0;

  // buildersOf are the live sessions a task's trouble is in: of a part that
  // needs the person (partNeeds), whose builder has not ended. None, and
  // the task has a tile of its own.
  function buildersOf(task, sessions, partNeeds) {
    const ids = new Set((task.parts || []).filter((p) => p.sessionId && partNeeds(task, p.repoPath)).map((p) => p.sessionId));
    return sessions.filter((s) => ids.has(s.id) && s.state !== "done");
  }

  // waiting is what waits, oldest first: one entry for each session, and one
  // for each task that needs a person and has no live builder to show it in.
  //   sessions   the page's sessions
  //   asks       the open asks for a key and cards of site logins
  //   tasks      the tasks that need a person
  //   partNeeds  (task, repoPath): whether the task needs them in that repo
  //   unheard    ids of sessions with an answer from here whose fate the
  //              person does not know yet: on its way, or not taken
  // An entry is {key, session, card, tasks, since, gone}: card says the
  // session has a card of its own to read, gone that nothing waits any more
  // and only what is unheard keeps it here.
  function waiting({ sessions, asks, tasks, partNeeds, unheard = [] }) {
    const bySession = new Map(), loose = [];
    const entry = (s) => {
      if (!bySession.has(s.id)) bySession.set(s.id, { key: "s" + s.id, session: s, card: false, tasks: [], times: [] });
      return bySession.get(s.id);
    };
    for (const s of sessions) if (asksCard(s)) Object.assign(entry(s), { card: true }).times.push(s.attentionSince || 0);
    for (const a of asks) {
      const s = sessions.find((x) => x.id === a.sessionId && x.state !== "done");
      if (s) entry(s).times.push(a.createdAt || 0);
    }
    for (const t of tasks) {
      const builders = buildersOf(t, sessions, partNeeds);
      for (const s of builders) { entry(s).tasks.push(t); entry(s).times.push(taskSince(t)); }
      if (!builders.length) loose.push({ key: "t" + t.id, session: null, card: false, tasks: [t], times: [taskSince(t)] });
    }
    for (const s of sessions) if (unheard.includes(s.id) && !bySession.has(s.id)) entry(s).gone = true;
    return [...bySession.values(), ...loose].map(({ times, ...e }) => ({ ...e, since: oldest(times) }))
      .sort((a, b) => a.since - b.since || (a.key < b.key ? -1 : 1));
  }

  // arrange is the tiles to show, from the ones on screen and what waits
  // now. While held, nothing moves under the person: a tile that no longer
  // waits stays in its place, marked gone, and a new one goes last. Free, the
  // gone ones leave and the order is the wait's again.
  function arrange(shown, live, held) {
    if (!held) return live;
    const now = new Map(live.map((e) => [e.key, e]));
    const stay = shown.map((e) => now.get(e.key) || { ...e, gone: true });
    const on = new Set(stay.map((e) => e.key));
    return stay.concat(live.filter((e) => !on.has(e.key)));
  }

  // claimSig is what a session's card hangs on: another one is another read.
  const claimSig = (e) => (e.session ? [e.session.state, e.session.attention, e.session.attentionSince || 0].join(":") : "");

  // waited is how long something has waited, in a word or two.
  function waited(since, now) {
    if (!since) return "";
    const min = Math.round((now - since) / 60000); // rounded as the card's own "asked … ago" is
    if (min < 1) return "just now";
    if (min < 60) return `${min} min`;
    return min < 1440 ? `${Math.round(min / 60)} h` : `${Math.round(min / 1440)} d`;
  }

  // CONTEXT is how many of the last things said a tile shows, and which.
  const CONTEXT = 3;
  const SAID = new Set(["claude", "user", "error"]);
  const context = (blocks) => blocks.filter((b) => SAID.has(b.kind)).slice(-CONTEXT);

  const api = { asksCard, waiting, arrange, claimSig, waited, context };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadBoard = api;
})(typeof window !== "undefined" ? window : this);
