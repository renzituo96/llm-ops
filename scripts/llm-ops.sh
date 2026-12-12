#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# llm-ops 日常运维管理 CLI（透明支持 Docker 模式与 Native 单目录模式）
# ==============================================================================

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LLM_OPS_HOME="${LLM_OPS_HOME:-$(cd "${SCRIPT_DIR}/.." && pwd)}"
DEPLOY_DIR="${LLM_OPS_HOME}/deploy"
ENV_FILE="${DEPLOY_DIR}/.env"
CONFIG_FILE="${LLM_OPS_HOME}/config.yaml"
NATIVE_CTL="${LLM_OPS_HOME}/scripts/native-ctl.sh"

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
CYAN='\033[0;36m'
NC='\033[0m'

info()  { echo -e "${BLUE}[INFO]${NC} $*"; }
ok()    { echo -e "${GREEN}[OK]${NC} $*"; }
warn()  { echo -e "${YELLOW}[WARN]${NC} $*"; }
error() { echo -e "${RED}[ERROR]${NC} $*" >&2; }

if [[ -f "$ENV_FILE" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "$ENV_FILE"
  set +a
fi

LLM_OPS_MODE="${LLM_OPS_MODE:-docker}"
LLM_GUARD_PORT="${LLM_GUARD_PORT:-9108}"
PROMETHEUS_PORT="${PROMETHEUS_PORT:-9090}"
GRAFANA_PORT="${GRAFANA_PORT:-3001}"
ALERTMANAGER_PORT="${ALERTMANAGER_PORT:-9093}"
LLM_OPS_IMAGE="${LLM_OPS_IMAGE:-ghcr.io/renzituo96/llm-ops:latest}"

local_curl() {
  curl --noproxy '*' "$@"
}

compose_cmd() {
  (cd "$DEPLOY_DIR" && docker compose "$@")
}

usage() {
  cat <<EOF
LLM-Ops 轻量化大模型运维平台 CLI (当前模式: ${LLM_OPS_MODE})

用法: llm-ops <command> [args]

核心命令:
  up [--dcgm]            启动所有监控与自愈服务
  down                   停止所有服务（保留监控数据）
  restart                重启所有服务
  status                 查看组件运行状态与被监控大模型实时健康度
  logs [service]         查看日志（如 llm-ops logs llm-guard）
  discover [flags]       自动扫描本机任意自定义端口的大模型服务
                         示例: llm-ops discover -ports 18000,21434
  add-target             交互式添加自定义端口模型并零停机热加载
  reload                 热加载 config.yaml 与 Prometheus 规则（无需重启）
  incidents              查看自动自愈重启记录与故障现场快照文件
  test-alert             向已启用的所有告警渠道发送连通性测试消息
  doctor                 一键体检（内存占用、GPU 采集、端口与探活状态）
  update                 更新代码与组件并平滑重建
  uninstall              卸载平台（可选清理历史数据）
EOF
}

detect_public_ip_quick() {
  local cand=""
  if command -v curl >/dev/null 2>&1; then
    for u in "https://myip.ipip.net/s" "https://api.ipify.org" "https://ipv4.icanhazip.com" "https://ifconfig.me/ip"; do
      cand="$(curl -4 -fsSL --connect-timeout 2 --max-time 3 "$u" 2>/dev/null | tr -d '[:space:]' || true)"
      if [[ "$cand" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] && [[ ! "$cand" =~ ^(10\.|127\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[0-1])\.|100\.(6[4-9]|[7-9][0-9]|1[0-1][0-9]|12[0-7])\.|169\.254\.) ]]; then
        echo "$cand"
        return 0
      fi
    done
  fi
  echo "127.0.0.1"
}

cmd_up() {
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    LLM_OPS_HOME="$LLM_OPS_HOME" "$NATIVE_CTL" start
  else
    local extra=()
    [[ "${1:-}" == "--dcgm" ]] && extra+=("--profile" "dcgm")
    compose_cmd "${extra[@]}" up -d --remove-orphans
  fi
  local pub_ip
  pub_ip="$(detect_public_ip_quick)"
  ok "LLM-Ops 已启动 (Grafana: http://${pub_ip}:${GRAFANA_PORT} | Prometheus: http://${pub_ip}:${PROMETHEUS_PORT} | Alertmanager: http://${pub_ip}:${ALERTMANAGER_PORT})"
}

cmd_down() {
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    LLM_OPS_HOME="$LLM_OPS_HOME" "$NATIVE_CTL" stop
  else
    compose_cmd down
  fi
  ok "LLM-Ops 已停止"
}

cmd_restart() {
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    LLM_OPS_HOME="$LLM_OPS_HOME" "$NATIVE_CTL" restart
  else
    compose_cmd restart
  fi
  ok "LLM-Ops 已重启"
}

cmd_status() {
  echo -e "${CYAN}=== 服务运行状态 (${LLM_OPS_MODE} 模式) ===${NC}"
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    LLM_OPS_HOME="$LLM_OPS_HOME" "$NATIVE_CTL" status
  else
    compose_cmd ps
  fi
  echo ""
  echo -e "${CYAN}=== llm-guard 探活与自愈状态 ===${NC}"
  if command -v curl >/dev/null 2>&1; then
    local_curl -sS "http://127.0.0.1:${LLM_GUARD_PORT}/api/v1/status" || warn "llm-guard 尚未就绪"
    echo ""
  else
    warn "未安装 curl，无法拉取 /api/v1/status"
  fi
}

cmd_logs() {
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    LLM_OPS_HOME="$LLM_OPS_HOME" "$NATIVE_CTL" logs "${1:-llm-guard}"
  else
    compose_cmd logs -f --tail=100 "$@"
  fi
}

cmd_discover() {
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    "${LLM_OPS_HOME}/runtime/bin/llm-guard" discover "$@"
  else
    local flags=("--rm" "-v" "/var/run/docker.sock:/var/run/docker.sock")
    if [[ "$(uname -s)" == "Linux" ]]; then
      flags+=("--network" "host" "--pid" "host")
    fi
    docker run "${flags[@]}" "$LLM_OPS_IMAGE" discover "$@"
  fi
}

validate_config_file() {
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    "${LLM_OPS_HOME}/runtime/bin/llm-guard" check -config "$CONFIG_FILE" >/dev/null 2>&1
  else
    docker exec llm-ops-guard llm-guard check -config /etc/llm-ops/config.yaml >/dev/null 2>&1
  fi
}

cmd_add_target() {
  if [[ ! -f "$CONFIG_FILE" ]]; then
    error "未找到配置文件: ${CONFIG_FILE}"
    exit 1
  fi
  echo -e "${CYAN}=== 添加自定义端口大模型监控目标 ===${NC}"
  read -r -p "1. 模型接口地址（含自定义端口，例如 http://127.0.0.1:18000）: " t_url
  if [[ -z "$t_url" ]]; then
    error "模型地址不能为空"
    exit 1
  fi
  local default_port
  default_port="$(echo "$t_url" | grep -oE '[0-9]{2,5}' | tail -n1 || echo "custom")"
  read -r -p "2. 目标名称 [默认: llm-${default_port}]: " t_name
  t_name="${t_name:-llm-${default_port}}"

  read -r -p "3. 推理框架 (auto/vllm/ollama/sglang/llamacpp/tgi/xinference/lmdeploy/openai) [默认: auto]: " t_engine
  t_engine="${t_engine:-auto}"

  read -r -p "4. API Key（无鉴权直接回车）: " t_key
  read -r -p "5. 指定模型 ID（留空自动发现）: " t_model
  read -r -p "6. 自愈重启方式 (docker/systemd/command/none) [默认: none]: " t_heal
  t_heal="${t_heal:-none}"

  local h_enabled="false" h_docker="" h_systemd="" h_cmd=""
  case "$t_heal" in
    docker)
      read -r -p "   Docker 容器名: " h_docker
      [[ -n "$h_docker" ]] && h_enabled="true"
      ;;
    systemd)
      read -r -p "   Systemd 服务名（如 vllm.service）: " h_systemd
      [[ -n "$h_systemd" ]] && h_enabled="true"
      ;;
    command)
      read -r -p "   自定义重启命令: " h_cmd
      [[ -n "$h_cmd" ]] && h_enabled="true"
      ;;
  esac

  cp "$CONFIG_FILE" "${CONFIG_FILE}.bak"

  if grep -qE '^targets:\s*\[\s*\]' "$CONFIG_FILE"; then
    sed -i 's/^targets:\s*\[\s*\]/targets:/' "$CONFIG_FILE"
  fi

  local snippet
  snippet="$(cat <<EOF
  - name: "${t_name}"
    engine: "${t_engine}"
    base_url: "${t_url}"
    api_key: "${t_key}"
    model: "${t_model}"
    health_path: ""
    metrics_url: ""
    probe:
      l1_interval: "15s"
      l1_timeout: "5s"
      l2_enabled: true
      l2_interval: "60s"
      l2_timeout: "25s"
      l2_prompt: "hi"
      l2_max_tokens: 1
    heal:
      enabled: ${h_enabled}
      type: "${t_heal}"
      docker_container: "${h_docker}"
      systemd_service: "${h_systemd}"
      restart_command: "${h_cmd}"
      failure_threshold: 3
      cooldown: "2m"
      max_restarts: 3
      restart_window: "15m"
      snapshot_lines: 200
