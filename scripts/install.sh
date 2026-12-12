#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# LLM-Ops 全环境通用一键安装部署脚本
# 自动适配：
#   1. Docker 模式（Linux 物理机/云服务器 + NVIDIA GPU / AMD ROCm GPU / 纯 CPU）
#   2. Native 模式（无 Docker / 无 Systemd 的云端 GPU 租赁容器，如 AutoDL/RunPod/AMD Cloud）
#
# 用法:
#   海外服务器: curl -fSL --connect-timeout 10 --max-time 30 https://raw.githubusercontent.com/renzituo96/llm-ops/main/scripts/install.sh | bash
#   国内服务器: curl -fSL --connect-timeout 10 --max-time 30 https://gh-proxy.com/https://raw.githubusercontent.com/renzituo96/llm-ops/main/scripts/install.sh | bash -s -- --cn
# ==============================================================================

LLM_OPS_REPO="${LLM_OPS_REPO:-renzituo96/llm-ops}"
LLM_OPS_BRANCH="${LLM_OPS_BRANCH:-main}"
LLM_OPS_DIR="${LLM_OPS_DIR:-}"
LLM_OPS_IMAGE="${LLM_OPS_IMAGE:-}"
LLM_OPS_MODE="${LLM_OPS_MODE:-auto}"       # auto | docker | native
LLM_OPS_MIRROR="${LLM_OPS_MIRROR:-auto}"   # auto | global | cn
LLM_OPS_PUBLIC_HOST="${LLM_OPS_PUBLIC_HOST:-}" # 可选：手动指定展示用的公网 IP 或域名

# ==============================================================================
# 可自定义的加速镜像源（若某个国内加速源失效，可通过环境变量覆盖或直接修改此处）
# ==============================================================================
LLM_OPS_GH_PROXY="${LLM_OPS_GH_PROXY:-}"                                       # 自定义 GitHub 加速前缀（非空时全局生效）
LLM_OPS_CN_GH_PROXY="${LLM_OPS_CN_GH_PROXY:-https://gh-proxy.com}"             # 国内模式首选 GitHub 加速站
LLM_OPS_CN_GH_PROXY_BACKUP="${LLM_OPS_CN_GH_PROXY_BACKUP:-https://ghfast.top}" # 备用 GitHub 加速站 1
LLM_OPS_CN_GH_PROXY_BACKUP2="${LLM_OPS_CN_GH_PROXY_BACKUP2:-https://gh-proxy.org}" # 备用 GitHub 加速站 2
LLM_OPS_DOCKER_REGISTRY_PREFIX="${LLM_OPS_DOCKER_REGISTRY_PREFIX:-}"           # Docker Hub 公共镜像前缀（如 docker.m.daocloud.io/）
LLM_OPS_ALPINE_MIRROR="${LLM_OPS_ALPINE_MIRROR:-mirrors.aliyun.com}"           # Docker 构建 Alpine 软件源
LLM_OPS_GO_MIRROR="${LLM_OPS_GO_MIRROR:-https://mirrors.aliyun.com/golang}"    # Go 工具链下载镜像
LLM_OPS_PROM_MIRROR="${LLM_OPS_PROM_MIRROR:-https://mirrors.tuna.tsinghua.edu.cn/github-release/prometheus/prometheus/LatestRelease/}"
LLM_OPS_PROM_MIRROR_BACKUP="${LLM_OPS_PROM_MIRROR_BACKUP:-https://mirrors.bfsu.edu.cn/github-release/prometheus/prometheus/LatestRelease/}"
LLM_OPS_AM_MIRROR="${LLM_OPS_AM_MIRROR:-https://mirror.nju.edu.cn/github-release/prometheus/alertmanager/LatestRelease/}"
LLM_OPS_NE_MIRROR="${LLM_OPS_NE_MIRROR:-https://mirror.nju.edu.cn/github-release/prometheus/node_exporter/LatestRelease/}"
LLM_OPS_GRAFANA_MIRROR="${LLM_OPS_GRAFANA_MIRROR:-https://mirrors.huaweicloud.com/grafana/}"

PROM_VERSION="2.55.1"
AM_VERSION="0.27.0"
NODE_EXP_VERSION="1.8.2"
GRAFANA_VERSION="11.3.0"
GO_TOOL_VERSION="1.22.10"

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
LLM-Ops 全环境通用一键安装脚本

