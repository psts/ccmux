// threadolder.js: the turns above a long conversation's cut, read as the
// reader scrolls up (task #333). The stream sends only a conversation's
// newest turns (api/sessioncut.go); a line at the top of the conversation
// says how many are above, and when it comes into view (an
// IntersectionObserver on the conversation's scroll box) the page reads
// the turns just above the oldest one it holds (GET
// /v1/sessions/{id}/messages/before) and puts them in front
// (threadstream.js prepend). One read at a time; "Loading earlier…" while
// it runs, and a "Show earlier" button to try again when it fails.
//
// A read is the stream's own: it is kept on the stream it was made for, so
// a read still under way when another session or a fresh snapshot comes is
// dropped when it lands, and the next one is not held up by it.
(function (root) {
  "use strict";

  // more is the line above a cut conversation, or null when it is whole.
  function more(s) {
    if (!s.earlier) return null;
    if (s.reading) return { kind: "more", id: "more", state: "loading", text: "Loading earlier…" };
    if (s.failed) return { kind: "more", id: "more", state: "failed", text: `Earlier messages could not be read (${s.failed}).` };
    const n = s.earlier;
    return { kind: "more", id: "more", state: "idle", text: `${n} earlier message${n === 1 ? "" : "s"} not shown.` };
  }

  // create wires it to the page:
  //   d.call(method, path)  the page's fetch; a refusal carries .status
  //   d.stream()            the stream on screen now
  //   d.sid()               its session's id
  //   d.parts               how many parts a read asks for
  //   d.prepend(s, frame)   puts a read's turns in front and draws them
  //   d.redial()            dials again for a fresh snapshot
  //   d.changed()           redraws
  function create(d) {
    let watched = null, observer = null;

    // load reads the turns above the oldest one held, unless a read is
    // under way or nothing is above.
    function load() {
      const s = d.stream();
      if (!s.earlier || s.reading || !s.turns.length) return;
      Object.assign(s, { reading: true, failed: "" });
      d.changed();
      const path = `/v1/sessions/${encodeURIComponent(d.sid())}/messages/before?turn=${encodeURIComponent(s.turns[0].info.id)}&parts=${d.parts}`;
      d.call("GET", path).then((frame) => {
        if (d.stream() === s) d.prepend(s, frame);
      }, (e) => {
        if (d.stream() !== s) return;
        Object.assign(s, { reading: false, held: [] });
        if (e && e.status === 409) { d.redial(); return; } // its oldest turn is gone: read it all again
        s.failed = (e && e.message) || "no answer";
        d.changed();
      });
    }

    // watch keeps an eye on el, the line above the conversation (null when
    // it is whole), inside box: in view, it loads. A new line (it is drawn
    // anew when it changes) is watched anew, which asks at once whether it
    // is in view: a short conversation that leaves it there reads on.
    function watch(el, box) {
      if (el === watched) return;
      if (observer && watched) observer.unobserve(watched);
      watched = el;
      if (!el || typeof IntersectionObserver === "undefined") return;
      if (!observer) {
        observer = new IntersectionObserver((entries) => {
          if (entries.some((e) => e.isIntersecting && e.target === watched && e.target.dataset.state === "idle")) load();
        }, { root: box, rootMargin: "800px 0px 0px 0px" });
      }
      observer.observe(el);
    }

    return { load, watch };
  }

  const api = { more, create };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadOlder = api;
})(typeof window !== "undefined" ? window : this);
