// node --test threadlogins_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const L = require("./threadlogins.js");
const K = require("./threadkeys.js");

const ago = (t) => `${t} ago`;
const app = { kind: "repo", id: "ws/1", name: "app" };
const scopes = [{ scope: "repo", scopeId: "/p/app" }, { scope: "window", scopeId: "w1" }, { scope: "global", scopeId: "" }];
const levels = L.levels(K.levels(app, scopes, (id) => ({ w1: "Shop" })[id]));

const login = (over) => ({ id: "heritage-1a2b", scope: "repo", name: "heritage", address: "https://www.myheritage.com/login",
  check: { url: "https://www.myheritage.com/login", signedInSelector: "#me" }, form: {}, username: "", passwordKey: "", ask: false,
  state: "unknown", lastingCookie: false, lastChecked: 0, lastUsed: 0, lastUsedBy: "", ...over });

test("a login for a level goes to its own address", () => {
  assert.deepEqual(levels.map((l) => [l.scope, l.path]), [["repo", "/v1/workspaces/ws%2F1/logins"], ["window", "/v1/windows/w1/logins"], ["global", "/v1/logins"]]);
  assert.equal(L.basePath({ kind: "all" }), "/v1/logins");
});

test("unknown is never signed in, empty check says not set up yet, and won't-last-a-restart is said only of a signed-in login", () => {
  const read = (over) => { const [r] = L.rows([login(over)], "repo", levels, ago); return [r.state.kind, r.state.text, r.shortLived, r.checked, r.used]; };
  assert.deepEqual(read({}), ["unknown", "Unknown: not checked yet", false, "", "Never used"]);
  assert.deepEqual(read({ check: { url: "", signedInSelector: "" } }).slice(0, 2), ["unknown", "Not set up yet: click Log in to sign in once"]);
  assert.deepEqual(read({ check: { url: "", signedInSelector: "" }, state: "signed_in" }).slice(0, 3), ["unknown", "Not set up yet: click Log in to sign in once", false]);
  assert.deepEqual(read({ check: { url: "", signedInSelector: "" }, state: "signed_out" }).slice(0, 2), ["unknown", "Not set up yet: click Log in to sign in once"]);
  assert.deepEqual(read({ state: "unknown", lastChecked: 5 }), ["unknown", "Unknown: the site could not be checked", false, "checked 5 ago", "Never used"]);
  assert.deepEqual(read({ state: "signed_in", lastChecked: 5 }), ["in", "Signed in", true, "checked 5 ago", "Never used"]);
  assert.deepEqual(read({ state: "signed_in", lastingCookie: true, lastUsed: 9, lastUsedBy: "app-s-1" }), ["in", "Signed in", false, "", "Last used 9 ago by app-s-1"]);
  assert.deepEqual(read({ state: "signed_out" }), ["out", "Signed out", false, "", "Never used"]);
  assert.deepEqual(read({ state: "something new" }).slice(0, 2), ["unknown", "Unknown: not checked yet"]);
});

test("a login a closer level replaces says so, and another level's logins are not its rows", () => {
  const list = [login({}), login({ id: "w", scope: "window", replacedBy: "repo" })];
  assert.deepEqual(L.rows(list, "window", levels, ago).map((r) => [r.off, r.used]), [[true, "Not used here: app has its own."]]);
  assert.deepEqual(L.tabs(levels, list).map((t) => t.count), [1, 1, 0]);
});

test("a password key comes from the login's own level or a wider one, never a closer one", () => {
  const keys = [{ scope: "repo", name: "REPO_PASS" }, { scope: "window", name: "SHOP_PASS" }, { scope: "global", name: "SHOP_PASS" }, { scope: "global", name: "ALL_PASS" }, { scope: "repo", name: "ALL_PASS" }];
  assert.deepEqual(L.keyNames(keys, "repo"), ["ALL_PASS", "REPO_PASS", "SHOP_PASS"]);
  assert.deepEqual(L.keyNames(keys, "window"), ["ALL_PASS", "SHOP_PASS"]);
  assert.deepEqual(L.keyNames(keys, "global"), ["ALL_PASS", "SHOP_PASS"]);
  assert.deepEqual(L.keyNames([{ scope: "repo", name: "REPO_PASS" }], "window"), [], "a repo's key is not typed into a window's site");
  assert.deepEqual(L.keyNames(null, "repo"), []);
});