可选参数:
  --cn                        启用国内高速镜像优先模式（清华 TUNA / 北外 BFSU / 南大 NJU / 华为云 / 阿里云）
  --mirror <auto|global|cn>   下载镜像区域（默认 auto：先测直连 GitHub，不通自动切国内高速镜像）
  --mode <auto|docker|native> 部署模式（默认 auto：有 Docker 用 Docker，无 Docker 自动用 Native）
  --dir <path>                安装目录（默认当前目录下的 ./llm-ops，防止 /opt 等目录不存在或无权限）
  --repo <owner/repo>         GitHub 仓库（默认: ${LLM_OPS_REPO}）
  --branch <branch>           分支名（默认: ${LLM_OPS_BRANCH}）
  --image <image:tag>         Docker 模式下自定义 llm-guard 镜像地址
  --gh-proxy <url-prefix>     可选 GitHub 下载加速前缀（如 https://ghfast.top/）
  --ports <p1,p2,...>         额外扫描的自定义模型端口（如 18000,21434,31000）
  --targets <u1,u2,...>       直接指定模型端点 URL（如 http://127.0.0.1:18000）
  --grafana-port <port>       Grafana 端口（默认: 3001）
  --prometheus-port <port>    Prometheus 端口（默认: 9090）
  --alertmanager-port <port>  Alertmanager 端口（默认: 9093）
  --grafana-password <pwd>    Grafana 初始密码（默认: llmops123）
  --public-host <ip|domain>   手动指定部署摘要展示的公网 IP 或域名（默认自动探测公网 IPv4）
  --build-local               本地构建 llm-guard（Docker 或 Native 均适用）
  --dcgm                      Docker 模式下开启 NVIDIA 官方 DCGM Exporter
  --enable-systemd-heal       Docker 模式下开启宿主机 Systemd 自愈权限
  --non-interactive           静默自动安装（跳过交互式提问）
  -h, --help                  显示帮助
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --cn)                    LLM_OPS_MIRROR="cn"; shift ;;
    --mirror)                LLM_OPS_MIRROR="$2"; shift 2 ;;
    --mode)                  LLM_OPS_MODE="$2"; shift 2 ;;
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

url_host() {
  echo "$1" | sed -E 's|^https?://([^/]+).*|\1|'
}

has_interactive_tty() {
  [[ "$NON_INTERACTIVE" != "true" ]] || return 1
  # Check top-level stdout TTY (captured at startup before any $(...) subshell) and stderr TTY
  [[ "$SCRIPT_STDOUT_IS_TTY" == "true" ]] || return 1
  [[ -t 2 ]] || return 1
  # Actually verify /dev/tty can be opened (unlike `-r /dev/tty`, which is falsely true on 0666 dev node)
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
  # When invoked via `curl ... | bash` (stdin is a pipe), apply a short read timeout so Web IDE / Cloud Studio never hangs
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

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64)   echo "amd64" ;;
    aarch64|arm64)  echo "arm64" ;;
    *)              error "不支持的 CPU 架构: $(uname -m)"; exit 1 ;;
  esac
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

download_file() {
  local url="$1"
  local dest="$2"
  local min_speed="${3:-51200}" # Default 50 KB/s floor for binary tarballs so slow links fail over fast
  local speed_time="${4:-12}"
  local max_time="${5:-150}"
  local final_url="$url"
  if [[ -n "$LLM_OPS_GH_PROXY" && "$url" == https://github.com/* ]]; then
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
    error "需要 curl 或 wget 来下载安装包"
    exit 1
  fi
}

# Resolve a tarball URL from a mirror directory index (e.g. TUNA / BFSU / NJU / HuaweiCloud)
resolve_mirror_index_url() {
  local base_url="$1"
  local pattern="$2"
  local html=""
  html="$(curl -fsSL --connect-timeout 5 --max-time 8 "$base_url" 2>/dev/null || true)"
  if [[ -z "$html" ]]; then
    return 1
  fi
  local fname
  fname="$(echo "$html" | grep -oE "href=\"[^\"]*${pattern}\"" | sed -E 's/^href="//;s/"$//' | sort -V | tail -n 1 || true)"
  if [[ -z "$fname" ]]; then
    return 1
  fi
  if [[ "$fname" == http* ]]; then
    echo "$fname"
  else
    echo "${base_url%/}/${fname#./}"
  fi
}

validate_downloaded_file() {
  local dest="$1"
  local validator="$2"
  case "$validator" in
    archive) is_valid_archive "$dest" ;;
    elf)     is_valid_elf "$dest" ;;
    *)       [[ -s "$dest" ]] ;;
  esac
}

