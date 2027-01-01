// threadmanage.js: what removing a repo or a role agent asks, and what a
// group's agents and an agent's schedules read as, on the thread page.
// Nothing here draws; threadrepoctl.js and threadagentsctl.js do. What the
// questions promise is the daemon's api/reporemove.go: change them together.
(() => {
  "use strict";
  const enc = encodeURIComponent;
  const count = (n, one) => `${n} ${one}${n === 1 ? "" : "s"}`;

  // removeRepoQuestion is what a person is asked first: what ends, what
  // ccmux deletes, and what stays. sessions are the repo's own rows.
  function removeRepoQuestion(repo, sessions) {
    const live = (sessions || []).filter((s) => s.state !== "done");
    const up = live.filter((s) => s.state === "running").length;
    const lines = [`Remove ${repo.name} from ccmux?`];
    lines.push(`The folder ${repo.path || "on disk"} stays. No file in it is deleted.`);
    if (live.length) {
      lines.push(`Ends its ${count(live.length, "session")} now${up ? `, ${up} of them running` : ""}, even in the middle of a turn. ${live.length === 1 ? "Its conversation leaves" : "Their conversations leave"} this page.`);
    }
    lines.push("Deletes its hostnames, notes, dev command and skill choices in ccmux, and closes its public links.");
    if (live.length) lines.push("Helpers its sessions asked for end too, and their scratch copies are deleted.");
    if (live.some((s) => s.worktree && s.role === "lead")) lines.push("A thread's own worktree with work that has not landed stays on disk.");
    return lines.join("\n\n");
  }

  // removeAgentQuestion is the same for a role agent leaving its group. A
  // message from a session starts an agent that is not there, so it can come
  // back without a person.
  function removeAgentQuestion(name, group) {
    return [`Remove ${name} from ${group}?`,
      "Its session ends now, even in the middle of a turn, and its conversation leaves this page.",
      "Its folder stays on disk with its memory and this group's instructions for it: added again, it goes on with them. Its schedules are paused until you resume them.",
      `A session in ${group} that messages it adds it again.`].join("\n\n");
  }

  // forceQuestion is the daemon's "someone still has this open" as a
  // question, without its words for programs.
  const forceQuestion = (why, name) => `${String(why).replace(/ — (pass force=1|retry).*$/, "")}.\n\nRemove ${name} anyway?`;

  // removeWorkspace asks the daemon to remove workspace id, and again with
  // force once the person said yes to what its first answer warned of. A
  // refusal marked repo-in-use is work that force cannot pass. null when the
  // person said no, else it is gone: {warning} with what was left of it, ""
  // for nothing. Anything else throws, and it is still there.
  async function removeWorkspace(d, id, name) {
    const path = `/v1/workspaces/${enc(id)}`;
    const gone = (answer) => ({ warning: (answer && answer.warning) || "" });
    try {
      return gone(await d.call("DELETE", path));
    } catch (e) {
      if (e.status !== 409 || e.code === "repo-in-use") throw e;
      if (!d.confirm(forceQuestion(e.message, name))) return null;
      return gone(await d.call("DELETE", path + "?force=1"));
    }
  }

  const STATES = { absent: "Not in this group", asleep: "Asleep", running: "Running" };

  // agentRows are a group's agents from GET /v1/windows/{id}/agents. An
  // answer of another shape is an error: never "no agents".
  function agentRows(answer) {
    if (!answer || !Array.isArray(answer.agents)) throw new Error("the daemon answered something else");
    return answer.agents.map((a) => ({
      name: a.name, title: a.icon ? `${a.icon} ${a.name}` : a.name, about: a.description || "",
      here: a.state !== "absent", state: STATES[a.state] || a.state, workspace: a.workspace || "",
    }));
  }

  // scheduleRows are an agent's schedules from the schedules routes.
  function scheduleRows(answer) {
    if (!answer || !Array.isArray(answer.schedules)) throw new Error("the daemon answered something else");
    return answer.schedules.map((s) => ({
      id: s.id, cron: s.cron, prompt: s.prompt, paused: !!s.paused,
      next: s.paused ? "Paused" : s.nextRun ? `Next run ${s.nextRun}` : "No next run",
    }));
  }

  const noSchedules = (name) => `No schedules. Ask ${name} in the chat, e.g. "run this every Monday at 07:00".`;
  const NO_AGENTS = "No role agents are defined. Make one in Settings, Agents.";

  const api = { removeRepoQuestion, removeAgentQuestion, forceQuestion, removeWorkspace, agentRows, scheduleRows, noSchedules, NO_AGENTS };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadManage = api;
})();
