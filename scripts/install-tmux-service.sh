#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/install-tmux-service.sh [WORK_DIR]

Install tmux helper scripts into WORK_DIR (default: ~/.cc-connect):
  start.sh
  stop.sh
  status.sh
  restart.sh
  env.example.sh

If WORK_DIR/env.sh exists, start.sh will source it before launching cc-connect.
Use env.sh for proxy settings or other local-only environment overrides.
EOF
}

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  usage
  exit 0
fi

if [[ $# -gt 1 ]]; then
  usage >&2
  exit 1
fi

if ! command -v tmux >/dev/null 2>&1; then
  echo "Error: tmux is required but was not found in PATH." >&2
  exit 1
fi

BIN_PATH="$(command -v cc-connect || true)"
if [[ -z "${BIN_PATH}" ]]; then
  echo "Error: cc-connect was not found in PATH." >&2
  exit 1
fi

WORK_DIR="${1:-$HOME/.cc-connect}"
case "${WORK_DIR}" in
  "~")
    WORK_DIR="${HOME}"
    ;;
  "~/"*)
    WORK_DIR="${HOME}/${WORK_DIR#~/}"
    ;;
esac

mkdir -p "${WORK_DIR}" "${WORK_DIR}/logs" "${WORK_DIR}/run"
WORK_DIR="$(cd "${WORK_DIR}" && pwd -P)"

cat > "${WORK_DIR}/start.sh" <<EOF
#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="\$(cd -- "\$(dirname -- "\${BASH_SOURCE[0]}")" && pwd -P)"
RUN_DIR="\${ROOT_DIR}/run"
LOG_DIR="\${ROOT_DIR}/logs"
DEFAULT_LOG_FILE="\${LOG_DIR}/cc-connect.nohup.log"
DEFAULT_CONFIG_FILE="\${ROOT_DIR}/config.toml"
ENV_FILE="\${CC_CONNECT_ENV_FILE:-\${ROOT_DIR}/env.sh}"
DEFAULT_BIN_PATH="${BIN_PATH}"

if [[ -f "\${ENV_FILE}" ]]; then
  # shellcheck disable=SC1090
  source "\${ENV_FILE}"
fi

LOG_FILE="\${CC_CONNECT_LOG_FILE:-\${DEFAULT_LOG_FILE}}"
CONFIG_FILE="\${CC_CONNECT_CONFIG_FILE:-\${DEFAULT_CONFIG_FILE}}"
SESSION_NAME="\${CC_CONNECT_SESSION_NAME:-cc-connect}"
BIN_PATH="\${CC_CONNECT_BIN:-\${DEFAULT_BIN_PATH}}"

mkdir -p "\${RUN_DIR}" "\${LOG_DIR}"

if [[ ! -f "\${CONFIG_FILE}" ]]; then
  echo "cc-connect config not found: \${CONFIG_FILE}" >&2
  exit 1
fi

if [[ -z "\${BIN_PATH}" ]]; then
  BIN_PATH="\$(command -v cc-connect || true)"
fi

if [[ -z "\${BIN_PATH}" ]]; then
  echo "cc-connect binary not found. Set CC_CONNECT_BIN or add cc-connect to PATH." >&2
  exit 1
fi

if tmux has-session -t "\${SESSION_NAME}" 2>/dev/null; then
  echo "cc-connect is already running in tmux session \${SESSION_NAME}"
  exit 0
fi

printf -v TMUX_CMD '%q=%q %q=%q %q=%q %q=%q bash -lc %q' \
  ENV_FILE "\${ENV_FILE}" \
  BIN_PATH "\${BIN_PATH}" \
  CONFIG_FILE "\${CONFIG_FILE}" \
  LOG_FILE "\${LOG_FILE}" \
  'set -euo pipefail; if [[ -f "\$ENV_FILE" ]]; then source "\$ENV_FILE"; fi; exec "\$BIN_PATH" --config "\$CONFIG_FILE" >>"\$LOG_FILE" 2>&1'

tmux new-session -d -s "\${SESSION_NAME}" "\${TMUX_CMD}"

sleep 2
if tmux has-session -t "\${SESSION_NAME}" 2>/dev/null; then
  pane_pid="\$(tmux list-panes -t "\${SESSION_NAME}" -F '#{pane_pid}')"
  echo "cc-connect started in tmux session \${SESSION_NAME}"
  echo "pid: \${pane_pid}"
  echo "log: \${LOG_FILE}"
else
  echo "cc-connect failed to start, check \${LOG_FILE}" >&2
  exit 1
fi
EOF

cat > "${WORK_DIR}/stop.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
SESSION_NAME="${CC_CONNECT_SESSION_NAME:-cc-connect}"

if ! tmux has-session -t "${SESSION_NAME}" 2>/dev/null; then
  echo "cc-connect is not running"
  exit 0
fi

tmux kill-session -t "${SESSION_NAME}"
echo "cc-connect stopped"
EOF

cat > "${WORK_DIR}/status.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
LOG_FILE="${CC_CONNECT_LOG_FILE:-${ROOT_DIR}/logs/cc-connect.nohup.log}"
SESSION_NAME="${CC_CONNECT_SESSION_NAME:-cc-connect}"

if tmux has-session -t "${SESSION_NAME}" 2>/dev/null; then
  pane_pid="$(tmux list-panes -t "${SESSION_NAME}" -F '#{pane_pid}')"
  echo "cc-connect is running in tmux session ${SESSION_NAME}"
  echo "pid: ${pane_pid}"
  echo "log: ${LOG_FILE}"
  exit 0
fi

echo "cc-connect is not running"
exit 1
EOF

cat > "${WORK_DIR}/restart.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"

"${ROOT_DIR}/stop.sh"
"${ROOT_DIR}/start.sh"
EOF

cat > "${WORK_DIR}/env.example.sh" <<'EOF'
#!/usr/bin/env bash

# Copy this file to env.sh and uncomment the values you need.

# export CC_CONNECT_BIN="/usr/local/bin/cc-connect"
# export CC_CONNECT_CONFIG_FILE="$HOME/.cc-connect/config.toml"
# export CC_CONNECT_LOG_FILE="$HOME/.cc-connect/logs/cc-connect.nohup.log"
# export CC_CONNECT_SESSION_NAME="cc-connect"

# Optional proxy example:
# export http_proxy="http://127.0.0.1:7890"
# export https_proxy="http://127.0.0.1:7890"
# export all_proxy="http://127.0.0.1:7890"
EOF

chmod 0755 \
  "${WORK_DIR}/start.sh" \
  "${WORK_DIR}/stop.sh" \
  "${WORK_DIR}/status.sh" \
  "${WORK_DIR}/restart.sh"

echo "Installed tmux helper scripts into ${WORK_DIR}"
echo
echo "Commands:"
echo "  ${WORK_DIR}/start.sh"
echo "  ${WORK_DIR}/stop.sh"
echo "  ${WORK_DIR}/status.sh"
echo "  ${WORK_DIR}/restart.sh"
echo
echo "Optional local overrides:"
echo "  Copy ${WORK_DIR}/env.example.sh to ${WORK_DIR}/env.sh and edit as needed."