# Try multiple candidate URLs with:
#   Pass 1: Fast mirror failover (e.g. >= 50KB/s, bounded max_time) + visible progress logs
#   Pass 2: Low-speed rescue (>= 4KB/s, max 300s) for rate-limited containers (e.g. Cloud Studio)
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
    warn "  -> 当前环境镜像速率低于 $((fast_min_speed / 1024)) KB/s，启用低速兜底下载..."
    local tried=0
    for u in "${valid_urls[@]}"; do
      [[ -z "$u" ]] && continue
      host="$(url_host "$u")"
      info "  -> 低速兜底下载: ${host} (最长 300s)..."
      if download_file "$u" "$dest" 4096 25 300 2>/dev/null && validate_downloaded_file "$dest" "$validator"; then
        return 0
      fi
      rm -f "$dest"
      tried=$((tried + 1))
      (( tried >= 3 )) && break
    done
  fi
  return 1
}

download_any() {
  local dest="$1"
  shift
  download_with_validation "$dest" "nonempty" 51200 12 150 "$@"
}

download_archive_any() {
  local dest="$1"
  shift
  download_with_validation "$dest" "archive" 51200 12 150 "$@"
}

# Same as download_archive_any but with a gentler speed threshold for tiny (<200KB) files like source tarballs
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
  轻量化大模型运维与防挂自愈平台 (NVIDIA & AMD GPU | Docker & Native 双模式)
EOF
  echo -e "${NC}"
}

