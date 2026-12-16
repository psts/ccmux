// Antigravity quota parsing (`agy usage --json`) -> ccmux's session.info.limit
// shape ({ status, type, utilization, resetsAt } or null when plenty remains),
// so the thread page's limit bar (threadlive.js) warns before hitting 5-hour
// or weekly Antigravity limits just like Claude's rate_limit_event.
// Pure parsing, with an injectable execFile wrapper for querying `agy usage`.

const WARN_UTILIZATION = 0.8;
const USAGE_TIMEOUT_MS = 10000;

// isThirdPartyModel says whether model belongs to Antigravity's "Claude and GPT
// models" quota bucket rather than the Gemini bucket.
function isThirdPartyModel(model) {
  const m = String(model || "").toLowerCase();
  return m.startsWith("claude") || m.startsWith("gpt") || m.includes("anthropic") || m.includes("openai");
}

function pickGroup(groups, model) {
  if (!Array.isArray(groups) || !groups.length) return null;
  const thirdParty = isThirdPartyModel(model);
  const match = groups.find((g) => {
    const name = String(g?.name || "").toLowerCase();
    return thirdParty ? (name.includes("claude") || name.includes("gpt")) : name.includes("gemini");
  });
  return match || groups.find((g) => Array.isArray(g?.buckets) && g.buckets.length) || null;
}

function bucketType(bucket) {
  const w = String(bucket?.window || "").toLowerCase();
  if (w === "5h") return "five_hour";
  if (w === "weekly") return "seven_day";
  return "";
}

function parseResetMs(raw) {
  if (!raw) return null;
  const ms = Date.parse(String(raw));
  return Number.isFinite(ms) ? ms : null;
}

function limitFromBucket(bucket) {
  if (!bucket || typeof bucket.remaining_fraction !== "number" || !Number.isFinite(bucket.remaining_fraction)) {
    return null;
  }
  const rem = Math.max(0, Math.min(1, bucket.remaining_fraction));
  const utilization = Math.round((1 - rem) * 1000) / 1000;
  if (rem <= 0) {
    return { status: "rejected", type: bucketType(bucket), utilization: 1, resetsAt: parseResetMs(bucket.reset_time) };
  }
  if (utilization >= WARN_UTILIZATION) {
    return { status: "allowed_warning", type: bucketType(bucket), utilization, resetsAt: parseResetMs(bucket.reset_time) };
  }
  return null;
}

// usageLimitFromJSON parses `agy usage --json` stdout for the given active model
// and returns the tightest active warning/rejection, or null when far from limit.
// Output without the quota in it throws: that is not "plenty left".
export function usageLimitFromJSON(raw, model = "") {
  const doc = typeof raw === "string" ? JSON.parse(raw) : raw;
  const groups = doc?.command?.data?.groups;
  const group = pickGroup(groups, model);
  if (!group || !Array.isArray(group.buckets)) throw new Error("no quota in its answer");
  let worst = null;
  for (const b of group.buckets) {
    const cand = limitFromBucket(b);
    if (!cand) continue;
    if (!worst) { worst = cand; continue; }
    if (cand.status === "rejected" && worst.status !== "rejected") { worst = cand; continue; }
    if (cand.status === worst.status && cand.utilization > worst.utilization) worst = cand;
  }
  return worst;
}

// fetchUsageLimit runs `<agyBin> usage --json` via execFileAsync and returns
// the parsed limit object, or undefined if the command fails or says nothing
// readable (so callers keep the limit they have); log gets the reason.
export async function fetchUsageLimit({ agyBin = "agy", model = "", execFile, log = () => {} }) {
  if (typeof execFile !== "function") return undefined;
  try {
    const stdout = await execFile(agyBin, ["usage", "--json"], { encoding: "utf8", timeout: USAGE_TIMEOUT_MS });
    return usageLimitFromJSON(stdout, model);
  } catch (err) {
    log(err && err.message ? err.message : String(err));
    return undefined;
  }
}
