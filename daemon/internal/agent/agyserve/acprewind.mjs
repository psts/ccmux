// Conversation-only rewind ("Edit" on the thread page) for Antigravity ACP
// sessions using `agy 1.5.28`'s per-turn `session/fork` (`messageId` on
// agent_message_chunk / agent_thought_chunk and `_meta.jetbrains.air.fork`).
//
// Files are not restored over ACP: `files.canRewind` is always false with an
// explicit reason, which threadedit.js already explains in its confirmation
// dialog. The forked ACP session ID is seeded into the new conversation's
// state file (or the shared walled state file) so the restarted runner opens
// the fork directly without losing the ACP session mapping.
import { randomUUID } from "node:crypto";
import { basename, dirname, join } from "node:path";
import { RunnerState, saveState } from "../claudeserve/runnerstate.mjs";
import { refusal } from "../claudeserve/rewind.mjs";

export const NO_FILE_REWIND = {
  canRewind: false,
  error: "Antigravity does not restore files over ACP",
  files: [],
};

// findRewindTarget finds where to cut `turns` to go back to user prompt `to`:
//   - dropped: how many user prompts leave (to included)
//   - fresh: true when `to` is the first user prompt (no history to keep)
//   - messageId: the ACP step messageId on the assistant turn just before `to`
export function findRewindTarget(turns, to) {
  const list = Array.isArray(turns) ? turns : [];
  const at = list.findIndex((t) => t && t.info && t.info.id === to);
  if (at < 0) return { error: "that message is not in this conversation" };
  if (list[at].info.role !== "user") return { error: "that message is not a prompt" };
  const dropped = list.slice(at).filter((t) => t && t.info && t.info.role === "user").length;
  const hasEarlierUser = list.slice(0, at).some((t) => t && t.info && t.info.role === "user");
  if (!hasEarlierUser) return { dropped, fresh: true, messageId: "" };
  // Only the answer to the prompt just before: going further back would drop
  // that prompt too, which the person was not told.
  for (let i = at - 1; i >= 0 && list[i]?.info?.role !== "user"; i--) {
    const t = list[i];
    if (t && t.info && t.info.role === "assistant" && t.info.acpMessageId) {
      return { dropped, fresh: false, messageId: String(t.info.acpMessageId) };
    }
  }
  return { error: "the prompt before that one has no message markers to go back to; edit that earlier prompt instead, or start over" };
}

// seedForkState writes the new conversation's ACP session mapping so the
// restarted runner (launched with --session-auto <forkId>) resumes the fork.
// Open sessions keep one state file per conversation (<dir>/<conv>.state.json);
// walled sessions reuse one <own>/state.json across conversations.
export function seedForkState(agent, forkId) {
  if (!agent.o.state || !forkId) return;
  // saveState throws, agent.persist only logs: a fork nobody can find again
  // would start the session with nothing remembered.
  const fs = { writeFile: agent.sdk.writeFile, rename: agent.sdk.rename };
  const openName = `${agent.sid}.state.json`;
  if (basename(agent.o.state) === openName) {
    const nextPath = join(dirname(agent.o.state), `${forkId}.state.json`);
    const next = new RunnerState();
    next.setAcpSession(forkId, forkId, agent.cwd);
    saveState(nextPath, next, fs);
    return;
  }
  agent.state.setAcpSession(forkId, forkId, agent.cwd);
  saveState(agent.o.state, agent.state, fs);
}

// cleanupLoadoutDir removes the outgoing conversation's .agy-loadout folder so
// a forked Antigravity session (which inherits prior --add-dir URIs) does not
// execute a stale ccmux-fence-hook pointing at the dead FenceServer port.
function cleanupLoadoutDir(agent) {
  if (!agent.loadoutDir || !agent.sdk?.bridgeFS || typeof agent.sdk.bridgeFS.rm !== "function") return;
  try {
    agent.sdk.bridgeFS.rm(agent.loadoutDir);
  } catch (err) {
    if (typeof agent.log === "function") {
      agent.log(`! could not remove stale loadout dir ${agent.loadoutDir}: ${err && err.message ? err.message : err}`);
    }
  }
}

// agyRewind previews (dry) or executes a conversation-only rewind on agent.
export async function agyRewind(agent, to, dry) {
  if (!agent.turns) throw refusal("only a session runner goes back");
  if (agent.rewound) throw refusal("this session is already going back; it starts again in a moment");
  if (agent.busy) throw refusal("Antigravity is working; stop the turn first");
  const target = findRewindTarget(agent.transcript.turns, to);
  if (target.error) throw refusal(target.error);
  if (!target.fresh && (!agent.canFork || !agent.acpSessionId)) {
    throw refusal("this Antigravity session cannot fork to an earlier message");
  }
  const files = { ...NO_FILE_REWIND, files: [] };
  if (dry) return { dropped: target.dropped, files };

  agent.rewound = true;
  agent.rewinding = true;
  try {
    if (target.fresh) {
      cleanupLoadoutDir(agent);
      return { dropped: target.dropped, files, conversation: randomUUID() };
    }
    await agent.ensureReady();
    const forked = await agent.acp.forkSession({
      sessionId: agent.acpSessionId,
      cwd: agent.cwd,
      mcpServers: [],
      _meta: { jetbrains: { air: { fork: { messageId: target.messageId } } } },
    });
    const forkId = String(forked?.sessionId || "");
    if (!forkId) throw new Error("Antigravity session/fork returned no sessionId");
    seedForkState(agent, forkId);
    cleanupLoadoutDir(agent);
    return { dropped: target.dropped, files, conversation: forkId };
  } catch (err) {
    agent.rewound = false;
    throw err;
  } finally {
    agent.rewinding = false;
  }
}
