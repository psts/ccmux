import { test } from "node:test";
import assert from "node:assert/strict";
import { copiesIn, operands } from "./copyout.mjs";

// A filesystem where every path is its own real path, but for one link in
// the worktree that points into the repo.
const fs = {
  real: (p) => { if (p.startsWith("/wt/api/back")) throw new Error("missing"); return p; },
  link: (p) => (p === "/wt/api/back" ? "/r/api" : null),
};
const wt = "/wt/api/thread-3";
const ok = (line) => copiesIn(line, "/r/api", wt, fs);

test("a plain copy from the repo into the worktree is let through", () => {
  for (const line of [
    "cp /r/api/.env .",
    "cp -r /r/api/data ./data",
    "cp -a /r/api/data/x.db /r/api/data/y.db data/",
    "cp -t data /r/api/data/x.db",
    "cp -rt data /r/api/data/x.db",
    "cp --target-directory=data /r/api/x",
    "cp -- /r/api/-odd .",
    "cp /r/api/.env . && ls -la",
    "cp /r/api/a /tmp/a",
  ]) assert.equal(ok(line), true, line);
});

test("anything that could land in the repo or change it is refused", () => {
  for (const line of [
    "cp /r/api/a /r/api/b", // into the repo
    "cp -t /r/api/sub x", // into the repo by -t
    "cp x /wt/api/back/a", // through a link into the repo
    "cd /r/api && cp a .", // . is the repo now
    "pushd /r/api; cp a /wt/x",
    "cp -l /r/api/a .", // a hard link: a write here changes the repo
    "cp -s /r/api/a .",
    "cp --link /r/api/a .",
    "cp --symbolic-link /r/api/a .",
    "cp --remove-destination /r/api/a .", // not on the list
    "cp /r/api/a", // no destination
    "cp /r/api/a . && python /r/api/x.py", // something else that is no read
    "cp /r/api/a $HOME", // the shell's expansions
    "cp /r/api/a . > /r/api/log",
    "X=1 cp /r/api/a .",
    "mv /r/api/a .",
    "",
  ]) assert.equal(ok(line), false, line);
});

test("operands finds the destination however -t is written", () => {
  assert.deepEqual(operands(["-r", "a", "b", "c"]), { sources: ["a", "b"], dest: "c" });
  assert.deepEqual(operands(["-t", "d", "a"]), { sources: ["a"], dest: "d" });
  assert.deepEqual(operands(["-td", "a"]), { sources: ["a"], dest: "d" });
  assert.deepEqual(operands(["-S", "~", "a", "b"]), { sources: ["a"], dest: "b" });
  assert.deepEqual(operands(["--suffix", "~", "a", "b"]), { sources: ["a"], dest: "b" });
  assert.deepEqual(operands(["--", "-t", "b"]), { sources: ["-t"], dest: "b" });
});
