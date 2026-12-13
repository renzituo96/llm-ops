# LLM-Ops — 轻量化大模型稳定性运维与防挂自愈平台

> 专为自托管开源大模型打造的轻量级生产运维平台：**Prometheus + Grafana + Alertmanager 专业监控大盘** + **Go 零依赖守护与自愈引擎 (`llm-guard`)**，彻底解决开源大模型“显存溢出崩溃、端口存活但推理假死、半夜挂掉无人重启、监控组件抢占模型资源、自定义端口配置繁琐”五大痛点。

---

## 核心特性

- **专业传统监控告警栈（开箱即用）**：集成 **Prometheus + Grafana + Alertmanager**，启动即自动加载数据源、17 条大模型/GPU/节点专属告警规则与 **3 套预置专业中文大盘**（大模型稳定性与自愈大盘、GPU 显存算力大盘、宿主机资源健康大盘）。
- **极致轻量化，绝不与模型抢资源**：
  - **0 MB GPU 显存占用**：核心采集仅通过 NVIDIA `utility` 能力读取 `nvidia-smi`，不创建任何 CUDA 上下文；
  - **极低系统内存**：`llm-guard` 采用纯 Go 标准库实现（零外部依赖，镜像 `< 20 MB`，常驻内存 `~15–30 MB`），摒弃沉重的 cAdvisor，整套栈日常内存仅 **`350–550 MB`**（Docker 强制硬上限 `< 900 MB`）；
  - **防写爆磁盘**：Prometheus TSDB 强制启用保留天数与容量双上限（默认 `7d` / `2GB`），故障现场快照自动滚动清理。
- **专治大模型“假死”与无人值守宕机**：
  - **三层健康探活**：L1 端口与健康接口存活 + L2 真实语义推理探活（`max_tokens=1` 流式实测 TTFT，精准抓出端口通但推理死锁的“假死”）+ L3 推理引擎原生指标归一化（KV Cache、排队数、Token 吞吐）；
  - **分级自愈与防雪崩熔断**：支持 **Docker 容器重启**、**宿主机 Systemd 服务重启** 与 **自定义恢复脚本**；内置冷却期与滑动窗口最大重启次数熔断，防止死循环拖垮宿主机；
  - **重启前故障现场快照**：每次自动重启前，自动抓取最后 200 行容器/Systemd 日志与 `nvidia-smi` 状态落盘至 `incidents/`，方便事后精准复盘。
- **全环境 Docker 一键部署，零门槛开箱即用**：
  - **无 Docker 自动安装，有 Docker 直接复用**：未安装 Docker 时，一键脚本自动按国内加速源（阿里云 / 清华 TUNA）或国外官方源（`get.docker.com` / `download.docker.com`）安装 Docker CE + Compose 并启动；宿主机已有 Docker 时直接复用，**绝不改动已有 `/etc/docker/daemon.json`、绝不重启宿主机正在运行的大模型容器**；
  - **国内加速 vs 国外官方智能分流**：国外服务器直连 GitHub / Docker 官方源；国内服务器通过 `--cn`（或自动探测）全程走国内高速加速镜像源，并兼容阿里云/腾讯云/AWS 裸机以及 Cloud Studio (DinD) 容器环境；
  - **NVIDIA + AMD ROCm 双生态 0 显存监控**：自动识别 `nvidia-smi` 与 `rocm-smi`，暴露完全统一的 `llm_gpu_*` 指标，同一套 Grafana GPU 大盘与告警规则双厂商直接通用。
- **全面适配主流推理引擎与任意自定义端口**：
  - 原生适配 **vLLM、Ollama、SGLang、llama.cpp (`llama-server`)、TGI、Xinference、LMDeploy、LocalAI 及任意 OpenAI 兼容端点**；
  - **不写死默认端口、不依赖外部扫描工具**：同时支持 Docker 容器映射扫描、宿主机 `ss` 扫描及**纯 Go `/proc/net/tcp` 底层监听端口发现**（即便无 Docker、无 `ss` 也能发现任意自定义端口的模型进程），并结合 HTTP 指纹识别框架与模型名；
  - **Prometheus HTTP SD 动态同步**：修改模型自定义端口或新增模型后，Prometheus 自动同步原生 `/metrics` 抓取目标，**无需手动改 `prometheus.yml`**。