test("a form is checked as the daemon checks it, with selectors optional", () => {
  const f = (over) => ({ ...L.blank("repo"), name: "heritage", address: "https://myheritage.com", ...over });
  assert.equal(L.check(f({})), "", "only name and site address are required");
  assert.equal(L.check(f({ name: "" })), "Give it a name.");
  assert.match(L.check(f({ name: "My Heritage" })), /small letters/);
  assert.match(L.check(f({ name: "a".repeat(25) })), /at most 24/);
  assert.match(L.check(f({ address: "myheritage.com" })), /starts with https/);
  assert.match(L.check(f({ checkUrl: "ftp://x" })), /page to check/);
  assert.equal(L.check(f({ signedIn: " " })), "", "empty signed-in selector is allowed");
  assert.match(L.check(f({ userField: "#u", passField: "#p" })), /all three/);
  assert.equal(L.check(f({ passwordKey: "MH" })), "", "passwordKey without manual form is allowed");
  assert.equal(L.check(f({ password: "secret" })), "", "inline password without manual form is allowed");
  assert.equal(L.check(f({ passwordKey: "MH", userField: "#u", passField: "#p", button: "#go" })), "");
  assert.equal(L.check({ ...f({ name: "Not A Name" }), id: "x" }), "", "an edit's name is not changed, so not checked");
});

test("a new login sends inline password or key, and omits empty check/form", () => {
  const simple = L.body({ ...L.blank("repo"), name: " heritage ", address: "https://myheritage.com/login ", username: "pat", password: "s3cr3t" });
  assert.deepEqual(simple, { name: "heritage", address: "https://myheritage.com/login", username: "pat", password: "s3cr3t" });
  assert.equal("check" in simple, false);
  assert.equal("passwordKey" in simple, false);
  const full = L.body({ ...L.blank("window"), name: " heritage ", address: "https://myheritage.com/login ", signedIn: "#me", username: "pat", passwordKey: "MH", userField: "#u", passField: "#p", button: "#go", ask: true });
  assert.deepEqual(full, { name: "heritage", address: "https://myheritage.com/login", check: { url: "", signedInSelector: "#me" },
    username: "pat", passwordKey: "MH", form: { usernameSelector: "#u", passwordSelector: "#p", submitSelector: "#go" }, ask: true });
  const plain = L.body({ ...L.blank("repo"), name: "a", address: "https://a.com", checkUrl: "https://a.com/me", signedIn: ".me" });
  assert.deepEqual([plain.check, "form" in plain, "ask" in plain], [{ url: "https://a.com/me", signedInSelector: ".me" }, false, false]);
});

test("an edit sends only what changed, inline password overrides passwordKey, and an emptied form sends {}", () => {
  const was = login({ username: "pat", passwordKey: "MH", form: { usernameSelector: "#u", passwordSelector: "#p", submitSelector: "#go" } });
  const f = L.fromLogin(was);
  assert.equal(f.checkUrl, "", "a check of the address itself is not a page of its own");
  assert.deepEqual(L.body(f), {});
  assert.deepEqual(L.body({ ...f, username: "sam" }), { username: "sam" });
  assert.deepEqual(L.body({ ...f, password: "new-pw" }), { password: "new-pw" });
  assert.deepEqual(L.body({ ...f, button: "#send" }), { form: { usernameSelector: "#u", passwordSelector: "#p", submitSelector: "#send" } });
  assert.deepEqual(L.body({ ...f, userField: "", passField: "", button: "", passwordKey: "" }), { form: {}, passwordKey: "" });
  assert.deepEqual(L.body({ ...f, address: "https://www.myheritage.com/" }), { address: "https://www.myheritage.com/" }, "a check of the address follows the address by itself");
  assert.deepEqual(L.body({ ...f, signedIn: ".me" }), { check: { url: "", signedInSelector: ".me" } });
  const own = L.fromLogin(login({ check: { url: "https://www.myheritage.com/me", signedInSelector: "#me" } }));
  assert.deepEqual(L.body({ ...own, checkUrl: "" }).check, { url: "", signedInSelector: "#me" });
});

test("a login that asks first wants a touch to stop asking or to go elsewhere or change password, and only then", () => {
  assert.equal(L.needsTouch(false, { ask: false, address: "x" }), false);
  assert.equal(L.needsTouch(true, { ask: true }), false);
  assert.equal(L.needsTouch(true, {}), false);
  assert.equal(L.needsTouch(true, { ask: false }), true);
  for (const k of ["address", "check", "form", "username", "passwordKey", "password"]) assert.equal(L.needsTouch(true, { [k]: "" }), true, k);
});

test("the use log says who did what, and the note", () => {
  const lines = L.uses([{ scope: "window", at: 3, name: "heritage", action: "opened", who: "pat@example.invalid", note: "from the Logins page" }, { scope: "repo", at: 4, name: "heritage", action: "new-thing" }], levels, ago);
  assert.deepEqual(lines.map((u) => [u.when, u.level, u.text, u.note]), [
    ["3 ago", "Shop", "opened on the server's screen by pat@example.invalid", "from the Logins page"],
    ["4 ago", "app", "new-thing someone", ""],
  ]);
});
