#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WATER_BIN="${WATER_BIN:-$ROOT/target/go-scenarios/water}"
WATER_SERVER_BIN="${WATER_SERVER_BIN:-$ROOT/target/go-scenarios/water-server}"
# Server-only scenarios also participate: GUI cleanup snapshots see these PIDs.
PYTHON="${WATER_PYTHON:-$HOME/.venv/bin/python}"
[[ -x "$PYTHON" ]] || PYTHON="$(command -v python3)"
if [[ "${1:-}" != "--gui-lock-held" ]]; then
  exec "$PYTHON" "$ROOT/scripts/water_test.py" bash "$0" --gui-lock-held "$@"
fi
shift
REQUIRE_ALL="${WATER_SCENARIO_REQUIRE_ALL:-0}"
TEST_SHELL="$(command -v zsh || true)"
[[ ! -x /opt/homebrew/bin/zsh ]] || TEST_SHELL=/opt/homebrew/bin/zsh
[[ -n "$TEST_SHELL" ]] || { echo "error: zsh is required for scenarios" >&2; exit 1; }
# Darwin Unix sockets have a short path limit; TMPDIR/runner paths can exceed it.
TMP_ROOT="$(mktemp -d /tmp/water-go-scenarios.XXXXXX)"
mkdir -p "$TMP_ROOT"

current_pid=""
current_socket=""
current_supervisor_socket=""
stop_supervisor() {
  local sup_socket="$1"
  [[ -n "$sup_socket" ]] || return 0
  "$PYTHON" - "$sup_socket" <<'PY' >/dev/null 2>&1 || true
import sys
sys.path.insert(0, "scripts")
from water_test import stop_owned_supervisor
stop_owned_supervisor(sys.argv[1])
PY
}
cleanup() {
  trap '' INT TERM
  trap - EXIT
  if [[ -n "$current_socket" && -S "$current_socket" ]]; then
    "$WATER_BIN" --socket "$current_socket" server shutdown >/dev/null 2>&1 || true
  fi
  if [[ -n "$current_pid" ]]; then
    kill "$current_pid" >/dev/null 2>&1 || true
    wait "$current_pid" >/dev/null 2>&1 || true
  fi
  stop_supervisor "$current_supervisor_socket"
  rm -rf "$TMP_ROOT"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [[ ! -x "$WATER_BIN" ]]; then
  echo "missing WATER_BIN: $WATER_BIN" >&2
  exit 1
fi
if [[ ! -x "$WATER_SERVER_BIN" ]]; then
  echo "missing WATER_SERVER_BIN: $WATER_SERVER_BIN" >&2
  exit 1
fi

config="$TMP_ROOT/config.json"
cat >"$config" <<JSON
{
  "startup": {
    "initial_workspace": false,
    "initial_terminal": false
  },
  "shell": {
    "program": "$TEST_SHELL",
    "args": ["-f"]
  },
  "server": {
    "detached": false,
    "auto_start": false,
    "detach_on_quit": false
  }
}
JSON

wait_ready() {
  local socket="$1"
  local log="$2"
  for _ in $(seq 1 200); do
    if "$WATER_BIN" --socket "$socket" ping >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.025
  done
  echo "Go scenario server did not become ready" >&2
  cat "$log" >&2 || true
  return 1
}

run_one() {
  local path="$1"
  local name
  name="$(basename "$path" .json)"
  local socket="$TMP_ROOT/$name.sock"
  local sup_socket="$TMP_ROOT/$name.pty-supervisor.sock"
  local log="$TMP_ROOT/$name.server.log"

  rm -f "$socket" "$sup_socket"
  WATER_PTY_SUPERVISOR_SOCKET="$sup_socket" "$WATER_SERVER_BIN"     --control-socket "$socket"     --config "$config"     --empty-workspace     >"$log" 2>&1 &
  current_pid=$!
  current_socket="$socket"
  current_supervisor_socket="$sup_socket"

  if ! wait_ready "$socket" "$log"; then
    return 1
  fi

  echo "==> Go scenario: $name"
  if ! "$WATER_BIN" --socket "$socket" scenario run "$path"; then
    echo "--- water-server log: $name ---" >&2
    cat "$log" >&2 || true
    return 1
  fi

  "$WATER_BIN" --socket "$socket" server shutdown >/dev/null 2>&1 || true
  wait "$current_pid" || {
    status=$?
    echo "water-server exited with status $status for $name" >&2
    cat "$log" >&2 || true
    return "$status"
  }
  stop_supervisor "$sup_socket"
  current_pid=""
  current_socket=""
  current_supervisor_socket=""
  rm -f "$socket" "$sup_socket"
}

require_executable() {
  local executable="$1"
  local scenario="$2"
  if [[ -x "$executable" ]]; then
    return 0
  fi
  if [[ "$REQUIRE_ALL" == "1" ]]; then
    echo "required scenario dependency is missing: $executable ($scenario)" >&2
    exit 1
  fi
  echo "==> Skipping $(basename "$scenario"): missing $executable"
  return 1
}

run_one "$ROOT/tests/scenarios/workspace_basic.json"
run_one "$ROOT/tests/scenarios/terminal_basic.json"

agent="$ROOT/tests/scenarios/agent_detection.json"
if require_executable /bin/zsh "$agent"; then
  run_one "$agent"
fi

zsh="$ROOT/tests/scenarios/terminal_zsh.json"
if require_executable /opt/homebrew/bin/zsh "$zsh"; then
  run_one "$zsh"
fi