- **全渠道开箱即用告警通知**：内置轻量告警网关，将 Alertmanager 告警与自愈事件渲染为可读卡片，支持 **飞书 (Feishu/Lark)、钉钉 (DingTalk)、企业微信 (WeCom)、Telegram、Slack、SMTP 邮件与通用 Webhook**。

---

## 快速开始（一键命令部署）

> 全自动 Docker 部署：**无 Docker 时自动安装 Docker CE + Compose，有 Docker 时直接继续走 Docker（不改动已有配置）**；请根据服务器网络位置选择对应命令：

### 🌍 国外服务器 / 国际网络（全程官方源：GitHub + Docker 官方源）

```bash
curl -fSL --connect-timeout 10 --max-time 30 https://raw.githubusercontent.com/renzituo96/llm-ops/main/scripts/install.sh | bash
```

### 🇨🇳 国内服务器 / 阿里云 / 腾讯云 / 算力云（全程国内加速镜像源）

```bash
curl -fSL --connect-timeout 10 --max-time 30 https://gh-proxy.com/https://raw.githubusercontent.com/renzituo96/llm-ops/main/scripts/install.sh | bash -s -- --cn
```

> - **默认安装到当前目录 `./llm-ops`**（防止 `/opt` 等目录不存在或无权限，亦可通过 `--dir /opt/llm-ops` 自定义目录）；
> - **国内模式（`--cn`）**：自动走 **阿里云 / 清华 TUNA（Docker CE 安装）+ DaoCloud / 1ms（Docker 镜像加速）+ GitHub 加速站（源码）**；且仅在**本脚本全新安装 Docker 且原本无 `/etc/docker/daemon.json`** 时写入默认加速配置，宿主机已有 Docker 则零侵入；
> - **自动探测容灾**：即使运行国外命令，若检测到直连 GitHub / `download.docker.com` 受限，脚本也会在 3 秒后**自动切换为国内加速镜像源**；部署完成后自动探测并展示**公网 IPv4 访问地址**。

如果你的大模型修改了默认端口（例如 vLLM 跑在 `18000`、Ollama 跑在 `21434`），安装脚本会自动通过 Docker / 宿主机 `/proc` 进程发现；也可以在安装时直接显式传入端口或远程地址：

```bash
# 海外示例（国内请换用上面 gh-proxy.com 链接并在末尾加上 --cn）
curl -fSL --connect-timeout 10 --max-time 30 https://raw.githubusercontent.com/renzituo96/llm-ops/main/scripts/install.sh \
  | bash -s -- --ports 18000,21434 --targets http://10.0.0.12:31000
```

### 本地克隆启动

```bash
git clone https://github.com/renzituo96/llm-ops.git
cd llm-ops
bash scripts/install.sh --build-local
```

---

## 镜像源失效排查与替换指南

国内公共加速站（尤其是 GitHub 反代和 Docker Hub 公共加速源）可能随时间失效、限速或更换域名。如果安装时出现 **下载超时、连接被重置（`Connection reset`）、`404`/`502` 或拉取镜像卡住**，可按以下三种方式快速替换：

### 方式一：无需改代码，通过环境变量一键替换（推荐）

所有加速源均已在 [`scripts/install.sh`](scripts/install.sh) 中开放环境变量覆盖，直接把新源拼在命令前即可生效：

```bash
# 示例 1：gh-proxy.com 失效时，替换为其他可用的 GitHub 加速站（例如 ghfast.top / gh-proxy.org 或你自建的代理）
LLM_OPS_GH_PROXY="https://ghfast.top" \
  curl -fSL --connect-timeout 10 --max-time 30 https://ghfast.top/https://raw.githubusercontent.com/renzituo96/llm-ops/main/scripts/install.sh \
  | LLM_OPS_GH_PROXY="https://ghfast.top" bash -s -- --cn

# 示例 2：Docker 公共镜像源失效时，替换为自定义 Docker 镜像前缀（注意末尾带 /）
LLM_OPS_DOCKER_REGISTRY_PREFIX="docker.1ms.run/" \
  bash ./llm-ops/scripts/install.sh --cn

# 示例 3：按需替换 Docker CE 安装源 / daemon 加速源 / Debian 构建源
LLM_OPS_DOCKER_CE_MIRROR="https://mirrors.tuna.tsinghua.edu.cn/docker-ce" \
LLM_OPS_DOCKER_DAEMON_MIRRORS="https://docker.1ms.run,https://docker.m.daocloud.io" \
LLM_OPS_DEBIAN_MIRROR="mirrors.tuna.tsinghua.edu.cn" \
  bash ./llm-ops/scripts/install.sh --cn
```

