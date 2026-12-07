// A plain cp out of the repo's own folder. A thread member in its worktree
// (readonly.mjs, --keep-out) may not run a command that names the repo's
// own folder, but its worktree has none of the repo's ignored files: the
// data and env files it needs have no other way in. So a line whose every
// command only reads, or is a cp that lands outside that folder, is let
// through.
//
// As in readcommands.mjs the answer leans to "no". Only bare cp, with the
// flags listed: no -l or -s (a hard link would let a later write in the
// worktree change the repo's file, and a symbolic one is a file the merge
// refuses). A cd anywhere on the line refuses it, since "." would then be
// the repo. Not covered: a recursive copy keeps the symbolic links it finds,
// and a later shell write through one of them lands where it points (the
// file tools resolve links and are refused). Pure but for the path lookups.
import { isAbsolute, resolve } from "node:path";
import { inside, realish } from "./walls.mjs";
import { lex, onlyFlags, reads } from "./readcommands.mjs";

const cpFlags = {
  letters: "abdfHiLnPpRruvxT", valued: "tS",
  long: ["--archive", "--backup", "--dereference", "--force", "--interactive", "--no-clobber", "--no-dereference", "--no-target-directory",
    "--one-file-system", "--recursive", "--update", "--verbose"],
  longValued: ["--suffix", "--target-directory"],
};

const moves = new Set(["cd", "pushd", "popd"]);

// command is a command's name: its first word after the variables set in
// front of it.
function command(words) {
  return words.find((w) => !/^[A-Za-z_][A-Za-z0-9_]*=/.test(w));
}

// shortValue reads a cluster of short flags ("-rt", "-tdir"): the target
// directory it names, if any, and how many more words it used (0 or 1).
function shortValue(a, next) {
  for (let j = 1; j < a.length; j++) {
    if (a[j] !== "t" && a[j] !== "S") continue;
    const glued = a.slice(j + 1);
    const value = glued || next;
    return { target: a[j] === "t" ? value : undefined, used: glued ? 0 : 1 };
  }
  return { used: 0 };
}

// longValue reads a long flag: the target directory it names, if any, and
// how many more words it used.
function longValue(a, next) {
  const [name, value] = a.split("=", 2);
  if (!["--target-directory", "--suffix"].includes(name)) return { used: 0 };
  const got = value === undefined ? next : value;
  return { target: name === "--target-directory" ? got : undefined, used: value === undefined ? 1 : 0 };
}

// operands splits cp's arguments (its flags already checked) into the
// files it copies and where they go: -t's folder, else the last one.
export function operands(args) {
  const names = [];
  let target;
  for (let i = 0, ended = false; i < args.length; i++) {
    const a = args[i];
    if (ended || !a.startsWith("-") || a === "-") { names.push(a); continue; }
    if (a === "--") { ended = true; continue; }
    const got = a.startsWith("--") ? longValue(a, args[i + 1]) : shortValue(a, args[i + 1]);
    if (got.target !== undefined) target = got.target;
    i += got.used;
  }
  const dest = target !== undefined ? target : names.pop();
  return { sources: names, dest };
}

// copyIn reports whether one command is a cp that lands outside out (the
// repo's real folder), with cwd where a relative path starts.
function copyIn(words, out, cwd, fs) {
  if (words[0] !== "cp") return false;
  const args = words.slice(1);
  if (!onlyFlags(args, cpFlags)) return false;
  const { sources, dest } = operands(args);
  if (!sources.length || typeof dest !== "string" || !dest) return false;
  const target = realish(isAbsolute(dest) ? resolve(dest) : resolve(cwd, dest), fs);
  return !inside(target, out);
}

// copiesIn reports whether every command on the line reads or copies into
// somewhere outside out, and none of them moves the shell elsewhere.
export function copiesIn(line, out, cwd, fs) {
  const cmds = typeof line === "string" ? lex(line) : null;
  if (!cmds || !cmds.length) return false;
  if (cmds.some((c) => moves.has(command(c)))) return false;
  return cmds.every((c) => copyIn(c, out, cwd, fs) || reads(c));
}
