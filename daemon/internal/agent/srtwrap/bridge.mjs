// In-sandbox shell prelude: starts local socat TCP->HTTP-CONNECT bridges for
// each allowed host loopback port, waits briefly for them to listen, runs the
// optional self-check, executes the target command, and cleans up on exit.

export function shellQuote(arg) {
  const s = String(arg);
  return `'${s.replace(/'/g, `'\\''`)}'`;
}

export function formatCommand(argv) {
  if (!Array.isArray(argv) || argv.length === 0) {
    throw new Error("target command argv must be a non-empty array");
  }
  return argv.map(shellQuote).join(" ");
}

export function buildSelfCheckCommand(spec, { nodePath, selfCheckPath }) {
  const args = [];
  for (const p of new Set([spec.checkWriteDir, ...(spec.checkWriteDirs ?? [])])) {
    if (p) args.push("--write-dir", p);
  }
  if (spec.checkReadOnlyDir) args.push("--ro-dir", spec.checkReadOnlyDir);
  for (const p of spec.checkHiddenPaths ?? []) {
    args.push("--hidden", p);
  }
  if (args.length === 0) return null;
  return formatCommand([nodePath, selfCheckPath, ...args]);
}

export function buildDevMuxCommand(spec, { nodePath, devMuxPath }) {
  if (!spec.devMuxSocket) return null;
  return formatCommand([nodePath, devMuxPath, "--socket", spec.devMuxSocket]);
}

function normalizeBridges(ports, portMaps) {
  const out = [];
  const seenLocal = new Set();
  for (const p of ports ?? []) {
    if (!Number.isInteger(p) || p < 1 || p > 65535) {
      throw new Error(`invalid loopback port: ${p}`);
    }
    if (!seenLocal.has(p)) {
      seenLocal.add(p);
      out.push({ localPort: p, hostPort: p });
    }
  }
  for (const pm of portMaps ?? []) {
    if (!pm || !Number.isInteger(pm.localPort) || pm.localPort < 1 || pm.localPort > 65535) {
      throw new Error(`invalid loopback localPort: ${pm?.localPort}`);
    }
    if (!Number.isInteger(pm.hostPort) || pm.hostPort < 1 || pm.hostPort > 65535) {
      throw new Error(`invalid loopback hostPort: ${pm?.hostPort}`);
    }
    if (seenLocal.has(pm.localPort)) {
      throw new Error(`duplicate loopback localPort: ${pm.localPort}`);
    }
    seenLocal.add(pm.localPort);
    out.push({ localPort: pm.localPort, hostPort: pm.hostPort });
  }
  return out;
}

function waitPortsLines(ports) {
  const hexes = ports.map((p) => p.toString(16).toUpperCase().padStart(4, "0"));
  const checks = hexes.map((h) => `_srt_port_up ${h}`).join(" && ");
  return [
    "_srt_port_up() {",
    "  while read -r _ _l _r _st _; do",
    '    case "$_l:$_st" in *":$1:0A") return 0 ;; esac',
    "  done < /proc/net/tcp",
    "  return 1",
    "}",
    "_srt_since=",
    "while [ -r /proc/net/tcp ]; do",
    `  if ${checks}; then break; fi`,
    "  read -r _srt_now _srt_skip 2>/dev/null < /proc/uptime || break",
    '  _srt_s=${_srt_now%.*}',
    '  _srt_cs=${_srt_now#*.}',
    '  _srt_cs=${_srt_cs#0}',
    '  _srt_now=$((_srt_s * 100 + ${_srt_cs:-0}))',
    '  [ "$((_srt_now - ${_srt_since:=$_srt_now}))" -lt 200 ] || break',
    "  sleep 0.02 2>/dev/null || true",
    "done",
    `if [ -r /proc/net/tcp ] && ! (${checks}); then`,
    `  echo "srtwrap: loopback bridge failed to listen on port(s): ${ports.join(", ")}" >&2`,
    "  exit 1",
    "fi",
    "unset _srt_since _srt_now _srt_skip _srt_s _srt_cs",
  ];
}

function waitDevMuxLines(devMuxSocket) {
  const sock = shellQuote(devMuxSocket);
  return [
    "_srt_since=",
    `while [ ! -S ${sock} ] && kill -0 "$_srt_dmux_pid" 2>/dev/null; do`,
    "  read -r _srt_now _srt_skip 2>/dev/null < /proc/uptime || break",
    '  _srt_s=${_srt_now%.*}',
    '  _srt_cs=${_srt_now#*.}',
    '  _srt_cs=${_srt_cs#0}',
    '  _srt_now=$((_srt_s * 100 + ${_srt_cs:-0}))',
    '  [ "$((_srt_now - ${_srt_since:=$_srt_now}))" -lt 500 ] || break',
    "  sleep 0.05 2>/dev/null || true",
    "done",
    `if [ ! -S ${sock} ]; then`,
    `  printf 'srtwrap: dev-mux relay failed to listen on %s\\n' ${sock} >&2`,
    "  exit 1",
    "fi",
    "unset _srt_since _srt_now _srt_skip _srt_s _srt_cs",
  ];
}

export function buildSandboxPrelude({
  ports = [],
  portMaps = [],
  targetArgv,
  selfCheckCmd = null,
  devMuxCmd = null,
  devMuxSocket = null,
  gitAskPass = null,
  socatPath = "socat",
}) {
  const bridges = normalizeBridges(ports, portMaps);
  const target = formatCommand(targetArgv);
  const gitEnvLine = gitAskPass
    ? `export GIT_ASKPASS=${shellQuote(gitAskPass)} GIT_TERMINAL_PROMPT=0`
    : null;
  if (bridges.length === 0 && !devMuxCmd) {
    const parts = [];
    if (gitEnvLine) parts.push(gitEnvLine);
    if (selfCheckCmd) parts.push(`${selfCheckCmd} || exit $?`);
    parts.push(`exec ${target}`);
    return parts.join("\n");
  }
  const lines = [
    "_srt_bpids=''",
    "_srt_child=''",
    "_srt_cleanup() { [ -n \"$_srt_bpids\" ] && kill $_srt_bpids 2>/dev/null || true; }",
    "trap '_srt_rc=$?; _srt_cleanup; exit $_srt_rc' EXIT",
    'trap \'[ -n "$_srt_child" ] && kill -TERM "$_srt_child" 2>/dev/null || true\' TERM',
    'trap \'[ -n "$_srt_child" ] && kill -INT "$_srt_child" 2>/dev/null || true\' INT',
  ];
  if (gitEnvLine) {
    lines.push(gitEnvLine);
  }
  if (bridges.length > 0) {
    const socat = shellQuote(socatPath);
    lines.push(
      "_srt_auth=''",
      'if [ -n "${CLOUDSDK_PROXY_PASSWORD:-}" ]; then',
      '  _srt_auth=",proxyauth=${CLOUDSDK_PROXY_USERNAME}:${CLOUDSDK_PROXY_PASSWORD}"',
      "fi",
    );
    for (const { localPort, hostPort } of bridges) {
      lines.push(
        `${socat} TCP-LISTEN:${localPort},bind=127.0.0.1,reuseaddr,fork "PROXY:127.0.0.1:127.0.0.1:${hostPort},proxyport=3128\${_srt_auth}" >/dev/null &`,
        '_srt_bpids="$_srt_bpids $!"',
      );
    }
    lines.push(...waitPortsLines(bridges.map((b) => b.localPort)));
  }
  if (selfCheckCmd) {
    lines.push(`${selfCheckCmd} || exit $?`);
  }
  if (devMuxCmd) {
    if (devMuxSocket) {
      lines.push(`rm -f ${shellQuote(devMuxSocket)}`);
    }
    lines.push(
      `${devMuxCmd} &`,
      "_srt_dmux_pid=$!",
      '_srt_bpids="$_srt_bpids $_srt_dmux_pid"',
    );
    if (devMuxSocket) {
      lines.push(...waitDevMuxLines(devMuxSocket));
    }
  }
  lines.push(
    "exec 3<&0",
    `${target} <&3 3<&- &`,
    "_srt_child=$!",
    "exec 3<&-",
    'wait "$_srt_child"',
    "_srt_rc=$?",
    'while [ "$_srt_rc" -gt 128 ] && kill -0 "$_srt_child" 2>/dev/null; do',
    '  wait "$_srt_child"',
    "  _srt_rc=$?",
    "done",
    'exit "$_srt_rc"',
  );
  return lines.join("\n");
}