> **提示**：替换前可先用 `curl -I -L --connect-timeout 5 <镜像URL>` 检查是否返回 `200`/`302`，确认测活通过再执行安装。

### 方式二：直接修改脚本与配置文件（永久替换 / Fork 自维护）

所有镜像源均集中在 [`scripts/install.sh`](scripts/install.sh) 文件顶部（约第 23–36 行）与 [`deploy/.env`](deploy/.env.example)，对照下表即可精准替换：

| 用途 / 组件 | 默认国内镜像源 | 覆盖环境变量 | 修改位置 | 常见备选源参考 |
| :--- | :--- | :--- | :--- | :--- |
| **GitHub 脚本/源码/Compose 插件加速** | `https://gh-proxy.com`（备 `https://ghfast.top`、`https://gh-proxy.org`） | `LLM_OPS_GH_PROXY` / `LLM_OPS_CN_GH_PROXY` | `scripts/install.sh` 顶部变量区 | `https://ghfast.top`、`https://gh-proxy.org`、自建 Cloudflare Worker 代理 |
| **Docker CE 自动安装软件源** | 阿里云 `mirrors.aliyun.com/docker-ce`（备 清华 TUNA） | `LLM_OPS_DOCKER_INSTALL_MIRROR` / `LLM_OPS_DOCKER_CE_MIRROR` | `scripts/install.sh` 顶部变量区 | `https://mirrors.tuna.tsinghua.edu.cn/docker-ce`、`https://mirrors.huaweicloud.com/docker-ce`、`AzureChinaCloud` |
| **新装 Docker 默认 `daemon.json` 加速** | `https://docker.m.daocloud.io,https://docker.1ms.run` | `LLM_OPS_DOCKER_DAEMON_MIRRORS` | `scripts/install.sh` 顶部变量区 / `/etc/docker/daemon.json` | 云厂商专属容器镜像加速地址（阿里云 ACR / 腾讯云镜像加速） |
| **Docker 公共镜像前缀（Prom/Grafana/AM/基础镜像）** | `docker.m.daocloud.io/`（仅无 `daemon.json` 加速时自动启用） | `LLM_OPS_DOCKER_REGISTRY_PREFIX` | `deploy/.env` 中 `DOCKER_REGISTRY_PREFIX` / `Dockerfile` | `docker.1ms.run/`、自建 Harbor / 私有仓库前缀 |
| **Docker 构建 Debian 软件源** | `mirrors.aliyun.com` | `LLM_OPS_DEBIAN_MIRROR` | `scripts/install.sh` 顶部 / `Dockerfile` 的 `DEBIAN_MIRROR` | `mirrors.tuna.tsinghua.edu.cn`、`mirrors.ustc.edu.cn`、`deb.debian.org` |

#### 已安装后想更换 Docker 镜像源
只需编辑 `./llm-ops/deploy/.env` 中的 `DOCKER_REGISTRY_PREFIX=`（或直接配置系统 `/etc/docker/daemon.json` 的 `registry-mirrors` 并重启 Docker），然后重新启动即可：

```bash
vim ./llm-ops/deploy/.env   # 修改 DOCKER_REGISTRY_PREFIX=新加速前缀/
llm-ops up
```

### 方式三：极端受限 / 内网环境的本地离线兜底

- 先在有网环境克隆仓库并传到服务器，执行 `bash scripts/install.sh --build-local` 本地构建核心镜像（`llm-guard` 纯 Go 标准库、**零第三方依赖**，无需访问 `proxy.golang.org`）；
- 若内网无法拉取公共镜像，可提前 `docker save` / `docker load` 导入 `prom/prometheus`、`prom/alertmanager`、`prom/node-exporter`、`grafana/grafana-oss` 四个镜像后直接运行 `llm-ops up`。

安装完成后，终端会输出访问地址与默认账号密码：
- **Grafana 专业大盘**：`http://<服务器IP>:3001`（默认账号 `admin`，密码 `llmops123`）
- **Prometheus**：`http://<服务器IP>:9090`
- **Alertmanager**：`http://<服务器IP>:9093`
- **llm-guard 状态接口**：`http://<服务器IP>:9108/api/v1/status`

---

## 日常运维命令 (`llm-ops`)

安装脚本会自动注册全局命令 `llm-ops`：

