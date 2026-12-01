#!/usr/bin/env bash
set -euo pipefail

DURATION="${1:-30}"
LABEL="${2:-run}"
OUT_DIR="${HOME}/Library/Application Support/MacMessenger/benchmarks"
mkdir -p "${OUT_DIR}"
TS="$(date +%Y%m%d-%H%M%S)"
OUT_FILE="${OUT_DIR}/${TS}_${LABEL}.log"

UI_PID="$(pgrep -x MacMessenger 2>/dev/null | head -n1 || true)"
DAEMON_PID="$(pgrep -x chatd 2>/dev/null | head -n1 || true)"

{
  echo "============================================================"
  echo "MacMessenger Energy & Wakeup Telemetry"
  echo "Timestamp : $(date)"
  echo "Label     : ${LABEL}"
  echo "Duration  : ${DURATION}s"
  echo "UI PID    : ${UI_PID:-not running}"
  echo "chatd PID : ${DAEMON_PID:-not running}"
  echo "============================================================"
  echo ""

  echo "[1/3] Process Memory (RSS) & State Snapshot"
  if [[ -n "${UI_PID}" || -n "${DAEMON_PID}" ]]; then
    PIDS="$(echo "${UI_PID},${DAEMON_PID}" | sed 's/^,//;s/,$//;s/,,/,/g')"
    ps -p "${PIDS}" -o pid,comm,%cpu,rss,vsz,state,etime | awk '
      NR==1 { printf "%-8s %-16s %-7s %-10s %-10s %-8s %s\n", $1,$2,$3,"RSS(MB)",$5,$6,$7; next }
      { printf "%-8s %-16s %-7s %-10.1f %-10s %-8s %s\n", $1,$2,$3,$4/1024,$5,$6,$7 }
    '
  else
    echo "Neither MacMessenger nor chatd is currently running."
  fi
  echo ""

  echo "[2/3] top Idle Wakeups (IDLEW) & Energy Impact over ${DURATION}s..."
  top -l 2 -s "${DURATION}" -stats pid,command,cpu,idlew,power,mem,state 2>/dev/null \
    | awk '
      /^PID/ { sample++; if (sample==2) print; next }
      sample==2 && ($2 ~ /^MacMessenger$/ || $2 ~ /^chatd$/) { print }
    ' || true
  echo ""

  echo "[3/3] Deep Hardware Telemetry (powermetrics)"
  if [[ "${EUID}" -eq 0 ]]; then
    MS="$((DURATION * 1000))"
    echo "Sampling powermetrics (tasks + GPU + energy) for ${DURATION}s..."
    powermetrics --samplers tasks --show-process-energy --show-process-gpu -n 1 -i "${MS}" 2>/dev/null \
      | grep -E "(^Name|MacMessenger|chatd|ALL_TASKS)" || true
  else
    echo "(Tip: run with sudo for exact Intel Pkg Idle Exits & Radeon GPU ms/s:"
    echo " sudo "${0}" ${DURATION} ${LABEL})"
  fi
  echo ""
  echo "Saved benchmark log to: ${OUT_FILE}"
} | tee "${OUT_FILE}"
