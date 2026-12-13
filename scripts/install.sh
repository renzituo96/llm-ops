#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# LLM-Ops 轻量化大模型运维平台一键安装部署脚本（纯 Docker 模式）
# 自动适配：
#   - 宿主机无 Docker：按国内加速源 / 国外官方源自动安装 Docker CE + Compose 并启动
#   - 宿主机已有 Docker：直接复用，继续走 Docker 模式部署（不修改已有 daemon.json）
#   - 自动适配 NVIDIA GPU / AMD ROCm GPU / 纯 CPU / Cloud Studio (DinD)
#
# 用法:
#   海外服务器: curl -fSL --connect-timeout 10 --max-time 30 https://raw.githubusercontent.com/renzituo96/llm-ops/main/scripts/install.sh | bash
#   国内服务器: curl -fSL --connect-timeout 10 --max-time 30 https://gh-proxy.com/https://raw.githubusercontent.com/renzituo96/llm-ops/main/scripts/install.sh | bash -s -- --cn
# ==============================================================================

LLM_OPS_REPO="${LLM_OPS_REPO:-renzituo96/llm-ops}"
LLM_OPS_BRANCH="${LLM_OPS_BRANCH:-main}"
LLM_OPS_DIR="${LLM_OPS_DIR:-}"
LLM_OPS_IMAGE="${LLM_OPS_IMAGE:-}"
LLM_OPS_MIRROR="${LLM_OPS_MIRROR:-auto}"       # auto | global | cn
LLM_OPS_PUBLIC_HOST="${LLM_OPS_PUBLIC_HOST:-}" # 可选：手动指定展示用的公网 IP 或域名

# ==============================================================================
# 可自定义的加速镜像源（若某个国内加速源失效，可通过环境变量覆盖或直接修改此处）
# ==============================================================================
LLM_OPS_GH_PROXY="${LLM_OPS_GH_PROXY:-}"                                               # 自定义 GitHub 加速前缀（非空时全局生效）
LLM_OPS_CN_GH_PROXY="${LLM_OPS_CN_GH_PROXY:-https://gh-proxy.com}"                     # 国内模式首选 GitHub 加速站
LLM_OPS_CN_GH_PROXY_BACKUP="${LLM_OPS_CN_GH_PROXY_BACKUP:-https://ghfast.top}"         # 备用 GitHub 加速站 1
LLM_OPS_CN_GH_PROXY_BACKUP2="${LLM_OPS_CN_GH_PROXY_BACKUP2:-https://gh-proxy.org}"     # 备用 GitHub 加速站 2
LLM_OPS_DOCKER_INSTALL_MIRROR="${LLM_OPS_DOCKER_INSTALL_MIRROR:-Aliyun}"               # 国内 Docker 安装脚本 --mirror 参数（Aliyun / AzureChinaCloud）
LLM_OPS_DOCKER_CE_MIRROR="${LLM_OPS_DOCKER_CE_MIRROR:-https://mirrors.aliyun.com/docker-ce}" # 国内 Docker CE 软件包镜像源
LLM_OPS_DOCKER_CE_MIRROR_BACKUP="${LLM_OPS_DOCKER_CE_MIRROR_BACKUP:-https://mirrors.tuna.tsinghua.edu.cn/docker-ce}" # 备用 Docker CE 软件包镜像源
LLM_OPS_DOCKER_DAEMON_MIRRORS="${LLM_OPS_DOCKER_DAEMON_MIRRORS:-https://docker.m.daocloud.io,https://docker.1ms.run}" # 仅在全新安装 Docker 时写入 daemon.json
LLM_OPS_DOCKER_REGISTRY_PREFIX="${LLM_OPS_DOCKER_REGISTRY_PREFIX:-}"                   # Docker Hub 公共镜像前缀（如 docker.m.daocloud.io/）
LLM_OPS_DEBIAN_MIRROR="${LLM_OPS_DEBIAN_MIRROR:-mirrors.aliyun.com}"                   # Docker 本地构建 Debian 软件源

EXTRA_PORTS=""
EXTRA_TARGETS=""
GRAFANA_PORT="${GRAFANA_PORT:-3001}"
PROMETHEUS_PORT="${PROMETHEUS_PORT:-9090}"
ALERTMANAGER_PORT="${ALERTMANAGER_PORT:-9093}"
LLM_GUARD_PORT="${LLM_GUARD_PORT:-9108}"
NODE_EXPORTER_PORT="${NODE_EXPORTER_PORT:-9100}"
GRAFANA_ADMIN_PASSWORD="${GRAFANA_ADMIN_PASSWORD:-llmops123}"
NON_INTERACTIVE=false
BUILD_LOCAL=false
ENABLE_DCGM=false
ENABLE_SYSTEMD_HEAL=false

FRESH_DOCKER_INSTALL=false
DOCKER_USE_SUDO=false

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
CYAN='\033[0;36m'
NC='\033[0m'

info()  { echo -e "${BLUE}[INFO]${NC} $*"; }
ok()    { echo -e "${GREEN}[OK]${NC} $*"; }
warn()  { echo -e "${YELLOW}[WARN]${NC} $*" >&2; }
error() { echo -e "${RED}[ERROR]${NC} $*" >&2; }

usage() {
  cat <<EOF
LLM-Ops 轻量化大模型运维平台一键安装脚本（纯 Docker 模式）

可选参数:
  --cn                        启用国内高速加速镜像源（阿里云 / 清华 TUNA / DaoCloud / GitHub 加速站）
  --mirror <auto|global|cn>   下载镜像区域（默认 auto：先测海外官方源，不通自动切换国内加速源）
  --dir <path>                安装目录（默认当前目录下的 ./llm-ops，防止 /opt 等目录不存在或无权限）
  --repo <owner/repo>         GitHub 仓库（默认: ${LLM_OPS_REPO}）
  --branch <branch>           分支名（默认: ${LLM_OPS_BRANCH}）
  --image <image:tag>         自定义 llm-guard 镜像地址
  --gh-proxy <url-prefix>     自定义 GitHub 下载加速前缀（如 https://ghfast.top/）
  --ports <p1,p2,...>         额外扫描的自定义模型端口（如 18000,21434,31000）
  --targets <u1,u2,...>       直接指定模型端点 URL（如 http://127.0.0.1:18000）
  --grafana-port <port>       Grafana 端口（默认: 3001）
  --prometheus-port <port>    Prometheus 端口（默认: 9090）
  --alertmanager-port <port>  Alertmanager 端口（默认: 9093）
  --grafana-password <pwd>    Grafana 初始密码（默认: llmops123）
  --public-host <ip|domain>   手动指定部署摘要展示的公网 IP 或域名（默认自动探测公网 IPv4）
  --build-local               强制本地构建 llm-guard 镜像（纯 Go 标准库，零外部依赖）
  --dcgm                      开启 NVIDIA 官方 DCGM Exporter
  --enable-systemd-heal       开启宿主机 Systemd 自愈权限
  --non-interactive           静默自动安装（跳过交互式提问）
  -h, --help                  显示帮助
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --cn)                    LLM_OPS_MIRROR="cn"; shift ;;
    --mirror)                LLM_OPS_MIRROR="$2"; shift 2 ;;
    --mode)
      if [[ "$2" != "docker" && "$2" != "auto" ]]; then
        error "当前版本已精简为纯 Docker 模式，不再支持 --mode $2（无 Docker 时会自动安装 Docker）"
        exit 1
      fi
      shift 2
      ;;
    --dir)                   LLM_OPS_DIR="$2"; shift 2 ;;
    --repo)                  LLM_OPS_REPO="$2"; shift 2 ;;
    --branch)                LLM_OPS_BRANCH="$2"; shift 2 ;;
    --image)                 LLM_OPS_IMAGE="$2"; shift 2 ;;
    --gh-proxy)              LLM_OPS_GH_PROXY="$2"; shift 2 ;;
    --ports)                 EXTRA_PORTS="$2"; shift 2 ;;
    --targets)               EXTRA_TARGETS="$2"; shift 2 ;;
    --grafana-port)          GRAFANA_PORT="$2"; shift 2 ;;
    --prometheus-port)       PROMETHEUS_PORT="$2"; shift 2 ;;
    --alertmanager-port)     ALERTMANAGER_PORT="$2"; shift 2 ;;
    --grafana-password)      GRAFANA_ADMIN_PASSWORD="$2"; shift 2 ;;
    --public-host)           LLM_OPS_PUBLIC_HOST="$2"; shift 2 ;;
    --build-local)           BUILD_LOCAL=true; shift ;;
    --dcgm)                  ENABLE_DCGM=true; shift ;;
    --enable-systemd-heal)   ENABLE_SYSTEMD_HEAL=true; shift ;;
    --non-interactive)       NON_INTERACTIVE=true; shift ;;
    -h|--help)               usage; exit 0 ;;
    *)                       error "未知参数: $1"; usage; exit 1 ;;
  esac