```bash
llm-ops status                  # 查看所有容器与被监控大模型的实时健康状态
llm-ops discover                # 重新扫描本机任意自定义端口的大模型（Docker + Systemd）
llm-ops discover -ports 18000   # 指定额外自定义端口扫描并指纹识别
llm-ops add-target              # 交互式添加新的自定义端口模型并零停机热加载
llm-ops reload                  # 手动修改 config.yaml 后零停机热加载配置与告警规则
llm-ops incidents               # 查看自动自愈重启历史与本地故障现场快照
llm-ops test-alert              # 测试飞书/钉钉/企微/Telegram/Slack/邮件告警连通性
llm-ops doctor                  # 一键体检（查看实际内存占用、GPU 采集与 HTTP SD 状态）
llm-ops logs llm-guard          # 查看守护引擎实时日志
llm-ops up --dcgm               # 可选：额外开启 NVIDIA 官方 DCGM Exporter 进阶硬件监控
llm-ops down                    # 停止监控栈（保留历史数据卷）
llm-ops update                  # 拉取最新镜像与更新
llm-ops uninstall               # 交互式卸载平台（可选删数据卷/镜像/目录）
llm-ops uninstall --all         # 免交互一键彻底卸载（停容器+删数据卷+删目录+删命令；加 --remove-images 同时删镜像）
```

---

## 配置说明（自定义端口 & 混合部署示例）

完整配置模板见 [`configs/config.example.yaml`](configs/config.example.yaml)，支持 `${ENV_VAR}` 环境变量替换：

```yaml
targets:
  # Docker 部署的 vLLM（自定义端口 18000）
  - name: "vllm-qwen-72b"
    engine: "auto"                      # 自动识别框架与模型名
    base_url: "http://127.0.0.1:18000"  # 任意自定义端口或带前缀路径
    probe:
      l1_interval: "15s"
      l2_enabled: true                  # 真实推理探活防假死
      l2_interval: "60s"
      l2_timeout: "25s"
    heal:
      enabled: true
      type: "docker"
      docker_container: "vllm-qwen"
      failure_threshold: 3
      cooldown: "2m"
      max_restarts: 3
      restart_window: "15m"

  # 宿主机 Systemd 部署的 Ollama（自定义端口 21434）
  - name: "ollama-deepseek"
    engine: "ollama"
    base_url: "http://127.0.0.1:21434"
    heal:
      enabled: true
      type: "systemd"
      systemd_service: "ollama.service"
```

---

## 整套平台实测性能与资源开销

### 1. 极限低配 CPU 服务器实测（Docker 模式）
> 实测环境：**2 核 CPU / 1.7 GiB 内存** Debian 13 云服务器（同时运行真实 Ollama `qwen2.5:0.5b` 模型，Swap 占用为 `0 B`）：

| 组件 | GPU 显存占用 | 实测 CPU | 实测内存占用 | 内存硬限额 (`mem_limit`) | CPU 硬限额 |
| :--- | :---: | :---: | :---: | :---: | :---: |
| `llm-guard` (Go) | **0 MB** | **0.00%** | **~4.1 MiB** | 128 MB | 0.50 核 |
| `node-exporter` (精简采集) | **0 MB** | **0.00%** | **~5.4 MiB** | 48 MB | 0.20 核 |
| `alertmanager` | **0 MB** | **0.06%** | **~15.1 MiB** | 64 MB | 0.25 核 |
| `prometheus` | **0 MB** | **0.00%** | **~33.5 MiB** | 384 MB | 0.50 核 |
| `grafana` | **0 MB** | **0.05%** | **~76.2 MiB** | 256 MB | 0.50 核 |
| **合计** | **0 MB** | **~0.11%** | **~134.3 MiB** | **880 MB** | **1.95 核** |

### 2. 宿主机多模型 + 高并发 + AMD ROCm GPU 实测
> 实测环境：**AMD Radeon Graphics (`gfx1100`, 48 GB 显存 / ROCm 7.2.4)**：

- **GPU 显存零侵入**：`rocm-smi --showpids` 核验 `llm-guard` 进程 **0 MB 显存占用**；
- **多模型自动发现与监控**：自动发现 3 个自定义端口模型（`18081` vLLM、`18082` SGLang、`18083` Ollama），Prometheus HTTP SD 全绿；
- **高并发压测**：48 并发 540 次混合请求（真实 GPU 推理 + 360 次 `llm-guard` 接口并发），**1,227 req/s、100% 成功率**，`llm-guard` 内存压测前后恒定 **`7.00 MiB`** 无泄漏；
- **单模型假死故障隔离**：向模型 2 注入推理死锁后，`llm-guard` 自动抓出 `rocm-smi` 现场快照并重启模型 2 恢复服务，期间模型 1 与模型 3 **100% 持续正常服务零中断**。