EOF
)"

  awk -v block="$snippet" '
    /^targets:[[:space:]]*$/ && !inserted {
      print
      print block
      inserted = 1
      next
    }
    { print }
  ' "$CONFIG_FILE" > "${CONFIG_FILE}.tmp" && cat "${CONFIG_FILE}.tmp" > "$CONFIG_FILE" && rm -f "${CONFIG_FILE}.tmp"

  if validate_config_file; then
    rm -f "${CONFIG_FILE}.bak"
    ok "配置校验通过，正在零停机热加载..."
    cmd_reload
  else
    error "新配置校验失败，已自动回滚到修改前备份！"
    cat "${CONFIG_FILE}.bak" > "$CONFIG_FILE" && rm -f "${CONFIG_FILE}.bak"
    exit 1
  fi
}

cmd_reload() {
  info "热加载 llm-guard 配置..."
  local_curl -sf -X POST "http://127.0.0.1:${LLM_GUARD_PORT}/api/v1/reload" && echo "" || warn "llm-guard 热加载失败"
  info "热加载 Prometheus 配置与告警规则..."
  local_curl -sf -X POST "http://127.0.0.1:${PROMETHEUS_PORT}/-/reload" && ok "Prometheus 热加载成功" || warn "Prometheus 热加载失败"
}