done

SCRIPT_STDOUT_IS_TTY=false
[[ -t 1 ]] && SCRIPT_STDOUT_IS_TTY=true

run_with_timeout() {
  local secs="$1"
  shift
  if command -v timeout >/dev/null 2>&1; then
    timeout "$secs" "$@"
  else
    "$@"
  fi
}

run_priv() {
  if [[ "$(id -u)" -eq 0 ]]; then
    "$@"
  elif command -v sudo >/dev/null 2>&1; then
    sudo "$@"
  else
    error "执行 '$*' 需要 root 或 sudo 权限，请使用 root 用户或安装 sudo 后重试。"
    exit 1
  fi
}

docker_exec() {
  if [[ "$DOCKER_USE_SUDO" == "true" ]]; then
    sudo docker "$@"
  else
    docker "$@"
  fi
}

docker_exec_timeout() {
  local secs="$1"
  shift
  if [[ "$DOCKER_USE_SUDO" == "true" ]]; then
    run_with_timeout "$secs" sudo docker "$@"
  else
    run_with_timeout "$secs" docker "$@"
  fi
}

refresh_docker_access() {
  if ! command -v docker >/dev/null 2>&1; then
    return 1
  fi
  if run_with_timeout 6 docker info >/dev/null 2>&1; then
    DOCKER_USE_SUDO=false
    return 0
  fi
  if [[ "$(id -u)" -ne 0 ]] && command -v sudo >/dev/null 2>&1 && run_with_timeout 6 sudo docker info >/dev/null 2>&1; then
    DOCKER_USE_SUDO=true
    return 0
  fi
  return 1
}

url_host() {
  echo "$1" | sed -E 's|^https?://([^/]+).*|\1|'
}

has_interactive_tty() {
  [[ "$NON_INTERACTIVE" != "true" ]] || return 1
  [[ "$SCRIPT_STDOUT_IS_TTY" == "true" ]] || return 1
  [[ -t 2 ]] || return 1
  (exec </dev/tty) 2>/dev/null || return 1
  return 0
}

ask() {
  local prompt="$1"
  local default_val="${2:-}"
  local timeout_sec="${3:-}"
  local reply=""
  if ! has_interactive_tty; then
    echo "$default_val"
    return
  fi
  # When invoked via `curl ... | bash` (stdin is a pipe), apply a short read timeout so Web terminals never hang
  if [[ -z "$timeout_sec" && ! -t 0 ]]; then
    timeout_sec="10"
  fi
  local rc=0
  if [[ -n "$timeout_sec" && "$timeout_sec" -gt 0 ]]; then
    if [[ -n "$default_val" ]]; then
      printf "%s [默认: %s, %ss无输入自动继续]: " "$prompt" "$default_val" "$timeout_sec" >&2
    else
      printf "%s [%ss无输入自动跳过]: " "$prompt" "$timeout_sec" >&2
    fi
    read -r -t "$timeout_sec" reply </dev/tty || rc=$?
    if (( rc > 128 )); then
      echo "" >&2
      warn "超过 ${timeout_sec}s 未输入，自动采用默认值: ${default_val:-空}"
    fi
  else
    if [[ -n "$default_val" ]]; then
      printf "%s [默认: %s]: " "$prompt" "$default_val" >&2
    else
      printf "%s: " "$prompt" >&2
    fi
    read -r reply </dev/tty || true
  fi
  echo "${reply:-$default_val}"
}

is_valid_archive() {
  local file="$1"
  [[ -s "$file" ]] || return 1
  if command -v gzip >/dev/null 2>&1; then
    gzip -t "$file" >/dev/null 2>&1
  else
    tar -tzf "$file" >/dev/null 2>&1
  fi
}

is_valid_elf() {
  local file="$1"
  [[ -s "$file" ]] || return 1
  local magic=""
  magic="$(od -An -tx1 -N4 "$file" 2>/dev/null | tr -d ' \n' || true)"
  if [[ -n "$magic" ]]; then
    [[ "$magic" == "7f454c46" ]]
    return $?
  fi
  ! head -c 64 "$file" 2>/dev/null | grep -qiE '<html|<!doctype|not found|rate limit'
}

is_valid_shell_script() {
  local file="$1"
  [[ -s "$file" ]] || return 1
  head -n 5 "$file" 2>/dev/null | grep -qE '^#!' && grep -q "docker" "$file" 2>/dev/null
}

validate_downloaded_file() {
  local dest="$1"
  local validator="$2"
  case "$validator" in
    archive) is_valid_archive "$dest" ;;
    elf)     is_valid_elf "$dest" ;;
    script)  is_valid_shell_script "$dest" ;;
    *)       [[ -s "$dest" ]] ;;
  esac
}

