// threaddoccards.js: the document cards in a conversation. Which files get
// one is threaddoc.js's; this puts each under its turn and reads the file
// for its title, size and time, one at a time, and again when the session
// changed it. A file that cannot be read (gone, behind the walls) has no
// card: it would open nothing.
(function (root) {
  "use strict";
  const node = typeof module !== "undefined" && module.exports;
  const Doc = node ? require("./threaddoc.js") : root.ccmuxThreadDoc;
  const AGAIN_MS = 30000; // before a read that got no answer is tried again

  // create: d = {read(path) → the daemon's answer, changed(), now()}.
  function create(d) {
    let files = new Map(); // path → {seen: the changes it was read after, coming: those the next read is for, card, retryAt}
    let line = []; // the paths waiting to be read
    let reading = false;

    const fileOf = (path) => {
      if (!files.has(path)) files.set(path, { seen: new Set(), coming: new Set(), card: null, retryAt: 0 });
      return files.get(path);
    };

    // reset forgets everything: another session is on screen. A read under
    // way then lands in a map nobody looks at.
    function reset() {
      files = new Map();
      line = [];
      reading = false;
    }

    // learn takes an answer that came another way (the reader's own read).
    function learn(path, view) {
      if (files.has(path)) fileOf(path).card = Doc.cardOf(view);
    }

    // want reads a document that has changes it was not read after. The
    // read waits until the page has asked for all it draws, so one changed
    // in many turns is read once.
    function want(doc) {
      const f = fileOf(doc.path);
      const fresh = doc.writes.filter((id) => !f.seen.has(id));
      if (!fresh.length || d.now() < f.retryAt) return;
      fresh.forEach((id) => f.coming.add(id));
      if (!line.includes(doc.path)) line.push(doc.path);
      Promise.resolve().then(next);
    }

    async function next() {
      if (reading || !line.length) return;
      reading = true;
      const mine = files, path = line[0], f = mine.get(path);
      const ids = f.coming;
      f.coming = new Set();
      const got = await d.read(path).then((view) => ({ view }), (e) => ({ status: e.status || 0 }));
      if (files !== mine) return;
      reading = false;
      line.shift();
      if (got.view || (got.status >= 400 && got.status < 500)) {
        ids.forEach((id) => f.seen.add(id));
        f.card = Doc.cardOf(got.view);
      } else f.retryAt = d.now() + AGAIN_MS;
      d.changed();
      next();
    }

    // blocks is turns as toBlocks draws them, each finished round with its
    // documents' cards at its end. live says the last round still runs: its
    // cards come when it is done, so they never move what is being read.
    // open is the path the reader shows.
    function blocks(turns, { dirs, live, open, toBlocks }) {
      const rounds = Doc.rounds(turns);
      return rounds.flatMap((round, i) => {
        const docs = live && i === rounds.length - 1 ? [] : Doc.documents(round, dirs);
        docs.forEach(want);
        const cards = docs.filter((x) => fileOf(x.path).card).map((x) => ({ kind: "doc", id: x.id, path: x.path, on: x.path === open, ...fileOf(x.path).card }));
        return toBlocks(round).concat(cards);
      });
    }

    return { blocks, learn, reset };
  }

  const api = { create, AGAIN_MS };
  if (node) module.exports = api;
  else root.ccmuxThreadDocCards = api;
})(typeof window !== "undefined" ? window : this);