cmd_incidents() {
  echo -e "${CYAN}=== 最近自动自愈事件 (/api/v1/incidents) ===${NC}"
  local_curl -sS "http://127.0.0.1:${LLM_GUARD_PORT}/api/v1/incidents" || warn "无法连接 llm-guard"
  echo ""
  echo -e "${CYAN}=== 本地保存的故障现场快照 (${LLM_OPS_HOME}/incidents) ===${NC}"
  if [[ -d "${LLM_OPS_HOME}/incidents" ]]; then
    ls -lht "${LLM_OPS_HOME}/incidents" | head -n 20
  else
    echo "（暂无故障现场快照）"
  fi
}

cmd_test_alert() {
  info "发送告警通道连通性测试..."
  local_curl -sS -X POST "http://127.0.0.1:${LLM_GUARD_PORT}/api/v1/notify/test"
  echo ""
}

cmd_doctor() {
  echo -e "${CYAN}=== 1. LLM-Ops 自身资源开销体检 (${LLM_OPS_MODE} 模式) ===${NC}"
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    LLM_OPS_HOME="$LLM_OPS_HOME" "$NATIVE_CTL" status
  else
    docker stats --no-stream --format "table {{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}" \
      llm-ops-guard llm-ops-prometheus llm-ops-grafana llm-ops-alertmanager llm-ops-node-exporter 2>/dev/null || true
  fi

  echo ""
  echo -e "${CYAN}=== 2. 核心接口连通性 ===${NC}"
  for item in \
    "llm-guard|http://127.0.0.1:${LLM_GUARD_PORT}/healthz" \
    "Prometheus|http://127.0.0.1:${PROMETHEUS_PORT}/-/healthy" \
    "Alertmanager|http://127.0.0.1:${ALERTMANAGER_PORT}/-/healthy" \
    "Grafana|http://127.0.0.1:${GRAFANA_PORT}/api/health"; do
    local name="${item%%|*}"
    local url="${item#*|}"
    if local_curl -sf "$url" >/dev/null 2>&1; then
      ok "${name} 正常 (${url})"
    else
      error "${name} 异常 (${url})"
    fi
  done

  echo ""
  echo -e "${CYAN}=== 3. 动态自定义端口服务发现 (Prometheus HTTP SD) ===${NC}"
  local_curl -sS "http://127.0.0.1:${LLM_GUARD_PORT}/api/v1/sd/targets" || true
  echo ""
}

