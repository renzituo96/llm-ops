#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# LLM-Ops Native 模式进程与配置管理引擎（无需 Docker，无需 Systemd）
# 所有二进制、配置、数据与日志严格隔离在 ${LLM_OPS_HOME}/runtime/ 目录内
# ==============================================================================

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LLM_OPS_HOME="${LLM_OPS_HOME:-$(cd "${SCRIPT_DIR}/.." && pwd)}"
ENV_FILE="${LLM_OPS_HOME}/deploy/.env"
CONFIG_FILE="${LLM_OPS_HOME}/config.yaml"

RUNTIME_DIR="${LLM_OPS_HOME}/runtime"
BIN_DIR="${RUNTIME_DIR}/bin"
CONF_DIR="${RUNTIME_DIR}/conf"
DATA_DIR="${RUNTIME_DIR}/data"
RUN_DIR="${RUNTIME_DIR}/run"
GRAFANA_HOME="${RUNTIME_DIR}/grafana"

if [[ -f "$ENV_FILE" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "$ENV_FILE"
  set +a
fi

GRAFANA_PORT="${GRAFANA_PORT:-3001}"
PROMETHEUS_PORT="${PROMETHEUS_PORT:-9090}"
ALERTMANAGER_PORT="${ALERTMANAGER_PORT:-9093}"
LLM_GUARD_PORT="${LLM_GUARD_PORT:-9108}"
NODE_EXPORTER_PORT="${NODE_EXPORTER_PORT:-9100}"
GRAFANA_ADMIN_USER="${GRAFANA_ADMIN_USER:-admin}"
GRAFANA_ADMIN_PASSWORD="${GRAFANA_ADMIN_PASSWORD:-llmops123}"
PROMETHEUS_RETENTION_TIME="${PROMETHEUS_RETENTION_TIME:-7d}"
PROMETHEUS_RETENTION_SIZE="${PROMETHEUS_RETENTION_SIZE:-2GB}"
TZ="${TZ:-Asia/Shanghai}"

SERVICES=("llm-guard" "node-exporter" "alertmanager" "prometheus" "grafana")

ensure_dirs() {
  mkdir -p "$BIN_DIR" "$CONF_DIR" "${CONF_DIR}/grafana/provisioning/datasources" \
    "${CONF_DIR}/grafana/provisioning/dashboards" \
    "${DATA_DIR}/prometheus" "${DATA_DIR}/alertmanager" "${DATA_DIR}/grafana" \
    "$RUN_DIR" "${LLM_OPS_HOME}/incidents"
}

render_configs() {
  ensure_dirs

  # 1. Prometheus config for native localhost endpoints
  cat > "${CONF_DIR}/prometheus.yml" <<EOF
global:
  scrape_interval: 15s
  evaluation_interval: 15s
  scrape_timeout: 10s
  external_labels:
    platform: "llm-ops"
    mode: "native"

rule_files:
  - "${LLM_OPS_HOME}/deploy/prometheus/alerts.yml"

alerting:
  alertmanagers:
    - static_configs:
        - targets:
            - "127.0.0.1:${ALERTMANAGER_PORT}"

scrape_configs:
  - job_name: "llm-guard"
    metrics_path: /metrics
    static_configs:
      - targets:
          - "127.0.0.1:${LLM_GUARD_PORT}"

  - job_name: "node"
    static_configs:
      - targets:
          - "127.0.0.1:${NODE_EXPORTER_PORT}"

  - job_name: "llm-engines-native"
    scrape_interval: 15s
    http_sd_configs:
      - url: "http://127.0.0.1:${LLM_GUARD_PORT}/api/v1/sd/targets"
        refresh_interval: 30s

  - job_name: "prometheus"
    static_configs:
      - targets:
          - "127.0.0.1:${PROMETHEUS_PORT}"
EOF

  # 2. Alertmanager config pointing to local llm-guard webhook
  sed "s|http://llm-guard:[0-9]*|http://127.0.0.1:${LLM_GUARD_PORT}|g" \
    "${LLM_OPS_HOME}/deploy/alertmanager/alertmanager.yml" > "${CONF_DIR}/alertmanager.yml"

  # 3. Grafana datasource & dashboard provisioning pointing to local Prometheus & repo dashboards
  cat > "${CONF_DIR}/grafana/provisioning/datasources/prometheus.yml" <<EOF
apiVersion: 1

datasources:
  - name: Prometheus
    type: prometheus
    uid: prometheus
    access: proxy
    url: http://127.0.0.1:${PROMETHEUS_PORT}
    isDefault: true
    editable: true
    jsonData:
      httpMethod: POST
      timeInterval: "15s"
EOF

  cat > "${CONF_DIR}/grafana/provisioning/dashboards/dashboards.yml" <<EOF
apiVersion: 1

providers:
  - name: "LLM-Ops Dashboards"
    orgId: 1
    folder: "LLM-Ops"
    type: file
    disableDeletion: false
    editable: true
    updateIntervalSeconds: 30
    options:
      path: ${LLM_OPS_HOME}/deploy/grafana/dashboards
      foldersFromFilesStructure: false
EOF
}

is_running() {
  local svc="$1"
  local pid_file="${RUN_DIR}/${svc}.pid"
  if [[ -f "$pid_file" ]]; then
    local pid
    pid="$(cat "$pid_file" 2>/dev/null || true)"
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      return 0
    fi
  fi
  return 1
}

launch_bg() {
  local log_file="$1"
  local pid_file="$2"
  shift 2
  (
    # Close any inherited file descriptors > 2 so curl|bash / SSH / Web IDE terminals never hang
    if [[ -d /proc/self/fd ]]; then
      local fd_path fd
      for fd_path in /proc/self/fd/*; do
        fd="${fd_path##*/}"
        if [[ "$fd" =~ ^[0-9]+$ ]] && (( fd > 2 )); then
          eval "exec ${fd}>&-" 2>/dev/null || true
        fi
      done
    else
      exec 3>&- 4>&- 5>&- 6>&- 7>&- 8>&- 9>&- 2>/dev/null || true
    fi
    exec nohup "$@" >>"$log_file" 2>&1 </dev/null
  ) &
  local pid=$!
  disown "$pid" 2>/dev/null || true
  echo "$pid" > "$pid_file"
}

start_one() {
  local svc="$1"
  if is_running "$svc"; then
    return 0
  fi
  local log_file="${RUN_DIR}/${svc}.log"
  local pid_file="${RUN_DIR}/${svc}.pid"

  case "$svc" in
    llm-guard)
      launch_bg "$log_file" "$pid_file" \
        env TZ="$TZ" "${BIN_DIR}/llm-guard" serve -config "$CONFIG_FILE"
      ;;
    node-exporter)
      launch_bg "$log_file" "$pid_file" \
        env TZ="$TZ" "${BIN_DIR}/node_exporter" \
        --web.listen-address="127.0.0.1:${NODE_EXPORTER_PORT}" \
        --collector.disable-defaults \
        --collector.cpu \
        --collector.meminfo \
        --collector.loadavg \
        --collector.filesystem \
        --collector.filesystem.mount-points-exclude='^/(sys|proc|dev|run)($|/)' \
        --collector.diskstats \
        --collector.netdev \
        --collector.vmstat \
        --collector.uname
      ;;
    alertmanager)
      launch_bg "$log_file" "$pid_file" \
        env TZ="$TZ" "${BIN_DIR}/alertmanager" \
        --config.file="${CONF_DIR}/alertmanager.yml" \
        --storage.path="${DATA_DIR}/alertmanager" \
        --data.retention=72h \
        --web.listen-address="0.0.0.0:${ALERTMANAGER_PORT}" \
        --cluster.listen-address=""
      ;;
    prometheus)
      launch_bg "$log_file" "$pid_file" \
        env TZ="$TZ" "${BIN_DIR}/prometheus" \
        --config.file="${CONF_DIR}/prometheus.yml" \
        --storage.tsdb.path="${DATA_DIR}/prometheus" \
        --storage.tsdb.retention.time="${PROMETHEUS_RETENTION_TIME}" \
        --storage.tsdb.retention.size="${PROMETHEUS_RETENTION_SIZE}" \
        --web.listen-address="0.0.0.0:${PROMETHEUS_PORT}" \
        --web.enable-lifecycle
      ;;
    grafana)
      launch_bg "$log_file" "$pid_file" \
        env TZ="$TZ" \
        GF_SERVER_HTTP_PORT="$GRAFANA_PORT" \
        GF_PATHS_DATA="${DATA_DIR}/grafana" \
        GF_PATHS_LOGS="${RUN_DIR}/grafana-internal" \
        GF_PATHS_PLUGINS="${DATA_DIR}/grafana/plugins" \
        GF_PATHS_PROVISIONING="${CONF_DIR}/grafana/provisioning" \
        GF_SECURITY_ADMIN_USER="$GRAFANA_ADMIN_USER" \
        GF_SECURITY_ADMIN_PASSWORD="$GRAFANA_ADMIN_PASSWORD" \
        GF_USERS_ALLOW_SIGN_UP=false \
        GF_ANALYTICS_REPORTING_ENABLED=false \
        GF_ANALYTICS_CHECK_FOR_UPDATES=false \
        GF_ANALYTICS_CHECK_FOR_PLUGIN_UPDATES=false \
        GF_PLUGINS_PREINSTALL_DISABLED=true \
        GF_NEWS_NEWS_FEED_ENABLED=false \
        GF_DASHBOARDS_DEFAULT_HOME_DASHBOARD_PATH="${LLM_OPS_HOME}/deploy/grafana/dashboards/llm-stability.json" \
        "${GRAFANA_HOME}/bin/grafana" server --homepath="$GRAFANA_HOME"
      ;;
    *)
      echo "Unknown service: $svc" >&2
      return 1
      ;;
  esac
}