### 宿主机环境安全与隔离说明

- **默认全程非特权容器运行**：独立容器、独立桥接网络与数据卷，不修改宿主机 Python / CUDA / ROCm 环境；宿主机已有 Docker 时绝不改动 `/etc/docker/daemon.json` 或重启宿主机 `dockerd`；`node-exporter` 仅只读（`:ro`）挂载宿主机路径（并自动兼容 Cloud Studio / DinD 非共享挂载环境）；仅在需要容器内重启宿主机 `systemd` 服务时才按需加载 `docker-compose.systemd.yml`；
- **一键零残留卸载**：执行 `llm-ops uninstall` 即可完整清理容器与全局命令。

---

## 项目目录结构

```text
.
├── cmd/llm-guard/              # Go CLI 入口 (serve / discover / check / version)
├── internal/
│   ├── config/                 # 零依赖 YAML/JSON 解析、环境变量替换与配置校验
│   ├── discovery/              # 多信号自定义端口自动发现 (Docker + Host Socket + HTTP 指纹)
│   ├── probe/                  # L1/L2/L3 三层健康探活、TTFT 测量与主流框架指标归一化
│   ├── healer/                 # 分级自愈 (Docker/Systemd/Command) + 熔断 + 故障现场快照
│   ├── collector/              # 0 显存占用 GPU 采集 + 轻量目标容器采集
│   ├── metrics/                # 零依赖 Prometheus 指标注册暴露器 (/metrics)
│   ├── dockerapi/              # 轻量 Docker Unix Socket 客户端
│   ├── notify/                 # Alertmanager 网关与 7 大告警渠道渲染分发
│   └── server/                 # HTTP API、Prometheus HTTP SD 与零停机热加载
├── deploy/
│   ├── docker-compose.yml              # 核心轻量化编排（带 CPU/内存硬限制与可选 dcgm profile）
│   ├── docker-compose.host-net.yml     # Linux 非特权 host-net 增强（支持 127.0.0.1 自定义端口）
│   ├── docker-compose.node-rootfs.yml  # 宿主机全盘挂载点监控叠加配置（按 mountinfo 自动启用）
│   ├── docker-compose.systemd.yml      # 可选：宿主机 Systemd 裸机模型自愈叠加配置（按需启用）
│   ├── docker-compose.gpu.yml          # 0 显存占用 NVIDIA utility 能力叠加配置
│   ├── docker-compose.rocm.yml         # 0 显存占用 AMD ROCm 透传叠加配置
│   ├── prometheus/                     # Prometheus 动态发现配置与 18 条大模型/GPU/节点告警规则
│   ├── alertmanager/                   # 告警分组、抑制防轰炸与网关路由
│   └── grafana/                        # 自动 Provisioning 数据源与 3 套中文专业 Dashboard JSON
├── configs/config.example.yaml         # 完整注释配置模板
├── scripts/
│   ├── install.sh                      # 纯 Docker 一键安装向导（无 Docker 自动装 Docker + 国内/国外源分流）
│   └── llm-ops.sh                      # 日常运维管理 CLI
├── .github/workflows/                  # GitHub Actions 自动测试与多架构 GHCR 镜像发布
├── Dockerfile                          # 多阶段极简镜像构建（零外部依赖，<20MB）
├── Makefile                            # 本地编译、测试、构建快捷命令
└── LICENSE                             # MIT License
```

---

## 自动化构建与发布 (CI/CD)

本项目已配置 [`.github/workflows/ci-release.yml`](.github/workflows/ci-release.yml)：
- 每次推送至 `main` 分支或语义化版本标签（如 `v1.0.5`）自动执行 `go vet`、`go test -race`、YAML/JSON/Shell 校验、`promtool`/`amtool` 规则校验，并构建发布 `linux/amd64` + `linux/arm64` 多架构镜像至 `ghcr.io/renzituo96/llm-ops:latest`；
- 如希望所有用户免编译秒拉镜像，请在 GitHub Packages 页面将 `llm-ops` 镜像可见性设为 **Public**。

---

## License

[MIT License](LICENSE)