cmd_update() {
  if [[ -d "${LLM_OPS_HOME}/.git" ]]; then
    info "拉取最新源码..."
    git -C "$LLM_OPS_HOME" pull --ff-only || warn "git pull 跳过"
  fi
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    info "重新编译/更新 Native 运行时..."
    bash "${LLM_OPS_HOME}/scripts/install.sh" --mode native --dir "$LLM_OPS_HOME" --non-interactive
  else
    info "更新容器镜像并重建..."
    compose_cmd pull || true
    compose_cmd up -d --remove-orphans
  fi
  ok "更新完成"
}

cmd_uninstall() {
  warn "即将卸载 LLM-Ops 监控平台（安装目录: ${LLM_OPS_HOME}，模式: ${LLM_OPS_MODE}）"
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    LLM_OPS_HOME="$LLM_OPS_HOME" "$NATIVE_CTL" stop || true
    read -r -p "是否同时删除 runtime 二进制与历史监控数据? (y/N): " del_rt
    if [[ "$del_rt" =~ ^[Yy]$ ]]; then
      rm -rf "${LLM_OPS_HOME}/runtime"
    fi
  else
    read -r -p "是否同时删除 Prometheus/Grafana 历史监控数据卷? (y/N): " del_vol
    if [[ "$del_vol" =~ ^[Yy]$ ]]; then
      compose_cmd down -v
    else
      compose_cmd down
    fi
  fi
  rm -f /usr/local/bin/llm-ops "${HOME}/.local/bin/llm-ops" 2>/dev/null || true
  ok "服务与命令已卸载。如需彻底清除配置文件，请手动执行: rm -rf ${LLM_OPS_HOME}"
}

main() {
  local sub="${1:-help}"
  shift || true
  case "$sub" in
    up)         cmd_up "$@" ;;
    down)       cmd_down "$@" ;;
    restart)    cmd_restart "$@" ;;
    status)     cmd_status "$@" ;;
    logs)       cmd_logs "$@" ;;
    discover)   cmd_discover "$@" ;;
    add-target) cmd_add_target "$@" ;;
    reload)     cmd_reload "$@" ;;
    incidents)  cmd_incidents "$@" ;;
    test-alert) cmd_test_alert "$@" ;;
    doctor)     cmd_doctor "$@" ;;
    update)     cmd_update "$@" ;;
    uninstall)  cmd_uninstall "$@" ;;
    help|-h|--help) usage ;;
    *)          error "未知子命令: ${sub}"; usage; exit 1 ;;
  esac
}

main "$@"