download_file() {
  local url="$1"
  local dest="$2"
  local min_speed="${3:-20480}"
  local speed_time="${4:-12}"
  local max_time="${5:-120}"
  local final_url="$url"
  if [[ -n "$LLM_OPS_GH_PROXY" && ( "$url" == https://github.com/* || "$url" == https://raw.githubusercontent.com/* ) ]]; then
    final_url="${LLM_OPS_GH_PROXY%/}/${url}"
  fi
  rm -f "$dest"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --connect-timeout 8 --max-time "$max_time" \
      --speed-time "$speed_time" --speed-limit "$min_speed" \
      -o "$dest" "$final_url"
  elif command -v wget >/dev/null 2>&1; then
    run_with_timeout "$max_time" wget -q --timeout=15 --tries=2 -O "$dest" "$final_url"
  else
    error "需要 curl 或 wget 来下载文件"
    exit 1
  fi
}

download_with_validation() {
  local dest="$1"
  local validator="$2"
  local fast_min_speed="$3"
  local fast_speed_time="$4"
  local fast_max_time="$5"
  shift 5
  local urls=("$@")
  local u="" host="" valid_urls=()

  for u in "${urls[@]}"; do
    [[ -z "$u" ]] && continue
    valid_urls+=("$u")
    host="$(url_host "$u")"
    info "  -> 尝试下载源: ${host} ..."
    if download_file "$u" "$dest" "$fast_min_speed" "$fast_speed_time" "$fast_max_time" 2>/dev/null && validate_downloaded_file "$dest" "$validator"; then
      return 0
    fi
    rm -f "$dest"
    warn "  -> 下载源 ${host} 超时、限速或内容异常，自动切换下一镜像..."
  done

  if (( fast_min_speed > 4096 && ${#valid_urls[@]} > 0 )); then
    warn "  -> 当前环境外网速率较低，启用低速兜底下载..."
    local tried=0
    for u in "${valid_urls[@]}"; do
      [[ -z "$u" ]] && continue
      host="$(url_host "$u")"
      info "  -> 低速兜底下载: ${host} (最长 240s)..."
      if download_file "$u" "$dest" 4096 25 240 2>/dev/null && validate_downloaded_file "$dest" "$validator"; then
        return 0
      fi
      rm -f "$dest"
      tried=$((tried + 1))
      (( tried >= 3 )) && break
    done
  fi
  return 1
}

download_small_any() {
  local dest="$1"
  shift
  download_with_validation "$dest" "archive" 4096 15 45 "$@"
}

is_port_in_use() {
  local port="$1"
  if command -v ss >/dev/null 2>&1; then
    ss -tln 2>/dev/null | grep -qE "[:.]${port}[[:space:]]"
    return $?
  elif command -v lsof >/dev/null 2>&1; then
    lsof -iTCP:"$port" -sTCP:LISTEN -Pn >/dev/null 2>&1
    return $?
  elif [[ -r /proc/net/tcp ]]; then
    local hex_port
    hex_port="$(printf '%04X' "$port")"
    grep -qiE "^[[:space:]]*[0-9]+:[[:space:]]+[0-9A-F]+:${hex_port}[[:space:]]+[0-9A-F:]+[[:space:]]+0A" /proc/net/tcp /proc/net/tcp6 2>/dev/null
    return $?
  else
    return 1
  fi
}

pick_free_port() {
  local name="$1"
  local port="$2"
  if ! is_port_in_use "$port"; then
    echo "$port"
    return
  fi
  warn "${name} 默认端口 ${port} 已被占用"
  local candidate=$((port + 1))
  while is_port_in_use "$candidate"; do
    candidate=$((candidate + 1))
  done
  if [[ "$NON_INTERACTIVE" == "true" || ! -t 0 ]] || ! has_interactive_tty; then
    warn "自动切换 ${name} 端口至 ${candidate}"
    echo "$candidate"
  else
    ask "请为 ${name} 指定可用端口" "$candidate" "15"
  fi
}

print_banner() {
  echo -e "${CYAN}"
  cat <<'EOF'
  _     _     __  __        ___
 | |   | |   |  \/  |      / _ \ _ __  ___
 | |   | |   | |\/| |_____| | | | '_ \/ __|
 | |___| |___| |  | |_____| |_| | |_) \__ \
 |_____|_____|_|  |_|      \___/| .__/|___/
                                |_|
  轻量化大模型运维与防挂自愈平台 (Docker 全自动部署 | NVIDIA & AMD GPU)
EOF
  echo -e "${NC}"
}

detect_network_mirror() {
  if [[ "$LLM_OPS_MIRROR" == "auto" ]]; then
    if command -v curl >/dev/null 2>&1 \
       && curl -fsSI --connect-timeout 3 --max-time 4 "https://github.com" >/dev/null 2>&1 \
       && curl -fsSI --connect-timeout 3 --max-time 4 "https://download.docker.com" >/dev/null 2>&1; then
      LLM_OPS_MIRROR="global"
      ok "网络探测: 可快速直连海外官方源，采用 [国外官方源] 模式"
    else
      LLM_OPS_MIRROR="cn"
      warn "网络探测: 直连海外官方源受限或超时，自动切换为 [国内高速加速源 (--cn)] 模式"
    fi
  elif [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
    ok "镜像策略: [国内高速加速源 (--cn)]"
  elif [[ "$LLM_OPS_MIRROR" == "global" ]]; then
    ok "镜像策略: [国外官方源 (global)]"
  else
    error "不支持的 --mirror: ${LLM_OPS_MIRROR}（可选 auto / global / cn）"
    exit 1
  fi
}

start_docker_daemon() {
  if refresh_docker_access; then
    return 0
  fi
  info "正在启动 Docker 守护进程..."
  if command -v systemctl >/dev/null 2>&1; then
    run_priv systemctl enable --now docker >/dev/null 2>&1 || run_priv systemctl start docker >/dev/null 2>&1 || true
  fi
  if ! refresh_docker_access && command -v service >/dev/null 2>&1; then
    run_priv service docker start >/dev/null 2>&1 || true
  fi
  local i
  for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
    if refresh_docker_access; then
      return 0
    fi
    sleep 1
  done
  return 1
}

configure_fresh_cn_daemon_json() {
  # Strictly only configure /etc/docker/daemon.json when THIS script freshly installed Docker in CN mode
  # AND /etc/docker/daemon.json does NOT already exist (never touch or restart an existing host Docker!)
  if [[ "$FRESH_DOCKER_INSTALL" != "true" || "$LLM_OPS_MIRROR" != "cn" ]]; then
    return 0
  fi
  if [[ -f /etc/docker/daemon.json ]]; then
    info "检测到已有 /etc/docker/daemon.json，保持原有配置不变"
    return 0
  fi

  local mirrors_json=""
  local m=""
  local mirror_arr=()
  IFS=',' read -r -a mirror_arr <<< "$LLM_OPS_DOCKER_DAEMON_MIRRORS"
  for m in "${mirror_arr[@]}"; do
    m="$(echo "$m" | tr -d '[:space:]')"
    [[ -z "$m" ]] && continue
    if [[ -n "$mirrors_json" ]]; then
      mirrors_json="${mirrors_json},
    \"${m}\""
    else
      mirrors_json="\"${m}\""
    fi
  done
  [[ -z "$mirrors_json" ]] && return 0

  info "国内全新安装 Docker：写入默认加速镜像配置 /etc/docker/daemon.json ..."
  run_priv mkdir -p /etc/docker
  local tmp_dj="/tmp/llm-ops-daemon-$$.json"
  cat > "$tmp_dj" <<EOF
{
  "registry-mirrors": [
    ${mirrors_json}
  ]
}
EOF
  run_priv cp "$tmp_dj" /etc/docker/daemon.json
  rm -f "$tmp_dj"
  if command -v systemctl >/dev/null 2>&1; then
    run_priv systemctl daemon-reload >/dev/null 2>&1 || true
    run_priv systemctl restart docker >/dev/null 2>&1 || true
  elif command -v service >/dev/null 2>&1; then
    run_priv service docker restart >/dev/null 2>&1 || true
  fi
  ok "已写入 /etc/docker/daemon.json 加速配置"
}

install_docker_compose_plugin() {
  if docker_exec compose version >/dev/null 2>&1; then
    return 0
  fi
  info "正在安装 Docker Compose v2 插件..."
  if command -v apt-get >/dev/null 2>&1; then
    run_priv apt-get update -qq >/dev/null 2>&1 || true
    run_priv env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker-compose-plugin >/dev/null 2>&1 || true
  elif command -v dnf >/dev/null 2>&1; then
    run_priv dnf install -y -q docker-compose-plugin >/dev/null 2>&1 || true
  elif command -v yum >/dev/null 2>&1; then
    run_priv yum install -y -q docker-compose-plugin >/dev/null 2>&1 || true
  fi
  if docker_exec compose version >/dev/null 2>&1; then
    ok "Docker Compose v2 插件已就绪"
    return 0
  fi

  # Fallback: install official static docker-compose v2 CLI plugin directly (works on 100% of Linux distros)
  local arch_raw
  arch_raw="$(uname -m)"
  case "$arch_raw" in
    x86_64|amd64)  arch_raw="x86_64" ;;
    aarch64|arm64) arch_raw="aarch64" ;;
    *)             error "不支持的 CPU 架构: ${arch_raw}"; exit 1 ;;
  esac
  local gh_p1="${LLM_OPS_GH_PROXY:-$LLM_OPS_CN_GH_PROXY}"
  local gh_p2="${LLM_OPS_CN_GH_PROXY_BACKUP}"
  local gh_p3="${LLM_OPS_CN_GH_PROXY_BACKUP2}"
  gh_p1="${gh_p1%/}"; gh_p2="${gh_p2%/}"; gh_p3="${gh_p3%/}"
  local compose_url="https://github.com/docker/compose/releases/latest/download/docker-compose-linux-${arch_raw}"
  local tmp_comp="/tmp/llm-ops-docker-compose-$$"
  if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
    download_with_validation "$tmp_comp" "elf" 51200 12 120 \
      "${gh_p1}/${compose_url}" "${gh_p2}/${compose_url}" "${gh_p3}/${compose_url}" "$compose_url"
  else
    download_with_validation "$tmp_comp" "elf" 51200 12 120 \
      "$compose_url" "${gh_p1}/${compose_url}" "${gh_p2}/${compose_url}"
  fi
  run_priv mkdir -p /usr/local/lib/docker/cli-plugins
  run_priv mv "$tmp_comp" /usr/local/lib/docker/cli-plugins/docker-compose
  run_priv chmod +x /usr/local/lib/docker/cli-plugins/docker-compose
  if ! docker_exec compose version >/dev/null 2>&1; then
    error "Docker Compose v2 插件安装失败，请手动安装后重试。"
    exit 1
  fi
  ok "Docker Compose v2 插件已安装就绪"
}

install_docker_via_pkg_manager() {
  local ce_mirror="https://download.docker.com"
  local ce_mirror_backup=""
  if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
    ce_mirror="${LLM_OPS_DOCKER_CE_MIRROR%/}"
    ce_mirror_backup="${LLM_OPS_DOCKER_CE_MIRROR_BACKUP%/}"
  fi

  local distro_id="" distro_codename=""
  if [[ -r /etc/os-release ]]; then
    # shellcheck disable=SC1091
    source /etc/os-release
    distro_id="${ID:-}"
    distro_codename="${VERSION_CODENAME:-}"
  fi

  if command -v apt-get >/dev/null 2>&1; then
    info "通过 apt 仓库安装 Docker CE (${ce_mirror})..."
    run_priv apt-get update -qq
    run_priv env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq ca-certificates curl gnupg >/dev/null
    local apt_distro="ubuntu"
    [[ "$distro_id" == "debian" ]] && apt_distro="debian"
    local installed_ce=false
    local repo_base=""
    for repo_base in "$ce_mirror" "$ce_mirror_backup"; do
      [[ -z "$repo_base" ]] && continue
      run_priv install -m 0755 -d /etc/apt/keyrings
      if curl -fsSL --connect-timeout 8 --max-time 20 "${repo_base}/linux/${apt_distro}/gpg" 2>/dev/null \
         | run_priv gpg --dearmor --yes -o /etc/apt/keyrings/docker.gpg 2>/dev/null; then
        run_priv chmod a+r /etc/apt/keyrings/docker.gpg
        local deb_arch
        deb_arch="$(dpkg --print-architecture)"
        echo "deb [arch=${deb_arch} signed-by=/etc/apt/keyrings/docker.gpg] ${repo_base}/linux/${apt_distro} ${distro_codename} stable" \
          | run_priv tee /etc/apt/sources.list.d/docker.list >/dev/null
        if run_priv apt-get update -qq >/dev/null 2>&1 \
           && run_priv env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin; then
          installed_ce=true
          break
        fi
        run_priv rm -f /etc/apt/sources.list.d/docker.list
      fi
    done
    if [[ "$installed_ce" != "true" ]]; then
      warn "Docker CE 仓库暂未适配当前发行版代号 (${distro_id}/${distro_codename})，回退安装系统仓库 docker.io..."
      run_priv apt-get update -qq
      run_priv env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker.io
    fi
  elif command -v dnf >/dev/null 2>&1 || command -v yum >/dev/null 2>&1; then
    local pkg_mgr="yum"
    command -v dnf >/dev/null 2>&1 && pkg_mgr="dnf"
    info "通过 ${pkg_mgr} 仓库安装 Docker CE (${ce_mirror})..."
    local repo_distro="centos"
    [[ "$distro_id" == "fedora" ]] && repo_distro="fedora"
    local repo_base="" installed_ce=false
    for repo_base in "$ce_mirror" "$ce_mirror_backup"; do
      [[ -z "$repo_base" ]] && continue
      if curl -fsSL --connect-timeout 8 --max-time 20 "${repo_base}/linux/${repo_distro}/docker-ce.repo" \
         -o /tmp/llm-ops-docker-ce.repo 2>/dev/null; then
        run_priv cp /tmp/llm-ops-docker-ce.repo /etc/yum.repos.d/docker-ce.repo
        rm -f /tmp/llm-ops-docker-ce.repo
        if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
          run_priv sed -i "s|https://download.docker.com|${repo_base}|g" /etc/yum.repos.d/docker-ce.repo
        fi
        if run_priv "$pkg_mgr" install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin; then
          installed_ce=true
          break
        fi
      fi
    done
    if [[ "$installed_ce" != "true" ]]; then
      error "无法通过 ${pkg_mgr} 自动安装 Docker CE，请检查系统软件源或手动安装 Docker 后重试。"
      exit 1
    fi
  else
    error "当前 Linux 发行版未检测到 apt/dnf/yum，请手动安装 Docker 与 Docker Compose 后重新运行脚本。"
    exit 1
  fi
}

install_docker_engine() {
  if [[ "$(uname -s)" != "Linux" ]]; then
    error "检测到非 Linux 系统 ($(uname -s)) 且未安装 Docker，请先安装 Docker Desktop 后再运行本脚本。"
    exit 1
  fi
  if [[ "$(id -u)" -ne 0 ]] && ! command -v sudo >/dev/null 2>&1; then
    error "自动安装 Docker 需要 root 或 sudo 权限，请切换 root 后重新执行。"
    exit 1
  fi

  FRESH_DOCKER_INSTALL=true
  local tmp_script="/tmp/llm-ops-get-docker-$$.sh"
  local gh_p1="${LLM_OPS_GH_PROXY:-$LLM_OPS_CN_GH_PROXY}"
  local gh_p2="${LLM_OPS_CN_GH_PROXY_BACKUP}"
  local gh_p3="${LLM_OPS_CN_GH_PROXY_BACKUP2}"
  gh_p1="${gh_p1%/}"; gh_p2="${gh_p2%/}"; gh_p3="${gh_p3%/}"
  local raw_docker_install="https://raw.githubusercontent.com/docker/docker-install/master/install.sh"

  local script_ok=false
  if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
    info "国内模式：正在通过加速源 (${LLM_OPS_DOCKER_INSTALL_MIRROR}) 自动安装 Docker CE + Compose..."
    if download_with_validation "$tmp_script" "script" 4096 15 45 \
         "${gh_p1}/${raw_docker_install}" \
         "${gh_p2}/${raw_docker_install}" \
         "${gh_p3}/${raw_docker_install}" \
         "https://get.docker.com"; then
      if run_priv sh "$tmp_script" --mirror "$LLM_OPS_DOCKER_INSTALL_MIRROR"; then
        script_ok=true
      else
        warn "Docker 官方安装脚本执行失败，自动切换为系统包管理器镜像源安装..."
      fi
    fi
  else
    info "海外模式：正在通过 Docker 官方源 (https://get.docker.com) 自动安装 Docker CE + Compose..."
    if download_with_validation "$tmp_script" "script" 4096 15 45 \
         "https://get.docker.com" \
         "$raw_docker_install"; then
      if run_priv sh "$tmp_script"; then
        script_ok=true
      else
        warn "Docker 官方安装脚本执行失败，自动切换为官方软件包仓库安装..."
      fi
    fi
  fi
  rm -f "$tmp_script"

  if [[ "$script_ok" != "true" ]] || ! command -v docker >/dev/null 2>&1; then
    install_docker_via_pkg_manager
  fi

  if [[ "$(id -u)" -ne 0 && -n "${USER:-}" ]]; then
    run_priv usermod -aG docker "$USER" >/dev/null 2>&1 || true
  fi
}

ensure_docker_ready() {
  info "1/6 检测网络区域与 Docker 运行环境..."
  detect_network_mirror

  if command -v docker >/dev/null 2>&1; then
    if refresh_docker_access && docker_exec compose version >/dev/null 2>&1; then
      ok "检测到已安装且可用的 Docker + Compose，继续走 Docker 模式部署（保持宿主机已有 Docker 配置不变）"
      return 0
    fi
    info "检测到已安装 Docker，正在检查守护进程与 Compose 插件..."
    if ! start_docker_daemon; then
      error "检测到 Docker CLI 但无法启动 Docker 守护进程 (dockerd)。若当前处于无特权/无 Systemd 的受限容器环境，请在具备 Docker 权限的宿主机或虚拟机上部署。"
      exit 1
    fi
    install_docker_compose_plugin
    ok "宿主机 Docker + Compose 已就绪（未修改宿主机已有 daemon.json）"
    return 0
  fi

  warn "未检测到 Docker，将自动安装 Docker CE 与 Docker Compose..."
  install_docker_engine
  configure_fresh_cn_daemon_json
  if ! start_docker_daemon; then
    error "Docker 已安装，但守护进程 (dockerd) 启动失败。请检查系统是否支持 systemd/dockerd（如在受限容器内无法运行嵌套 dockerd）。"
    exit 1
  fi
  install_docker_compose_plugin
  ok "Docker CE 与 Docker Compose 自动安装并启动成功！"
}

prepare_workspace() {
  info "2/6 准备项目目录与源码..."
  if [[ -z "$LLM_OPS_DIR" ]]; then
    if [[ -f "./deploy/docker-compose.yml" && -f "./Dockerfile" ]]; then
      LLM_OPS_DIR="$(pwd)"
      ok "检测到当前已在本地项目目录中: ${LLM_OPS_DIR}"
      return
    fi
    local cur_dir
    cur_dir="$(pwd)"
    if [[ "$cur_dir" != "/" && -w "$cur_dir" ]]; then
      LLM_OPS_DIR="${cur_dir}/llm-ops"
    elif [[ -n "${HOME:-}" && -d "${HOME}" && -w "${HOME}" ]]; then
      LLM_OPS_DIR="${HOME}/llm-ops"
    elif [[ "$(id -u)" -eq 0 && -d "/opt" && -w "/opt" ]]; then
      LLM_OPS_DIR="/opt/llm-ops"
    else
      LLM_OPS_DIR="/tmp/llm-ops"
    fi
  fi

  if [[ -d "${LLM_OPS_DIR}/.git" ]]; then
    info "目录 ${LLM_OPS_DIR} 已存在，拉取最新更新..."
    GIT_TERMINAL_PROMPT=0 GIT_HTTP_LOW_SPEED_LIMIT=5120 GIT_HTTP_LOW_SPEED_TIME=12 \
      run_with_timeout 25 git -C "$LLM_OPS_DIR" pull --ff-only || warn "git pull 跳过，保留本地文件"
  elif [[ -f "${LLM_OPS_DIR}/deploy/docker-compose.yml" ]]; then
    ok "复用已有目录: ${LLM_OPS_DIR}"
  else
    mkdir -p "$LLM_OPS_DIR"
    local cloned=false
    local gh_p1="${LLM_OPS_GH_PROXY:-$LLM_OPS_CN_GH_PROXY}"
    local gh_p2="${LLM_OPS_CN_GH_PROXY_BACKUP}"
    local gh_p3="${LLM_OPS_CN_GH_PROXY_BACKUP2}"
    gh_p1="${gh_p1%/}"; gh_p2="${gh_p2%/}"; gh_p3="${gh_p3%/}"
    local clone_urls=()
    if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
      clone_urls=(
        "${gh_p1}/https://github.com/${LLM_OPS_REPO}.git"
        "${gh_p2}/https://github.com/${LLM_OPS_REPO}.git"
        "${gh_p3}/https://github.com/${LLM_OPS_REPO}.git"
        "https://github.com/${LLM_OPS_REPO}.git"
      )
    else
      clone_urls=(
        "https://github.com/${LLM_OPS_REPO}.git"
        "${gh_p1}/https://github.com/${LLM_OPS_REPO}.git"
        "${gh_p2}/https://github.com/${LLM_OPS_REPO}.git"
      )
    fi

    if command -v git >/dev/null 2>&1; then
      for clone_url in "${clone_urls[@]}"; do
        info "  -> 尝试克隆源码: $(url_host "$clone_url") ..."
        if GIT_TERMINAL_PROMPT=0 GIT_HTTP_LOW_SPEED_LIMIT=5120 GIT_HTTP_LOW_SPEED_TIME=12 \
           run_with_timeout 30 git clone --depth 1 --branch "$LLM_OPS_BRANCH" "$clone_url" "$LLM_OPS_DIR" 2>/dev/null; then
          cloned=true
          break
        fi
        warn "  -> 克隆源 $(url_host "$clone_url") 超时或不可用，自动切换..."
        rm -rf "${LLM_OPS_DIR:?}"/* "${LLM_OPS_DIR:?}"/.[!.]* 2>/dev/null || true
      done
    fi
    if [[ "$cloned" != "true" ]]; then
      info "通过多镜像 tarball 下载源码..."
      local tmp_base="${TMPDIR:-/tmp}"
      [[ ! -d "$tmp_base" || ! -w "$tmp_base" ]] && tmp_base="${LLM_OPS_DIR}"
      local tmp_src="${tmp_base}/llm-ops-src-$$.tar.gz"
      local src_url="https://github.com/${LLM_OPS_REPO}/archive/refs/heads/${LLM_OPS_BRANCH}.tar.gz"
      if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
        download_small_any "$tmp_src" \
          "${gh_p1}/${src_url}" \
          "${gh_p2}/${src_url}" \
          "${gh_p3}/${src_url}" \
          "$src_url"
      else
        download_small_any "$tmp_src" \
          "$src_url" \
          "${gh_p1}/${src_url}" \
          "${gh_p2}/${src_url}" \
          "${gh_p3}/${src_url}"
      fi
      tar -xzf "$tmp_src" --strip-components=1 -C "$LLM_OPS_DIR"
      rm -f "$tmp_src"
    fi
  fi
  chmod +x "${LLM_OPS_DIR}/scripts/"*.sh
  ok "项目目录就绪: ${LLM_OPS_DIR}"
}

resolve_docker_registry_prefix() {
  local prefix="${LLM_OPS_DOCKER_REGISTRY_PREFIX}"
  if [[ -z "$prefix" && "$LLM_OPS_MIRROR" == "cn" ]]; then
    if ! grep -q "registry-mirrors" /etc/docker/daemon.json 2>/dev/null; then
      prefix="docker.m.daocloud.io/"
    fi
  fi
  echo "$prefix"
}

build_guard_docker_image() {
  local tag="$1"
  local build_args=()
  local docker_prefix
  docker_prefix="$(resolve_docker_registry_prefix)"
  if [[ -n "$docker_prefix" ]]; then
    info "Docker 构建启用公共基础镜像加速 (${docker_prefix})"
    build_args+=("--build-arg" "DOCKER_REGISTRY_PREFIX=${docker_prefix}")
  fi
  if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
    info "国内极速模式：Docker 构建启用 Debian 镜像加速 (${LLM_OPS_DEBIAN_MIRROR})"
    build_args+=("--build-arg" "DEBIAN_MIRROR=${LLM_OPS_DEBIAN_MIRROR}")
  elif ! curl -fsSL --connect-timeout 3 --max-time 4 "https://deb.debian.org/debian/dists/bookworm/Release" -o /dev/null 2>/dev/null; then
    if curl -fsSL --connect-timeout 3 --max-time 4 "https://${LLM_OPS_DEBIAN_MIRROR}/debian/dists/bookworm/Release" -o /dev/null 2>/dev/null; then
      info "检测到国内网络环境，构建自动启用 Debian 镜像加速 (${LLM_OPS_DEBIAN_MIRROR})"
      build_args+=("--build-arg" "DEBIAN_MIRROR=${LLM_OPS_DEBIAN_MIRROR}")
    fi
  fi
  docker_exec build "${build_args[@]}" -t "$tag" "$LLM_OPS_DIR"
}

prepare_guard_docker() {
  info "3/6 准备轻量化核心镜像 (llm-guard)..."
  local repo_lower
  repo_lower="$(echo "$LLM_OPS_REPO" | tr '[:upper:]' '[:lower:]')"
  if [[ -z "$LLM_OPS_IMAGE" ]]; then
    LLM_OPS_IMAGE="ghcr.io/${repo_lower}:latest"
  fi

  if [[ "$BUILD_LOCAL" == "true" ]]; then
    info "正在本地构建极简 llm-guard 镜像（纯 Go 标准库，零外部依赖）..."
    build_guard_docker_image "$LLM_OPS_IMAGE"
    ok "本地构建完成: ${LLM_OPS_IMAGE}"
    return
  fi

  local pull_timeout=90
  local try_pull=true
  if [[ "$LLM_OPS_MIRROR" == "cn" && "$LLM_OPS_IMAGE" == ghcr.io/* ]]; then
    pull_timeout=25
    if command -v curl >/dev/null 2>&1 && ! curl -sS --connect-timeout 3 --max-time 4 -o /dev/null "https://ghcr.io/v2/" 2>/dev/null; then
      try_pull=false
    fi
  fi

  if [[ "$try_pull" == "true" ]]; then
    info "尝试拉取最新预构建镜像 ${LLM_OPS_IMAGE} (超时 ${pull_timeout}s)..."
    if docker_exec_timeout "$pull_timeout" pull "$LLM_OPS_IMAGE"; then
      ok "已拉取最新预构建镜像: ${LLM_OPS_IMAGE}"
      return
    fi
  fi

  if docker_exec image inspect "$LLM_OPS_IMAGE" >/dev/null 2>&1; then
    warn "远端拉取超时或受限，复用本地已有镜像: ${LLM_OPS_IMAGE}"
    return
  fi

  warn "未能快速拉取远端镜像 ${LLM_OPS_IMAGE}，自动切换为本地极速构建..."
  LLM_OPS_IMAGE="llm-ops/llm-guard:local"
  build_guard_docker_image "$LLM_OPS_IMAGE"
  ok "本地构建完成: ${LLM_OPS_IMAGE}"
}

run_discover_cmd() {
  local fmt="$1"
  local args=("discover" "-format" "$fmt")
  [[ -n "$EXTRA_PORTS" ]] && args+=("-ports" "$EXTRA_PORTS")
  [[ -n "$EXTRA_TARGETS" ]] && args+=("-endpoints" "$EXTRA_TARGETS")

  local flags=("--rm" "-v" "/var/run/docker.sock:/var/run/docker.sock")
  if [[ "$(uname -s)" == "Linux" ]]; then
    flags+=("--network" "host" "--pid" "host")
  fi
  docker_exec_timeout 25 run "${flags[@]}" "$LLM_OPS_IMAGE" "${args[@]}" 2>/dev/null || true
}

discover_and_generate_config() {
  info "4/6 扫描本机大模型服务（全面兼容任意自定义端口、Docker/Systemd/裸进程）..."
  local config_file="${LLM_OPS_DIR}/config.yaml"
  mkdir -p "${LLM_OPS_DIR}/incidents"

  if [[ -f "$config_file" ]]; then
    local overwrite
    overwrite="$(ask "检测到已有 ${config_file}，是否覆盖重新生成? (y/N)" "N")"
    if [[ ! "$overwrite" =~ ^[Yy]$ ]]; then
      ok "保留现有配置文件: ${config_file}"
      return
    fi
    cp "$config_file" "${config_file}.bak.$(date +%Y%m%d%H%M%S)"
  fi

  local discovered_yaml=""
  discovered_yaml="$(run_discover_cmd yaml)"

  echo ""
  echo -e "${CYAN}--- 自动发现的大模型服务 ---${NC}"
  if [[ -n "$discovered_yaml" && "$discovered_yaml" != "targets: []"* ]]; then
    echo "$discovered_yaml" | awk '
      function flush_item() {
        if (name != "") {
          printf "  - %-18s engine=%-10s url=%-28s heal=%s\n", name, engine, url, heal
        }
        name=""; engine=""; url=""; heal="none"
      }
      /^[[:space:]]*- name:/ { flush_item(); sub(/^.*name:[[:space:]]*/, ""); gsub(/"/, ""); name=$0; next }
      /^[[:space:]]*engine:/ { sub(/^.*engine:[[:space:]]*/, ""); gsub(/"/, ""); engine=$0; next }
      /^[[:space:]]*base_url:/ { sub(/^.*base_url:[[:space:]]*/, ""); gsub(/"/, ""); url=$0; next }
      /^[[:space:]]*type:/ { sub(/^.*type:[[:space:]]*/, ""); gsub(/"/, ""); heal=$0; next }
      END { flush_item() }
    '
  else
    echo "（暂未自动发现运行中的大模型，稍后可随时执行 llm-ops add-target 添加）"
  fi
  echo ""

  local custom_targets_yaml=""
  if has_interactive_tty; then
    local add_more
    add_more="$(ask "是否手动补充自定义端口/远程服务器上的大模型端点? (y/N)" "N")"
    while [[ "$add_more" =~ ^[Yy]$ ]]; do
      local t_name t_url t_engine t_heal t_key
      t_url="$(ask "请输入模型接口地址（含自定义端口，例如 http://127.0.0.1:18000）" "" "60")"
      [[ -z "$t_url" ]] && break
      t_name="$(ask "给这个模型起个监控名称" "llm-custom-$(echo "$t_url" | grep -oE '[0-9]{2,5}' | tail -n1 || echo 1)" "60")"
      t_engine="$(ask "推理框架 (auto/vllm/ollama/sglang/llamacpp/tgi/xinference/lmdeploy/openai)" "auto" "60")"
      t_key="$(ask "API Key（无鉴权直接回车）" "" "60")"
      t_heal="$(ask "自愈重启方式 (docker/systemd/command/none)" "none" "60")"
      local h_enabled="false" h_docker="" h_systemd="" h_cmd=""
      if [[ "$t_heal" == "docker" ]]; then
        h_docker="$(ask "对应的 Docker 容器名" "" "60")"
        [[ -n "$h_docker" ]] && h_enabled="true"
      elif [[ "$t_heal" == "systemd" ]]; then
        h_systemd="$(ask "对应的 Systemd 服务名（如 vllm.service）" "" "60")"
        [[ -n "$h_systemd" ]] && h_enabled="true"
      elif [[ "$t_heal" == "command" ]]; then
        h_cmd="$(ask "自定义重启命令" "" "60")"
        [[ -n "$h_cmd" ]] && h_enabled="true"
      fi

      custom_targets_yaml+="  - name: \"${t_name}\"
    engine: \"${t_engine}\"
    base_url: \"${t_url}\"
    api_key: \"${t_key}\"
    model: \"\"
    health_path: \"\"
    metrics_url: \"\"
    probe:
      l1_interval: \"15s\"
      l1_timeout: \"5s\"
      l2_enabled: true
      l2_interval: \"60s\"
      l2_timeout: \"25s\"
      l2_prompt: \"hi\"
      l2_max_tokens: 1
    heal:
      enabled: ${h_enabled}
      type: \"${t_heal}\"
      docker_container: \"${h_docker}\"
      systemd_service: \"${h_systemd}\"
      restart_command: \"${h_cmd}\"
      failure_threshold: 3
      cooldown: \"2m\"
      max_restarts: 3
      restart_window: \"15m\"
      snapshot_lines: 200
"
      add_more="$(ask "继续添加下一个自定义端口模型? (y/N)" "N")"
    done
  fi

  local feishu_en="false" feishu_url=""
  local ding_en="false" ding_url=""
  local wecom_en="false" wecom_url=""
  if has_interactive_tty; then
    local setup_alert
    setup_alert="$(ask "是否现在配置告警机器人 Webhook（飞书/钉钉/企业微信，稍后也可改 config.yaml）? (y/N)" "N")"
    if [[ "$setup_alert" =~ ^[Yy]$ ]]; then
      feishu_url="$(ask "飞书机器人 Webhook URL（不配直接回车）" "" "60")"
      [[ -n "$feishu_url" ]] && feishu_en="true"
      ding_url="$(ask "钉钉机器人 Webhook URL（不配直接回车）" "" "60")"
      [[ -n "$ding_url" ]] && ding_en="true"
      wecom_url="$(ask "企业微信机器人 Webhook URL（不配直接回车）" "" "60")"
      [[ -n "$wecom_url" ]] && wecom_en="true"
    fi
  fi

  local targets_block="targets: []"
  local disc_entries=""
  if [[ -n "$discovered_yaml" && "$discovered_yaml" != "targets: []"* ]]; then
    disc_entries="$(echo "$discovered_yaml" | sed '1d')"
  fi
  if [[ -n "$disc_entries" || -n "$custom_targets_yaml" ]]; then
    targets_block="targets:
${disc_entries}
${custom_targets_yaml}"
  fi

  cat > "$config_file" <<EOF
# LLM-Ops 自动生成的配置文件（修改后执行 llm-ops reload 零停机热加载）
server:
  listen: ":${LLM_GUARD_PORT}"
  log_level: "info"
  incident_dir: "/var/lib/llm-ops/incidents"
  max_incident_files: 50

collector:
  gpu_enabled: true
  gpu_interval: "15s"
  docker_enabled: true
  docker_socket: "/var/run/docker.sock"
  docker_interval: "15s"

${targets_block}

notify:
  title_prefix: "[LLM-Ops]"
  timeout: "10s"
  feishu:
    enabled: ${feishu_en}
    webhook_url: "${feishu_url}"
    secret: ""
  dingtalk:
    enabled: ${ding_en}
    webhook_url: "${ding_url}"
    secret: ""
  wecom:
    enabled: ${wecom_en}
    webhook_url: "${wecom_url}"
  telegram:
    enabled: false
    bot_token: ""
    chat_id: ""
    api_base: "https://api.telegram.org"
  slack:
    enabled: false
    webhook_url: ""
  email:
    enabled: false
    smtp_host: ""
    smtp_port: 587
    username: ""
    password: ""
    from: ""
    to: []
    use_tls: false
  webhook:
    enabled: false
    url: ""
    bearer_token: ""
EOF

  ok "已生成配置文件: ${config_file}"
}

find_host_nvml_lib() {
  local cand=""
  if command -v ldconfig >/dev/null 2>&1; then
    cand="$(ldconfig -p 2>/dev/null | awk '/libnvidia-ml\.so\.1/ {print $NF; exit}' || true)"
    if [[ -n "$cand" && -r "$cand" ]]; then
      readlink -f "$cand" 2>/dev/null || echo "$cand"
      return 0
    fi
  fi
  for cand in \
    /usr/lib/x86_64-linux-gnu/libnvidia-ml.so.1 \
    /usr/lib/aarch64-linux-gnu/libnvidia-ml.so.1 \
    /usr/lib64/libnvidia-ml.so.1 \
    /lib/x86_64-linux-gnu/libnvidia-ml.so.1 \
    /lib/aarch64-linux-gnu/libnvidia-ml.so.1 \
    /usr/local/nvidia/lib64/libnvidia-ml.so.1; do
    if [[ -r "$cand" ]]; then
      readlink -f "$cand" 2>/dev/null || echo "$cand"
      return 0
    fi
  done
  return 1
}

try_setup_nvidia_direct_overlay() {
  local smi_bin nvml_lib
  smi_bin="$(command -v nvidia-smi 2>/dev/null || true)"
  [[ -n "$smi_bin" ]] && smi_bin="$(readlink -f "$smi_bin" 2>/dev/null || echo "$smi_bin")"
  nvml_lib="$(find_host_nvml_lib || true)"
  if [[ -z "$smi_bin" || ! -x "$smi_bin" || -z "$nvml_lib" || ! -r "$nvml_lib" || ! -e /dev/nvidiactl ]]; then
    return 1
  fi

  local gpu_devs=("/dev/nvidiactl")
  local dev=""
  for dev in /dev/nvidia[0-9]*; do
    if [[ -e "$dev" && "$dev" =~ ^/dev/nvidia[0-9]+$ ]]; then
      gpu_devs+=("$dev")
    fi
  done
  if (( ${#gpu_devs[@]} < 2 )); then
    return 1
  fi

  local dev_args=()
  for dev in "${gpu_devs[@]}"; do
    dev_args+=("--device" "${dev}:${dev}")
  done

  if ! docker_exec_timeout 12 run --rm "${dev_args[@]}" \
       -v "${smi_bin}:/usr/bin/nvidia-smi:ro" \
       -v "${nvml_lib}:/usr/local/nvidia/lib/libnvidia-ml.so.1:ro" \
       -e "LD_LIBRARY_PATH=/usr/local/nvidia/lib" \
       --entrypoint nvidia-smi "$LLM_OPS_IMAGE" -L >/dev/null 2>&1; then
    return 1
  fi

  local direct_file="${LLM_OPS_DIR}/deploy/docker-compose.gpu-direct.yml"
  {
    echo "# 自动生成的轻量 NVIDIA 直通叠加配置（免 nvidia-container-toolkit，0 显存占用）"
    echo "services:"
    echo "  llm-guard:"
    echo "    devices:"
    for dev in "${gpu_devs[@]}"; do
      echo "      - \"${dev}:${dev}\""
    done
    echo "    volumes:"
    echo "      - \"${smi_bin}:/usr/bin/nvidia-smi:ro\""
    echo "      - \"${nvml_lib}:/usr/local/nvidia/lib/libnvidia-ml.so.1:ro\""
    echo "    environment:"
    echo "      - LD_LIBRARY_PATH=/usr/local/nvidia/lib"
  } > "$direct_file"
  return 0
}

start_docker_stack() {
  info "5/6 检测端口、GPU 能力并启动 Docker 监控告警栈..."

  if [[ -f "${LLM_OPS_DIR}/deploy/.env" ]]; then
    (cd "${LLM_OPS_DIR}/deploy" && docker_exec compose down --remove-orphans >/dev/null 2>&1 || true)
  fi
  docker_exec rm -f llm-ops-guard llm-ops-prometheus llm-ops-alertmanager llm-ops-grafana llm-ops-node-exporter llm-ops-dcgm-exporter >/dev/null 2>&1 || true
  rm -f "${LLM_OPS_DIR}/deploy/docker-compose.gpu-direct.yml"

  GRAFANA_PORT="$(pick_free_port "Grafana" "$GRAFANA_PORT")"
  PROMETHEUS_PORT="$(pick_free_port "Prometheus" "$PROMETHEUS_PORT")"
  ALERTMANAGER_PORT="$(pick_free_port "Alertmanager" "$ALERTMANAGER_PORT")"
  LLM_GUARD_PORT="$(pick_free_port "llm-guard" "$LLM_GUARD_PORT")"

  local compose_files="docker-compose.yml"
  if [[ "$(uname -s)" == "Linux" ]]; then
    compose_files="${compose_files}:docker-compose.host-net.yml"
    ok "Linux 环境自动启用非特权 host-net 模式（支持 127.0.0.1 自定义端口，保持宿主机隔离）"
    if [[ -r /proc/1/mountinfo ]] && awk '$5 == "/" { for (i=7; i<=NF && $i != "-"; i++) if ($i ~ /^(shared|master):/) { found=1; exit } } END { exit !found }' /proc/1/mountinfo 2>/dev/null; then
      compose_files="${compose_files}:docker-compose.node-rootfs.yml"
      ok "宿主机根挂载支持 rslave，已启用全盘挂载点监控 (docker-compose.node-rootfs.yml)"
    else
      info "检测到容器嵌套/非共享根挂载（如 Cloud Studio/DinD/WSL2），node-exporter 自动采用免 rslave 兼容模式"
    fi
    if [[ "$ENABLE_SYSTEMD_HEAL" == "true" ]] || grep -qE 'type:\s*"systemd"' "${LLM_OPS_DIR}/config.yaml" 2>/dev/null; then
      compose_files="${compose_files}:docker-compose.systemd.yml"
      ok "检测到 Systemd 自愈目标，已按需启用 docker-compose.systemd.yml"
    fi
  fi

  if command -v nvidia-smi >/dev/null 2>&1; then
    local gpu_ready=false
    if docker_exec info 2>/dev/null | grep -qiE "Runtimes:.*nvidia|nvidia"; then
      info "检测到 NVIDIA GPU 与容器运行时，正在进行 0 显存容器探针自检..."
      if docker_exec_timeout 12 run --rm --gpus 'all,capabilities=utility' --entrypoint nvidia-smi "$LLM_OPS_IMAGE" -L >/dev/null 2>&1; then
        compose_files="${compose_files}:docker-compose.gpu.yml"
        ok "NVIDIA 容器运行时自检通过，已启用 0 显存占用 GPU 指标采集 (docker-compose.gpu.yml)"
        gpu_ready=true
      else
        warn "NVIDIA 容器运行时 --gpus 启动自检未通过（常见于嵌套 DinD / Cloud Studio），自动切换免 toolkit 轻量直通..."
      fi
    fi
    if [[ "$gpu_ready" != "true" ]]; then
      if try_setup_nvidia_direct_overlay; then
        compose_files="${compose_files}:docker-compose.gpu-direct.yml"
        ok "免 toolkit 轻量直通自检通过，已启用 0 显存占用 NVIDIA GPU 指标采集 (docker-compose.gpu-direct.yml)"
        gpu_ready=true
      else
        warn "NVIDIA GPU 容器采集探测未通过，自动降级为纯 CPU 监控模式（不影响大模型健康探活与自愈）"
      fi
    fi
  elif command -v rocm-smi >/dev/null 2>&1 || [[ -x /opt/rocm/bin/rocm-smi ]]; then
    if [[ -e /dev/kfd && -d /dev/dri ]]; then
      compose_files="${compose_files}:docker-compose.rocm.yml"
      ok "检测到 AMD ROCm GPU，已启用 0 显存占用 ROCm GPU 指标采集"
    fi
  else
    info "未检测到 GPU，自动以纯 CPU 轻量模式运行"
  fi

  local docker_registry_prefix
  docker_registry_prefix="$(resolve_docker_registry_prefix)"
  if [[ -n "$docker_registry_prefix" ]]; then
    info "Docker 监控栈启用镜像加速前缀: ${docker_registry_prefix}"
  fi

  cat > "${LLM_OPS_DIR}/deploy/.env" <<EOF
LLM_OPS_IMAGE=${LLM_OPS_IMAGE}
DOCKER_REGISTRY_PREFIX=${docker_registry_prefix}
LLM_OPS_CONFIG_DIR=${LLM_OPS_DIR}
LLM_OPS_INCIDENT_DIR=${LLM_OPS_DIR}/incidents
COMPOSE_FILE=${compose_files}
GRAFANA_PORT=${GRAFANA_PORT}
PROMETHEUS_PORT=${PROMETHEUS_PORT}
ALERTMANAGER_PORT=${ALERTMANAGER_PORT}
LLM_GUARD_PORT=${LLM_GUARD_PORT}
NODE_EXPORTER_PORT=${NODE_EXPORTER_PORT}
DCGM_PORT=9400
GRAFANA_ADMIN_USER=admin
GRAFANA_ADMIN_PASSWORD=${GRAFANA_ADMIN_PASSWORD}
PROMETHEUS_RETENTION_TIME=7d
PROMETHEUS_RETENTION_SIZE=2GB
TZ=Asia/Shanghai
EOF

  if [[ "$(uname -s)" == "Linux" ]]; then
    sed -i.bak "s|listen: \":[0-9]*\"|listen: \":${LLM_GUARD_PORT}\"|" "${LLM_OPS_DIR}/config.yaml" && rm -f "${LLM_OPS_DIR}/config.yaml.bak"
    sed -i.bak "s|llm-guard:[0-9]*|llm-guard:${LLM_GUARD_PORT}|g" "${LLM_OPS_DIR}/deploy/prometheus/prometheus.yml" && rm -f "${LLM_OPS_DIR}/deploy/prometheus/prometheus.yml.bak"
    sed -i.bak "s|llm-guard:[0-9]*|llm-guard:${LLM_GUARD_PORT}|g" "${LLM_OPS_DIR}/deploy/alertmanager/alertmanager.yml" && rm -f "${LLM_OPS_DIR}/deploy/alertmanager/alertmanager.yml.bak"
  else
    sed -i.bak "s|listen: \":[0-9]*\"|listen: \":9108\"|" "${LLM_OPS_DIR}/config.yaml" && rm -f "${LLM_OPS_DIR}/config.yaml.bak"
    sed -i.bak "s|llm-guard:[0-9]*|llm-guard:9108|g" "${LLM_OPS_DIR}/deploy/prometheus/prometheus.yml" && rm -f "${LLM_OPS_DIR}/deploy/prometheus/prometheus.yml.bak"
    sed -i.bak "s|llm-guard:[0-9]*|llm-guard:9108|g" "${LLM_OPS_DIR}/deploy/alertmanager/alertmanager.yml" && rm -f "${LLM_OPS_DIR}/deploy/alertmanager/alertmanager.yml.bak"
  fi

  local profile_args=()
  [[ "$ENABLE_DCGM" == "true" ]] && profile_args+=("--profile" "dcgm")

  (cd "${LLM_OPS_DIR}/deploy" && docker_exec compose "${profile_args[@]}" up -d --remove-orphans)
  ok "Docker 监控栈已全部启动"
}

install_cli() {
  info "6/6 安装全局运维命令 llm-ops..."
  chmod +x "${LLM_OPS_DIR}/scripts/"*.sh
  local bin_dir="/usr/local/bin"
  if [[ ! -d "$bin_dir" || ! -w "$bin_dir" ]]; then
    if [[ -n "${HOME:-}" && -d "${HOME}" && -w "${HOME}" ]]; then
      bin_dir="${HOME}/.local/bin"
    else
      bin_dir="${LLM_OPS_DIR}/bin"
    fi
    mkdir -p "$bin_dir"
  fi

  cat > "${bin_dir}/llm-ops" <<EOF
#!/usr/bin/env bash
export LLM_OPS_HOME="${LLM_OPS_DIR}"
exec "${LLM_OPS_DIR}/scripts/llm-ops.sh" "\$@"
EOF
  chmod +x "${bin_dir}/llm-ops"
  ok "已安装命令: ${bin_dir}/llm-ops"
  if [[ ":${PATH}:" != *":${bin_dir}:"* ]]; then
    warn "当前 PATH 未包含 ${bin_dir}，可执行: export PATH=\"${bin_dir}:\$PATH\" 或直接运行 ${bin_dir}/llm-ops"
  fi
}

is_public_ipv4() {
  local ip="$1"
  [[ "$ip" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || return 1
  local o1 o2 o3 o4
  IFS='.' read -r o1 o2 o3 o4 <<< "$ip"
  (( 10#$o1 <= 255 && 10#$o2 <= 255 && 10#$o3 <= 255 && 10#$o4 <= 255 )) || return 1
  (( 10#$o1 == 0 || 10#$o1 == 10 || 10#$o1 == 127 || 10#$o1 >= 224 )) && return 1
  (( 10#$o1 == 169 && 10#$o2 == 254 )) && return 1
  (( 10#$o1 == 172 && 10#$o2 >= 16 && 10#$o2 <= 31 )) && return 1
  (( 10#$o1 == 192 && 10#$o2 == 168 )) && return 1
  (( 10#$o1 == 100 && 10#$o2 >= 64 && 10#$o2 <= 127 )) && return 1
  return 0
}

detect_public_ip() {
  if [[ -n "$LLM_OPS_PUBLIC_HOST" ]]; then
    local cleaned="${LLM_OPS_PUBLIC_HOST#http://}"
    cleaned="${cleaned#https://}"
    echo "${cleaned%%/*}"
    return 0
  fi

  if command -v hostname >/dev/null 2>&1; then
    local nic_ip=""
    for nic_ip in $(hostname -I 2>/dev/null || true); do
      if is_public_ipv4 "$nic_ip"; then
        echo "$nic_ip"
        return 0
      fi
    done
  fi

  if command -v curl >/dev/null 2>&1; then
    local ip_urls=()
    if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
      ip_urls=(
        "https://myip.ipip.net/s"
        "https://api.ipify.org"
        "https://ipv4.icanhazip.com"
        "https://ifconfig.me/ip"
      )
    else
      ip_urls=(
        "https://api.ipify.org"
        "https://ipv4.icanhazip.com"
        "https://ifconfig.me/ip"
        "https://myip.ipip.net/s"
      )
    fi
    local u="" cand=""
    for u in "${ip_urls[@]}"; do
      cand="$(curl -4 -fsSL --connect-timeout 2 --max-time 3 "$u" 2>/dev/null | tr -d '[:space:]' || true)"
      if is_public_ipv4 "$cand"; then
        echo "$cand"
        return 0
      fi
    done

    for u in \
      "http://100.100.100.200/latest/meta-data/eipv4" \
      "http://metadata.tencentyun.com/latest/meta-data/public-ipv4" \
      "http://169.254.169.254/latest/meta-data/public-ipv4"; do
      cand="$(curl --noproxy '*' -fsSL --connect-timeout 1 --max-time 1 "$u" 2>/dev/null | tr -d '[:space:]' || true)"
      if is_public_ipv4 "$cand"; then
        echo "$cand"
        return 0
      fi
    done
  fi

  return 1
}

print_summary() {
  local display_host=""
  local is_public=false
  if display_host="$(detect_public_ip)" && [[ -n "$display_host" ]]; then
    is_public=true
  else
    display_host="127.0.0.1"
    if command -v hostname >/dev/null 2>&1; then
      display_host="$(hostname -I 2>/dev/null | awk '{print $1}' || echo "127.0.0.1")"
      [[ -z "$display_host" ]] && display_host="127.0.0.1"
    fi
  fi

  local host_hint=""
  if [[ "$is_public" == "true" ]]; then
    host_hint="  (如外网打不开，请检查云服务器安全组/防火墙是否放行对应端口)"
  else
    host_hint="  (未检测到公网 IP，当前展示内网地址，请通过公网 IP 或 SSH 隧道访问)"
  fi

  echo ""
  echo -e "${GREEN}======================================================================${NC}"
  echo -e "${GREEN}  LLM-Ops 轻量化大模型运维平台部署成功！ (镜像区域: ${LLM_OPS_MIRROR})${NC}"
  echo -e "${GREEN}======================================================================${NC}"
  echo -e "  Grafana 专业大盘  : ${CYAN}http://${display_host}:${GRAFANA_PORT}${NC}"
  echo -e "    默认账号 / 密码 : ${YELLOW}admin / ${GRAFANA_ADMIN_PASSWORD}${NC}"
  echo -e "  Prometheus 面板   : ${CYAN}http://${display_host}:${PROMETHEUS_PORT}${NC}"
  echo -e "  Alertmanager 告警 : ${CYAN}http://${display_host}:${ALERTMANAGER_PORT}${NC}"
  echo -e "  llm-guard 状态接口: ${CYAN}http://${display_host}:${LLM_GUARD_PORT}/api/v1/status${NC}"
  echo -e "${YELLOW}${host_hint}${NC}"
  echo ""
  echo -e "  配置文件路径      : ${LLM_OPS_DIR}/config.yaml"
  echo -e "  故障快照目录      : ${LLM_OPS_DIR}/incidents/"
  echo ""
  echo -e "  ${YELLOW}常用运维命令:${NC}"
  echo -e "    llm-ops status      查看所有组件与被监控模型运行状态"
  echo -e "    llm-ops discover    重新扫描本机任意自定义端口的大模型"
  echo -e "    llm-ops add-target  交互式添加自定义端口模型并热加载（零停机）"
  echo -e "    llm-ops incidents   查看自动自愈重启历史与故障现场快照"
  echo -e "    llm-ops test-alert  测试飞书/钉钉/企微/TG/Slack/邮件告警连通性"
  echo -e "    llm-ops doctor      一键体检（内存占用 / GPU 采集 / 目标探活）"
  echo -e "    llm-ops uninstall   卸载平台（加 --all 一键彻底清理容器、数据卷与目录）"
  echo -e "${GREEN}======================================================================${NC}"
}

main() {
  print_banner
  ensure_docker_ready
  prepare_workspace
  prepare_guard_docker
  discover_and_generate_config
  start_docker_stack
  install_cli
  print_summary
}

main "$@"