stop_one() {
  local svc="$1"
  local pid_file="${RUN_DIR}/${svc}.pid"
  if [[ ! -f "$pid_file" ]]; then
    return 0
  fi
  local pid
  pid="$(cat "$pid_file" 2>/dev/null || true)"
  if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.3
    done
    kill -9 "$pid" 2>/dev/null || true
  fi
  rm -f "$pid_file"
}

cmd_start() {
  render_configs
  for svc in "${SERVICES[@]}"; do
    start_one "$svc"
  done
}

cmd_stop() {
  for ((idx=${#SERVICES[@]}-1; idx>=0; idx--)); do
    stop_one "${SERVICES[$idx]}"
  done
}

cmd_restart() {
  cmd_stop
  cmd_start
}

cmd_status() {
  printf "%-18s %-10s %-10s %-10s %s\n" "SERVICE" "STATE" "PID" "CPU%" "MEMORY"
  echo "------------------------------------------------------------------"
  for svc in "${SERVICES[@]}"; do
    local pid_file="${RUN_DIR}/${svc}.pid"
    if is_running "$svc"; then
      local pid cpu rss_kb mem_mb
      pid="$(cat "$pid_file")"
      cpu="$(ps -p "$pid" -o %cpu= 2>/dev/null | tr -d ' ' || echo "0.0")"
      rss_kb="$(ps -p "$pid" -o rss= 2>/dev/null | tr -d ' ' || echo "0")"
      mem_mb="$(awk -v kb="${rss_kb:-0}" 'BEGIN { printf "%.1f MiB", kb/1024 }')"
      printf "%-18s %-10s %-10s %-10s %s\n" "$svc" "running" "$pid" "${cpu}%" "$mem_mb"
    else
      printf "%-18s %-10s %-10s %-10s %s\n" "$svc" "stopped" "-" "-" "-"
    fi
  done
}

cmd_logs() {
  local target="${1:-llm-guard}"
  local log_file="${RUN_DIR}/${target}.log"
  if [[ ! -f "$log_file" ]]; then
    echo "Log file not found: $log_file" >&2
    exit 1
  fi
  tail -n 100 -f "$log_file"
}

main() {
  local sub="${1:-status}"
  shift || true
  case "$sub" in
    render-configs) render_configs ;;
    start)          cmd_start ;;
    stop)           cmd_stop ;;
    restart)        cmd_restart ;;
    status)         cmd_status ;;
    logs)           cmd_logs "$@" ;;
    *)              echo "Usage: native-ctl.sh {render-configs|start|stop|restart|status|logs [svc]}" >&2; exit 1 ;;
  esac
}

main "$@"