detect_deploy_mode() {
  info "1/6 检测宿主机运行环境、网络区域与部署模式..."
  if [[ "$LLM_OPS_MIRROR" == "auto" ]]; then
    if command -v curl >/dev/null 2>&1 && curl -fsSI --connect-timeout 3 --max-time 4 "https://github.com" >/dev/null 2>&1; then
      LLM_OPS_MIRROR="global"
      ok "网络探测: 可快速直连 GitHub，采用 [海外官方源优先] 模式"
    else
      LLM_OPS_MIRROR="cn"
      warn "网络探测: 直连 GitHub 超时或受限，自动切换为 [国内高速镜像优先 (--cn)] 模式"
    fi
  elif [[ "$LLM_OPS_MIRROR" != "global" && "$LLM_OPS_MIRROR" != "cn" ]]; then
    error "不支持的 --mirror: ${LLM_OPS_MIRROR}（可选 auto / global / cn）"
    exit 1
  fi

  if [[ "$LLM_OPS_MODE" == "auto" ]]; then
    if command -v docker >/dev/null 2>&1 && run_with_timeout 6 docker info >/dev/null 2>&1 && run_with_timeout 6 docker compose version >/dev/null 2>&1; then
      LLM_OPS_MODE="docker"
      ok "检测到可用的 Docker + Compose 环境，自动选择 [Docker 模式]"
    else
      LLM_OPS_MODE="native"
      ok "未检测到可用 Docker 守护进程（常见于云端 GPU/IDE 容器实例），自动切换为 [Native 单目录轻量模式]"
    fi
  elif [[ "$LLM_OPS_MODE" == "docker" ]]; then
    if ! command -v docker >/dev/null 2>&1 || ! run_with_timeout 6 docker info >/dev/null 2>&1 || ! run_with_timeout 6 docker compose version >/dev/null 2>&1; then
      error "已显式指定 --mode docker，但 Docker / Docker Compose 不可用。可改用 --mode native 无需 Docker 部署。"
      exit 1
    fi
    ok "运行模式: [Docker 模式]"
  elif [[ "$LLM_OPS_MODE" == "native" ]]; then
    if [[ "$(uname -s)" != "Linux" ]]; then
      error "Native 模式仅支持 Linux；macOS/Windows 请使用 --mode docker。"
      exit 1
    fi
    ok "运行模式: [Native 单目录轻量模式]（零系统依赖污染）"
  else
    error "不支持的 --mode: ${LLM_OPS_MODE}（可选 auto / docker / native）"
    exit 1
  fi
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
    gh_p1="${gh_p1%/}"
    gh_p2="${gh_p2%/}"
    gh_p3="${gh_p3%/}"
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
    info "国内极速模式：Docker 构建启用 Alpine 镜像加速 (${LLM_OPS_ALPINE_MIRROR})"
    build_args+=("--build-arg" "ALPINE_MIRROR=${LLM_OPS_ALPINE_MIRROR}")
  elif ! curl -fsSL --connect-timeout 3 --max-time 4 "https://dl-cdn.alpinelinux.org/alpine/v3.20/main/x86_64/APKINDEX.tar.gz" -o /dev/null 2>/dev/null; then
    if curl -fsSL --connect-timeout 3 --max-time 4 "https://${LLM_OPS_ALPINE_MIRROR}/alpine/v3.20/main/x86_64/APKINDEX.tar.gz" -o /dev/null 2>/dev/null; then
      info "检测到国内网络环境，构建自动启用 Alpine 镜像加速 (${LLM_OPS_ALPINE_MIRROR})"
      build_args+=("--build-arg" "ALPINE_MIRROR=${LLM_OPS_ALPINE_MIRROR}")
    fi
  fi
  docker build "${build_args[@]}" -t "$tag" "$LLM_OPS_DIR"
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

  if docker image inspect "$LLM_OPS_IMAGE" >/dev/null 2>&1; then
    ok "检测到本地已有镜像，直接复用: ${LLM_OPS_IMAGE}"
    return
  fi

  local pull_timeout=90
  local try_pull=true
  if [[ "$LLM_OPS_MIRROR" == "cn" && "$LLM_OPS_IMAGE" == ghcr.io/* ]]; then
    pull_timeout=20
    if command -v curl >/dev/null 2>&1 && ! curl -sS --connect-timeout 3 --max-time 4 -o /dev/null "https://ghcr.io/v2/" 2>/dev/null; then
      warn "国内网络直连 ghcr.io 受限，直接切换为本地极速构建..."
      try_pull=false
    fi
  fi

  if [[ "$try_pull" == "true" ]]; then
    info "尝试拉取预构建镜像 ${LLM_OPS_IMAGE} (超时 ${pull_timeout}s)..."
    if run_with_timeout "$pull_timeout" docker pull "$LLM_OPS_IMAGE"; then
      ok "已拉取预构建镜像: ${LLM_OPS_IMAGE}"
      return
    fi
  fi

  warn "未能快速拉取远端镜像 ${LLM_OPS_IMAGE}，自动切换为本地极速构建..."
  LLM_OPS_IMAGE="llm-ops/llm-guard:local"
  build_guard_docker_image "$LLM_OPS_IMAGE"
  ok "本地构建完成: ${LLM_OPS_IMAGE}"
}

prepare_native_binaries() {
  info "3/6 准备 Native 模式单目录独立二进制组件（全部隔离在 ${LLM_OPS_DIR}/runtime）..."
  local arch
  arch="$(detect_arch)"
  local rt="${LLM_OPS_DIR}/runtime"
  local bin_dir="${rt}/bin"
  local tmp_base="${TMPDIR:-/tmp}"
  [[ ! -d "$tmp_base" || ! -w "$tmp_base" ]] && tmp_base="${rt}"
  local tmp_dl="${tmp_base}/llm-ops-dl-$$"
  mkdir -p "$bin_dir" "$tmp_dl"

  local gh_p1="${LLM_OPS_GH_PROXY:-$LLM_OPS_CN_GH_PROXY}"
  local gh_p2="${LLM_OPS_CN_GH_PROXY_BACKUP}"
  local gh_p3="${LLM_OPS_CN_GH_PROXY_BACKUP2}"
  gh_p1="${gh_p1%/}"
  gh_p2="${gh_p2%/}"
  gh_p3="${gh_p3%/}"

  # 3.1 llm-guard binary
  if [[ "$BUILD_LOCAL" == "true" || ! -x "${bin_dir}/llm-guard" ]]; then
    local downloaded=false
    if [[ "$BUILD_LOCAL" != "true" && -n "$LLM_OPS_REPO" ]]; then
      local rel_url="https://github.com/${LLM_OPS_REPO}/releases/latest/download/llm-guard-linux-${arch}"
      if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
        # In CN mode, quickly try GitHub proxies (>= 80KB/s for 8s, max 25s); if slow, immediately build via Go mirror
        local cand_u=""
        for cand_u in "${gh_p1}/${rel_url}" "${gh_p2}/${rel_url}" "${gh_p3}/${rel_url}"; do
          info "  -> 尝试下载预编译 llm-guard: $(url_host "$cand_u") ..."
          if download_file "$cand_u" "${bin_dir}/llm-guard" 81920 8 25 2>/dev/null && is_valid_elf "${bin_dir}/llm-guard"; then
            chmod +x "${bin_dir}/llm-guard"
            downloaded=true
            ok "已下载预编译 llm-guard (linux-${arch})"
            break
          fi
          rm -f "${bin_dir}/llm-guard"
        done
      else
        if download_with_validation "${bin_dir}/llm-guard" "elf" 51200 12 90 "$rel_url" "${gh_p1}/${rel_url}" "${gh_p2}/${rel_url}"; then
          chmod +x "${bin_dir}/llm-guard"
          downloaded=true
          ok "已下载预编译 llm-guard (linux-${arch})"
        fi
      fi
    fi

    if [[ "$downloaded" != "true" ]]; then
      local go_bin=""
      if command -v go >/dev/null 2>&1; then
        go_bin="$(command -v go)"
      elif [[ -x "/usr/local/go/bin/go" ]]; then
        go_bin="/usr/local/go/bin/go"
      else
        info "正在通过高速镜像临时拉取 Go 工具链编译纯标准库静态二进制（不修改系统环境）..."
        local go_tgz="${tmp_dl}/go.tar.gz"
        local go_mirror_base="${LLM_OPS_GO_MIRROR%/}"
        if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
          download_archive_any "$go_tgz" \
            "${go_mirror_base}/go${GO_TOOL_VERSION}.linux-${arch}.tar.gz" \
            "https://golang.google.cn/dl/go${GO_TOOL_VERSION}.linux-${arch}.tar.gz" \
            "https://go.dev/dl/go${GO_TOOL_VERSION}.linux-${arch}.tar.gz"
        else
          download_archive_any "$go_tgz" \
            "https://go.dev/dl/go${GO_TOOL_VERSION}.linux-${arch}.tar.gz" \
            "https://golang.google.cn/dl/go${GO_TOOL_VERSION}.linux-${arch}.tar.gz" \
            "${go_mirror_base}/go${GO_TOOL_VERSION}.linux-${arch}.tar.gz"
        fi
        tar -xzf "$go_tgz" -C "$tmp_dl"
        go_bin="${tmp_dl}/go/bin/go"
      fi
      info "编译纯标准库静态二进制 llm-guard..."
      (cd "$LLM_OPS_DIR" && CGO_ENABLED=0 "$go_bin" build -trimpath -ldflags="-s -w" -o "${bin_dir}/llm-guard" ./cmd/llm-guard)
      chmod +x "${bin_dir}/llm-guard"
      ok "llm-guard 编译完成: $(du -h "${bin_dir}/llm-guard" | awk '{print $1}')"
    fi
  else
    ok "复用已有 llm-guard 二进制"
  fi

  # 3.2 Prometheus (CN: TUNA -> BFSU -> NJU -> gh-proxies -> GitHub | Global: GitHub -> TUNA -> BFSU -> NJU)
  if [[ ! -x "${bin_dir}/prometheus" ]]; then
    info "下载 Prometheus (linux-${arch}, 镜像模式: ${LLM_OPS_MIRROR})..."
    local prom_gh="https://github.com/prometheus/prometheus/releases/download/v${PROM_VERSION}/prometheus-${PROM_VERSION}.linux-${arch}.tar.gz"
    local prom_m1 prom_m2 prom_m3
    prom_m1="$(resolve_mirror_index_url "$LLM_OPS_PROM_MIRROR" "prometheus-[0-9.]+\\.linux-${arch}\\.tar\\.gz" || true)"
    prom_m2="$(resolve_mirror_index_url "$LLM_OPS_PROM_MIRROR_BACKUP" "prometheus-[0-9.]+\\.linux-${arch}\\.tar\\.gz" || true)"
    prom_m3="$(resolve_mirror_index_url "https://mirror.nju.edu.cn/github-release/prometheus/prometheus/LatestRelease/" "prometheus-[0-9.]+\\.linux-${arch}\\.tar\\.gz" || true)"
    if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
      download_archive_any "${tmp_dl}/prom.tar.gz" "$prom_m1" "$prom_m2" "$prom_m3" "${gh_p1}/${prom_gh}" "${gh_p2}/${prom_gh}" "${gh_p3}/${prom_gh}" "$prom_gh"
    else
      download_archive_any "${tmp_dl}/prom.tar.gz" "$prom_gh" "$prom_m1" "$prom_m2" "$prom_m3" "${gh_p1}/${prom_gh}" "${gh_p2}/${prom_gh}"
    fi
    mkdir -p "${tmp_dl}/prom"
    tar -xzf "${tmp_dl}/prom.tar.gz" -C "${tmp_dl}/prom"
    local prom_bin
    prom_bin="$(find "${tmp_dl}/prom" -maxdepth 2 -type f -name prometheus | head -n 1)"
    mv "$prom_bin" "${bin_dir}/prometheus"
    chmod +x "${bin_dir}/prometheus"
    ok "Prometheus 就绪 ($("${bin_dir}/prometheus" --version 2>&1 | head -n 1))"
  fi

  # 3.3 Alertmanager (CN: NJU -> gh-proxies -> GitHub | Global: GitHub -> NJU -> gh-proxies)
  if [[ ! -x "${bin_dir}/alertmanager" ]]; then
    info "下载 Alertmanager (linux-${arch}, 镜像模式: ${LLM_OPS_MIRROR})..."
    local am_gh="https://github.com/prometheus/alertmanager/releases/download/v${AM_VERSION}/alertmanager-${AM_VERSION}.linux-${arch}.tar.gz"
    local am_m1
    am_m1="$(resolve_mirror_index_url "$LLM_OPS_AM_MIRROR" "alertmanager-[0-9.]+\\.linux-${arch}\\.tar\\.gz" || true)"
    if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
      download_archive_any "${tmp_dl}/am.tar.gz" "$am_m1" "${gh_p1}/${am_gh}" "${gh_p2}/${am_gh}" "${gh_p3}/${am_gh}" "$am_gh"
    else
      download_archive_any "${tmp_dl}/am.tar.gz" "$am_gh" "$am_m1" "${gh_p1}/${am_gh}" "${gh_p2}/${am_gh}"
    fi
    mkdir -p "${tmp_dl}/am"
    tar -xzf "${tmp_dl}/am.tar.gz" -C "${tmp_dl}/am"
    local am_bin
    am_bin="$(find "${tmp_dl}/am" -maxdepth 2 -type f -name alertmanager | head -n 1)"
    mv "$am_bin" "${bin_dir}/alertmanager"
    chmod +x "${bin_dir}/alertmanager"
    ok "Alertmanager 就绪"
  fi

  # 3.4 Node Exporter (CN: NJU -> gh-proxies -> GitHub | Global: GitHub -> NJU -> gh-proxies)
  if [[ ! -x "${bin_dir}/node_exporter" ]]; then
    info "下载 Node Exporter (linux-${arch}, 镜像模式: ${LLM_OPS_MIRROR})..."
    local ne_gh="https://github.com/prometheus/node_exporter/releases/download/v${NODE_EXP_VERSION}/node_exporter-${NODE_EXP_VERSION}.linux-${arch}.tar.gz"
    local ne_m1
    ne_m1="$(resolve_mirror_index_url "$LLM_OPS_NE_MIRROR" "node_exporter-[0-9.]+\\.linux-${arch}\\.tar\\.gz" || true)"
    if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
      download_archive_any "${tmp_dl}/ne.tar.gz" "$ne_m1" "${gh_p1}/${ne_gh}" "${gh_p2}/${ne_gh}" "${gh_p3}/${ne_gh}" "$ne_gh"
    else
      download_archive_any "${tmp_dl}/ne.tar.gz" "$ne_gh" "$ne_m1" "${gh_p1}/${ne_gh}" "${gh_p2}/${ne_gh}"
    fi
    mkdir -p "${tmp_dl}/ne"
    tar -xzf "${tmp_dl}/ne.tar.gz" -C "${tmp_dl}/ne"
    local ne_bin
    ne_bin="$(find "${tmp_dl}/ne" -maxdepth 2 -type f -name node_exporter | head -n 1)"
    mv "$ne_bin" "${bin_dir}/node_exporter"
    chmod +x "${bin_dir}/node_exporter"
    ok "Node Exporter 就绪"
  fi

  # 3.5 Grafana standalone (CN: Custom/HuaweiCloud -> dl.grafana.com | Global: dl.grafana.com -> HuaweiCloud)
  if [[ ! -x "${rt}/grafana/bin/grafana" ]]; then
    info "下载 Grafana (linux-${arch}, 镜像模式: ${LLM_OPS_MIRROR})..."
    local gf_official="https://dl.grafana.com/oss/release/grafana-${GRAFANA_VERSION}.linux-${arch}.tar.gz"
    local gf_m1=""
    local gf_ver_url
    gf_ver_url="$(resolve_mirror_index_url "$LLM_OPS_GRAFANA_MIRROR" "11\\.[0-9.]+/" || true)"
    if [[ -n "$gf_ver_url" ]]; then
      gf_m1="$(resolve_mirror_index_url "$gf_ver_url" "grafana[_-][0-9._]+linux[_-]${arch}\\.tar\\.gz" || true)"
      if [[ -z "$gf_m1" ]]; then
        gf_m1="$(resolve_mirror_index_url "$gf_ver_url" "grafana-enterprise[_-][0-9._]+linux[_-]${arch}\\.tar\\.gz" || true)"
      fi
    fi
    if [[ "$LLM_OPS_MIRROR" == "cn" ]]; then
      download_archive_any "${tmp_dl}/grafana.tar.gz" "$gf_m1" "$gf_official"
    else
      download_archive_any "${tmp_dl}/grafana.tar.gz" "$gf_official" "$gf_m1"
    fi
    mkdir -p "${rt}/grafana"
    tar -xzf "${tmp_dl}/grafana.tar.gz" --strip-components=1 -C "${rt}/grafana"
    ok "Grafana 就绪"
  fi

  rm -rf "$tmp_dl"
}

run_discover_cmd() {
  local fmt="$1"
  local args=("discover" "-format" "$fmt")
  [[ -n "$EXTRA_PORTS" ]] && args+=("-ports" "$EXTRA_PORTS")
  [[ -n "$EXTRA_TARGETS" ]] && args+=("-endpoints" "$EXTRA_TARGETS")

  if [[ "$LLM_OPS_MODE" == "docker" ]]; then
    local flags=("--rm" "-v" "/var/run/docker.sock:/var/run/docker.sock")
    if [[ "$(uname -s)" == "Linux" ]]; then
      flags+=("--network" "host" "--pid" "host")
    fi
    run_with_timeout 25 docker run "${flags[@]}" "$LLM_OPS_IMAGE" "${args[@]}" 2>/dev/null || true
  else
    run_with_timeout 25 "${LLM_OPS_DIR}/runtime/bin/llm-guard" "${args[@]}" 2>/dev/null || true
  fi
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

  local incident_dir="/var/lib/llm-ops/incidents"
  local docker_collector_en="true"
  if [[ "$LLM_OPS_MODE" == "native" ]]; then
    incident_dir="${LLM_OPS_DIR}/incidents"
    docker_collector_en="false"
  fi

  cat > "$config_file" <<EOF
# LLM-Ops 自动生成的配置文件（修改后执行 llm-ops reload 零停机热加载）
server:
  listen: ":${LLM_GUARD_PORT}"
  log_level: "info"
  incident_dir: "${incident_dir}"
  max_incident_files: 50

collector:
  gpu_enabled: true
  gpu_interval: "15s"
  docker_enabled: ${docker_collector_en}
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

start_docker_stack() {
  info "5/6 检测端口、GPU 能力并启动 Docker 监控告警栈..."

  if [[ -f "${LLM_OPS_DIR}/deploy/.env" ]]; then
    (cd "${LLM_OPS_DIR}/deploy" && docker compose down --remove-orphans >/dev/null 2>&1 || true)
  fi
  docker rm -f llm-ops-guard llm-ops-prometheus llm-ops-alertmanager llm-ops-grafana llm-ops-node-exporter llm-ops-dcgm-exporter >/dev/null 2>&1 || true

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
    if docker info 2>/dev/null | grep -qiE "Runtimes:.*nvidia|nvidia"; then
      compose_files="${compose_files}:docker-compose.gpu.yml"
      ok "检测到 NVIDIA GPU 与容器运行时，已启用 0 显存占用 GPU 指标采集"
    else
      warn "检测到 NVIDIA GPU 但未安装 nvidia-container-toolkit；安装后可将 docker-compose.gpu.yml 加入 deploy/.env"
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
LLM_OPS_MODE=docker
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

  (cd "${LLM_OPS_DIR}/deploy" && docker compose "${profile_args[@]}" up -d --remove-orphans)
  ok "Docker 监控栈已全部启动"
}

start_native_stack() {
  info "5/6 检测端口、GPU 能力并启动 Native 单目录轻量监控告警栈..."

  # Stop any previous native instance cleanly before checking ports (idempotent reinstall)
  LLM_OPS_HOME="${LLM_OPS_DIR}" "${LLM_OPS_DIR}/scripts/native-ctl.sh" stop >/dev/null 2>&1 || true

  GRAFANA_PORT="$(pick_free_port "Grafana" "$GRAFANA_PORT")"
  PROMETHEUS_PORT="$(pick_free_port "Prometheus" "$PROMETHEUS_PORT")"
  ALERTMANAGER_PORT="$(pick_free_port "Alertmanager" "$ALERTMANAGER_PORT")"
  LLM_GUARD_PORT="$(pick_free_port "llm-guard" "$LLM_GUARD_PORT")"
  NODE_EXPORTER_PORT="$(pick_free_port "node-exporter" "$NODE_EXPORTER_PORT")"

  if command -v nvidia-smi >/dev/null 2>&1; then
    ok "检测到 NVIDIA GPU，已自动启用 0 显存占用 nvidia-smi 采集"
  elif command -v rocm-smi >/dev/null 2>&1 || [[ -x /opt/rocm/bin/rocm-smi ]]; then
    ok "检测到 AMD ROCm GPU，已自动启用 0 显存占用 rocm-smi 采集"
  else
    info "未检测到 GPU，自动以纯 CPU 轻量模式运行"
  fi

  cat > "${LLM_OPS_DIR}/deploy/.env" <<EOF
LLM_OPS_MODE=native
LLM_OPS_CONFIG_PATH=${LLM_OPS_DIR}/config.yaml
LLM_OPS_INCIDENT_DIR=${LLM_OPS_DIR}/incidents
GRAFANA_PORT=${GRAFANA_PORT}
PROMETHEUS_PORT=${PROMETHEUS_PORT}
ALERTMANAGER_PORT=${ALERTMANAGER_PORT}
LLM_GUARD_PORT=${LLM_GUARD_PORT}
NODE_EXPORTER_PORT=${NODE_EXPORTER_PORT}
GRAFANA_ADMIN_USER=admin
GRAFANA_ADMIN_PASSWORD=${GRAFANA_ADMIN_PASSWORD}
PROMETHEUS_RETENTION_TIME=7d
PROMETHEUS_RETENTION_SIZE=2GB
TZ=Asia/Shanghai
EOF

  sed -i.bak "s|listen: \":[0-9]*\"|listen: \":${LLM_GUARD_PORT}\"|" "${LLM_OPS_DIR}/config.yaml" && rm -f "${LLM_OPS_DIR}/config.yaml.bak"

  LLM_OPS_HOME="${LLM_OPS_DIR}" "${LLM_OPS_DIR}/scripts/native-ctl.sh" start
  ok "Native 监控栈全部 5 个进程已启动（全部隔离在 ${LLM_OPS_DIR}/runtime）"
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
  # Reject loopback, RFC1918 private, link-local, CGNAT, multicast & reserved ranges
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

  # 1. Fast check if the server NIC itself already holds a public IPv4 (0ms)
  if command -v hostname >/dev/null 2>&1; then
    local nic_ip=""
    for nic_ip in $(hostname -I 2>/dev/null || true); do
      if is_public_ipv4 "$nic_ip"; then
        echo "$nic_ip"
        return 0
      fi
    done
  fi

  # 2. Fast IPv4 echo services (China / Global dual order, 2s connect / 3s max)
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

    # 3. Cloud VM metadata fallback (Alibaba Cloud / Tencent Cloud / AWS EC2)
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
  echo -e "${GREEN}  LLM-Ops 轻量化大模型运维平台部署成功！ (模式: ${LLM_OPS_MODE})${NC}"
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
  echo -e "${GREEN}======================================================================${NC}"
}

main() {
  print_banner
  detect_deploy_mode
  prepare_workspace
  if [[ "$LLM_OPS_MODE" == "docker" ]]; then
    prepare_guard_docker
  else
    prepare_native_binaries
  fi
  discover_and_generate_config
  if [[ "$LLM_OPS_MODE" == "docker" ]]; then
    start_docker_stack
  else
    start_native_stack
  fi
  install_cli
  print_summary
}

main "$@"
