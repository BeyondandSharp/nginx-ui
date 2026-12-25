<div align="center">
      <img src="resources/logo.png" alt="Nginx UI Logo">
</div>

# Nginx UI Lite

[English](README.md) | 简体中文

**Nginx UI Lite** 是 [Nginx UI](https://github.com/0xJacky/nginx-ui) 的分支：一个用于管理 NGINX
配置、证书、日志、上游和节点的 Web 界面。它保留上游的 Web 界面、API、插件与功能集，并新增一个
用于管理远程节点 NGINX 的轻量级 Agent，同时拥有自己的版本、发布和容器构建流程。

| | |
|---|---|
| 上游基线 | Nginx UI **v3.3.0**（`internal/version/upstream.go`） |
| 版本 | **0.4.0**（`VERSION`） |
| 许可证 | AGPL-3.0（`LICENSE`） |

Nginx UI 界面本身的通用文档（站点、Stream、上游、证书、插件、MCP、CLI 以及配置参考）参见上游文档
[nginxui.com](https://nginxui.com)（源码在 `docs/` 下）。本 README 只说明本分支特有的内容。

## 目录

- [与上游的差异](#与上游的差异)
- [从源码构建](#从源码构建)
- [运行控制端与 Agent](#运行控制端与-agent)
- [Windows 上的 Agent](#windows-上的-agent)
- [Agent 升级](#agent-升级)
- [版本、发布与 CI](#版本发布与-ci)
- [开发与测试](#开发与测试)
- [与上游同步](#与上游同步)
- [仓库结构](#仓库结构)
- [许可与致谢](#许可与致谢)

## 与上游的差异

### 独立轻量 Agent

- `cmd/agent` 构建出 `nginx-ui-agent`：一个小型静态二进制，不带数据库、不带用户账户、没有 Web
  界面。它只暴露控制端管理该主机 NGINX 所需的原语：nginx 状态与控制（`nginx -t`、重载、重启）、
  配置读取与校验、站点事实、带回滚的原子文件事务（写入、测试、重载或回滚）、证书同步记录、上游探测、
  原始 NGINX 日志、整棵配置树恢复、自升级以及 Agent 信息。
- 它使用 Agent 协议 2（`internal/agentproto`），并通过签名 HTTP 消息（`internal/nodeauth`）认证
  控制端请求：先使用共享的 Node Secret，随后由控制端通过节点的配对接口把关系升级为配对的 Ed25519 密钥。
- 完整的 `nginx-ui` 二进制仍可运行在 Agent 模式：`nginx-ui agent serve`（协议 1，
  `internal/agentmode`）。控制端同时识别两种协议，并把 Agent 上报的原语能力映射为 Web 界面使用的 UI 能力。

### 控制端本地应答与节点感知界面

- 选中独立 Agent 节点时，只有该节点提供该原语的请求才会被转发给 Agent；属于控制端自身的功能——证书及其
  签发/续期、备份、插件及插件 webapp 资源、实时事件总线、NGINX 指令目录、设置与模板——都由控制端本地应答，
  因此选中 Agent 节点时这些页面依然可用（`api/agentnode/`、`internal/agentnode`）。
- Web 界面根据节点能力隐藏当前节点不支持的内容：日志索引与日志分析、站点导航与健康检查、维护模式、
  一键 HTTPS 签发、Streams、访问控制列表与密码文件（节点没有对应接口时），以及 Agent 升级页上的功能差异。
- 只读用户可读取节点页面会调用的控制端接口（`GET /api/agent/info`、
  `GET /api/agent/cert_sync/status`）；演示模式与写权限规则在转发之前就对原始调用方生效。

### 备份恢复到节点

- 备份页面可以把备份推送到独立 Agent 节点（`POST /api/backup/restore_node`，
  `app/src/views/backup/components/RestoreToNode.vue`）。节点需要具备 `restore` 能力；控制端通过
  `POST /api/agent/restore` 替换节点的整棵 NGINX 配置树（会排除 `conf.d/nginx-ui.conf`，避免 Agent
  用控制端的反向代理配置开始监听 80/443），然后执行 `nginx -t` 并重载。最多同时处理四个节点，每个节点都有
  独立结果，部分失败会显示出来。
- 同一个对话框还可以把备份里的数据库记录导入控制端而不覆盖现有行。导入时会清空副本、加密、委派等跨实例
  引用，把证书文件复制到控制端内部，并按表返回新增、跳过、失败的记录数。

### 插件使用上游版本

- 运维人员在界面上看到的是 Lite 版本（`nginx-ui -v`、Web 界面），但插件系统回答的是本次构建所基于的
  上游发行版：`internal/version/upstream.go` 的 `UpstreamVersion`。它用于 `min_nginx_ui_version`
  校验、插件可选的目录发行版、`NGINX_UI_VERSION` 以及插件握手中的主机版本（`internal/plugin/semver.go`）。
- 合并新的上游发行版时请同步调高 `UpstreamVersion`，见[与上游同步](#与上游同步)。

### 分支专属的工具与打包

- CI/CD 运行在 `.forgejo/` 下的 Forgejo Actions 上（发布、容器镜像、晋级与删除工作流，见
  `.forgejo/README.md`）。上游的 `.github` 目录已被有意移除。
- `Dockerfile.agent` 构建远程 Agent 镜像：独立 Agent 加它所管理的 NGINX，没有 UI、没有数据库、没有用户
  账户（端口 80、443、9000）。镜像基于 `nginx:alpine-slim`，只保留 njs 与 image-filter 两个动态模块，
  不含 geoip、xslt 和 acme。`Dockerfile.alpine` 与 `Dockerfile.trixie` 从源码构建控制端镜像（前端、
  静态后端以及内置的 DNS-01 插件）；`Dockerfile` 仍是面向预构建上下文的镜像定义。
- `install-central.sh` 在 Linux 上安装控制端和/或 Agent（支持 systemd、OpenRC、SysV init）：`-c`
  只装控制端，`-a` 只装 Agent，默认两者都装。控制端默认端口 9000（`--controller-port`），Agent 默认端口
  9001（`--agent-port`），以 `nginx-ui --config .../app.ini agent serve` 运行；两者装在同一台主机时会自动
  把 Agent 注册到控制端。`-l FILE` 用本地 Linux 压缩包安装（例如本仓库构建出的发布包），否则下载所选通道的
  发行包。
- 独立 Agent 也可以原生 Windows 服务运行，通过 `scripts/install-agent-windows.ps1` 安装，见
  [Windows 上的 Agent](#windows-上的-agent)。
- `scripts/sync-version.sh` 把 `VERSION` 同步到 `app/package.json` 和 Helm chart
  （`charts/nginx-ui/Chart.yaml`）；`--check` 用于校验两者是否一致。

## 从源码构建

前置条件：

- Go **1.27.5** 或更高（`go.mod` 要求）
- [Bun](https://bun.sh) —— 版本见 `package.json` 的 `packageManager` 字段（Bun 1.5.0）
- 只有构建完全静态的 Linux 二进制时才需要 `musl-gcc`

```shell
# 1. 前端（构建到 app/dist，被 Go 二进制内嵌）
bun install
bun run build

# 2. 版本写入：派生版本文件与 internal/version/version.gen.go
sh scripts/sync-version.sh
go generate ./cmd/version/

# 3. 后端
go build -tags=jsoniter \
  -ldflags "-s -w -X 'github.com/0xJacky/Nginx-UI/settings.buildTime=$(date +%s)'" \
  -o nginx-ui main.go
```

静态 Linux 二进制（完全静态链接，生产环境即用这种形式）：

```shell
CGO_ENABLED=1 CC=musl-gcc go build -trimpath -tags=jsoniter \
  -ldflags "-s -w --extldflags '-static' -X 'github.com/0xJacky/Nginx-UI/settings.buildTime=$(date +%s)'" \
  -o nginx-ui main.go
```

独立 Agent：

```shell
scripts/build-agent.sh --version "v$(cat VERSION)+agent.$(date -u +%Y%m%d%H%M)" --os linux --arch amd64
# → dist/nginx-ui-agent-linux-amd64（用 --out <path> 指定输出文件）
```

`go build -tags=unembed ./...` 可以在没有内嵌前端的情况下构建后端，适合在还没有前端构建产物时运行 Go 测试。

## 运行控制端与 Agent

控制端：

```shell
nginx-ui --config /usr/local/etc/nginx-ui/app.ini
```

首次访问 `http://<host>:9000`（`[server] Port` 默认值）会进入安装向导，创建管理员账户。
`app.example.ini` 说明了全部配置项。

独立 Agent（协议 2）：在节点上准备 `app.ini`：

```ini
[server]
Port = 9000

[node]
Name = <node name>
Secret = <node secret>
```

然后启动：

```shell
nginx-ui-agent --config /etc/nginx-ui/app.ini
```

再在控制端的「偏好设置 → 节点」中新增节点，URL（`http://<host>:9000`）、名称和 Node Secret 与上面保持一致。

完整二进制的旧版 Agent 模式（协议 1）：

```shell
nginx-ui --config /etc/nginx-ui/app.ini agent serve
```

该模式的节点密钥在节点首次启动时生成，用 `nginx-ui agent info --secret` 读取，再填入控制端的新增节点表单。
节点设置面板里的「Connect an Agent」引导展示的正是这个流程。

容器镜像：控制端各镜像变体暴露常规的 NGINX 与 nginx-ui 端口（80、443、9000）。远程 Agent 镜像要求在
`/etc/nginx-ui` 挂载包含节点名称和密钥的 `app.ini`，并把 `/etc/nginx`（站点与 `ssl/`）、`/etc/nginx-ui`
和 `/var/log/nginx` 放在卷上：

```yaml
services:
  agent:
    image: beyondandsharp/nginx-ui-lite:<tag>-agent
    restart: unless-stopped
    ports: ["80:80", "443:443", "9000:9000"]
    volumes:
      - ./nginx:/etc/nginx
      - ./nginx-ui:/etc/nginx-ui
      - ./logs/nginx:/var/log/nginx
```

空的 `/etc/nginx` 卷会在首次启动时从镜像内的模板初始化。`-agent` 镜像没有 Web 界面。

## Windows 上的 Agent

独立 Agent 也可以原生服务方式运行在 Windows 上（`windows/amd64`、`windows/arm64`）。支持 Windows 10
及以上、Windows Server 2016 及以上（Go 1.27 工具链基线），并已在 Windows Server 2025 + nginx 1.30 for
Windows 上验证。没有 Windows 容器镜像，请使用下面的原生安装脚本。

在提升权限的 PowerShell 5.1 中运行 `scripts/install-agent-windows.ps1`；二进制可以使用发布资产中的
`nginx-ui-agent-windows-amd64.exe`，或用
`scripts/build-agent.sh --version <version> --os windows --arch amd64` 构建：

```powershell
powershell -ExecutionPolicy Bypass -File .\install-agent-windows.ps1 `
  -BinaryPath .\nginx-ui-agent-windows-amd64.exe -SeedNginxConf
```

脚本把二进制复制到 `C:\Program Files\nginx-ui-agent`，创建数据目录 `C:\ProgramData\nginx-ui` 并把
ACL 限制为 SYSTEM 与 Administrators，仅在 `app.ini` 不存在时写入配置（新建时打印生成的 Node
Secret）。它通过 `nginx-ui-agent.exe service install --config <绝对路径>` 注册服务，在 Windows 防火墙
放行入站 TCP 端口，启动服务并等待 `http://127.0.0.1:<port>/healthz`。重复运行会停止并删除现有服务、
替换二进制、保留 `app.ini` 并重启服务。`-Uninstall` 会停止并删除服务、安装目录和防火墙规则，默认保留
数据目录，加 `-Purge` 一并删除。`-InstallDir`、`-DataDir`、`-NginxDir`、`-Port`（默认 9000）、
`-NodeName` 和 `-NodeSecret` 可覆盖默认值。

服务名为 `nginx-ui-agent`（显示名 “Nginx UI Agent”），自动启动，失败后由服务控制管理器重启。服务以
LocalSystem 运行，日志写入 `C:\ProgramData\nginx-ui\nginx-ui-agent.log`；控制台运行使用
`nginx-ui-agent.exe --config <路径>` 并输出到 stderr。可以用 `Get-Service`、
`Start-Service`/`Stop-Service` 管理，或执行 `nginx-ui-agent.exe service uninstall` 移除服务本身。

Agent 把配置和状态保存在数据目录中，因此该目录必须对服务（LocalSystem）可写。安装脚本写入
`[nginx] SbinPath`（默认 `C:\nginx\nginx.exe`），Agent 由此推导 nginx 前缀，并以此为基准解析相对的
`nginx -V` 路径。`-SeedNginxConf` 会把现有的 `<NginxDir>\conf\nginx.conf`（默认
`C:\nginx\conf\nginx.conf`）备份为 `nginx.conf.bak-<timestamp>`，写入最小配置，并在
`<NginxDir>\conf` 下创建 `conf.d`、`sites-available`、`sites-enabled`、
`streams-available`、`streams-enabled` 和 `ssl`。在 Windows 上每个启用的站点、Stream 和 `conf.d`
文件都必须以 `.conf` 结尾：裸 `*` 通配符也会匹配 `.` 和 `..`，nginx 随后会把目录当作配置文件读取并
失败，因此种子配置使用 `conf.d/*.conf`、`sites-enabled/*.conf` 和 `streams-enabled/*.conf`。nginx
for Windows 自带的 `nginx.conf` 没有包含这些目录。

Windows 上的差异：

- 负载平均值恒为 0；Windows 不提供的指标（网络 fifo/错误/丢包计数、swap cached、虚拟化角色、部分 CPU
  拓扑字段）为 0 或空。
- 启用站点或 Stream 时，进程有权限创建符号链接就创建符号链接；否则把目标内容写成普通文件副本，并按普通
  文件对账。
- 不跟踪 POSIX 文件权限位；内容不变时写入为空操作。
- 日志轮转：nginx for Windows 以不带删除共享的方式打开访问日志和错误日志，因此重命名正在写入的日志会被
  nginx 本身阻止，而不是 Agent（Agent 读取日志时以允许删除的共享模式打开）。请改用复制后截断的方式轮转；
  Agent 的实时跟踪会跟随截断，不会重放旧内容。`nginx -s reopen` 只有在与运行 nginx 的账户相同的情况下才
  有效（Agent 以 LocalSystem 运行）。
- 恢复：把从 Linux 节点取得的备份恢复到 Windows 节点时，需要 Windows 兼容的归档（`nginx.conf` 使用
  Windows 路径，且没有指向 `/usr/lib/nginx/modules` 的 `modules` 符号链接）；Windows 节点自己的备份可以
  正常恢复。控制端会为 Windows 目标把归档中的启用链接重写为 `.conf`。
- 通配符证书目录在 Windows 文件名中把 `*` 替换为 `#`，路径不区分大小写。

构建 Windows Agent 发布包时把目标系统指定为 `windows`（也可以用 `--os windows`）：

```shell
OUT_DIR=/usr/local/share/nginx-ui/agent-releases \
  scripts/build-agent-release.sh "v$(cat VERSION)+agent.$(date -u +%Y%m%d%H%M)" amd64 stable windows
# → nginx-ui-agent-windows-amd64.exe，并在 manifest.json 中记录 "os": "windows"
```

脚本通过 `scripts/agent-manifest.py` 登记产物；手工合并时传 `--os windows`，`--verify` 会校验每条
记录的 `os`。发布工作流还会构建 `nginx-ui-agent-windows-amd64.exe` 和
`nginx-ui-agent-windows-arm64.exe`。

## Agent 升级

控制端从不从互联网下载 Agent 发行包，而是从本地发布目录提供独立 Agent 的升级：`[node] AgentReleaseDir`，
默认 `/usr/local/share/nginx-ui/agent-releases`，目录中包含 `manifest.json` 和二进制文件。构建并登记一个
发行包：

```shell
# 写入控制端的发布目录（本地开发默认是 <repo>/dist/agent-releases，可用 OUT_DIR 覆盖）
OUT_DIR=/usr/local/share/nginx-ui/agent-releases \
  scripts/build-agent-release.sh "v$(cat VERSION)+agent.$(date -u +%Y%m%d%H%M)" amd64 stable
```

`scripts/build-agent-release.sh` 会构建 `cmd/agent` 并通过 `scripts/agent-manifest.py` 更新 manifest。Agent
版本形如 `v<version>+agent.<YYYYMMDDHHMM>`，并带有一个通道（`stable`、`prerelease` 或 `dev`）；
把目标系统指定为 `windows` 可以发布 Windows 二进制（见 [Windows 上的 Agent](#windows-上的-agent)）。

在 Agent 节点的「升级」页上，控制端从该 manifest 列出可用发行版、保存通道并推送所选二进制。Agent 会替换自身；
如果新版本没有在规定时间内报告目标版本，看门狗会回滚二进制（`[node] AgentUpgradeDeadlineSeconds`，默认 120 秒，
范围 30–600 秒）。升级要求节点已完成配对；`[node] AgentUpgradeAllowLegacy` 仅供开发使用。

## 版本、发布与 CI

- `VERSION` 是唯一设置版本号的地方。`./version.sh bump <version>` 会写入它、同步派生文件
  （`scripts/sync-version.sh`）、构建前端并执行 `go generate`。`scripts/sync-version.sh --check` 报告
  派生文件是否已过期。
- 发布标签必须是 `v<version>`（或 `<version>`）并且与 `VERSION` 一致。Forgejo 发布工作流
  （`.forgejo/workflows/release.yml`）在发布前运行 `.forgejo/release/preflight.sh`，并由
  `.forgejo/release/prepare.sh` 构建发布产物：`nginx-ui-<NAME>.tar.gz` 静态二进制、`app-dist.tar.gz`、
  `nginx-ui-agent-linux-amd64` 与 `nginx-ui-agent-linux-arm64`（Linux 的独立 Agent 原始二进制）、
  `nginx-ui-agent-windows-amd64.exe` 与 `nginx-ui-agent-windows-arm64.exe`（Windows 的独立 Agent
  二进制）以及 `SHA256SUMS`。
- 容器镜像由 `.forgejo/workflows/docker-publish.yml` 根据 `Dockerfile.alpine`、`Dockerfile.trixie`、
  `Dockerfile.agent` 构建。仓库设置、变量与标签规则见 `.forgejo/README.md`。

## 开发与测试

- Go 测试（与 CI 等价的命令，见 `AGENTS.md`）：
  `GOWORK=off go test -tags=unembed -race -cover -count=1 ./...`
- 前端：`bun run typecheck`、`bun run lint`，以及
  `cd app && bun test --isolate --define import.meta.env.DEV=false tests`。`bun run dev` 启动 Vite
  开发服务器（把 `/api` 代理到 `VITE_PROXY_TARGET`，默认 `http://localhost:9001`）。
- 代码风格与项目约定见 `AGENTS.md`。
- `nginx-ui ctl` 通过 API 从命令行管理运行中的实例：令牌、节点、证书、用户、nginx 控制以及通用 API 请求。
  见 `docs/guide/cli.md`。

## 与上游同步

远程仓库：

- `upstream` → `https://github.com/0xJacky/nginx-ui.git`
- `origin` → 本分支

```shell
git fetch upstream --tags
git merge upstream/dev      # 或某个发行标签，例如 v3.3.0
```

解决冲突时保留 Lite 的行为，同时采纳上游的新改动：

- `internal/kernel/boot.go` 里的 Agent 模式门控、独立 Agent 分发注册表（`api/agentnode/`、
  `internal/agentnode/`），以及供分发直接调用的控制端处理器（例如 `api/cert_deploy/cert_deploy.go`）
- `main.go` 中 hijacked 连接跟踪与带上限的优雅关闭排空
- `VERSION` 作为唯一版本源（`app/package.json`、`charts/nginx-ui/Chart.yaml` 跟随它），以及
  `internal/version/upstream.go` 中的插件主机版本
- 合并完成后，把 `internal/version/upstream.go` 中的 `UpstreamVersion` 更新为合并进来的上游发行版，并
  运行上面的 Go 与前端测试套件

## 仓库结构

| 路径 | 说明 |
|---|---|
| `main.go`、`api/`、`internal/`、`model/`、`router/`、`settings/`、`template/` | Go 后端（Nginx UI 及 Lite 新增部分） |
| `cmd/agent/` | 独立轻量 Agent（`nginx-ui-agent`，协议 2） |
| `internal/agentmode/`、`internal/agentproto/`、`internal/agentnode/`、`internal/agentupgrade/`、`internal/nodeauth/`、`api/agentnode/` | Agent 协议、控制端分发、配对与升级 |
| `api/backup/restore_node.go`、`internal/backup/`、`internal/backup/filetree/`、`cmd/agent/restore.go` | 备份导入与恢复到节点 |
| `internal/version/upstream.go` | 插件系统向上游报告的上游版本 |
| `app/` | Vue 3 + TypeScript 前端，构建后内嵌进二进制（`app/dist`） |
| `scripts/` | `sync-version.sh`、独立 Agent 构建与 manifest 脚本、Windows 安装脚本 `install-agent-windows.ps1` |
| `.forgejo/` | Forgejo Actions 工作流与发布钩子 |
| `Dockerfile`、`Dockerfile.alpine`、`Dockerfile.trixie`、`Dockerfile.agent` | 控制端与远程 Agent 镜像 |
| `charts/nginx-ui/` | Helm chart（版本随 `VERSION` 同步） |
| `docs/`、`resources/` | 文档源与资源 |
| `install-central.sh`、`install.sh` | Linux 安装脚本（前者为 Lite 的控制端/Agent 安装脚本，后者为上游安装脚本） |
| `VERSION`、`version.sh` | 版本源与版本维护脚本 |

## 许可与致谢

Nginx UI Lite 以 GNU Affero General Public License v3.0 许可发布——见 [LICENSE](LICENSE)。Nginx UI 由
[0xJacky](https://jackyu.cn/)、[Hintay](https://blog.kugeek.com/) 与
[Akino](https://github.com/akinoccc) 创建，并由 [0xJacky/nginx-ui](https://github.com/0xJacky/nginx-ui)
社区的贡献者共同开发；本分支由 BeyondandSharp 维护。上游文档见 [nginxui.com](https://nginxui.com)。
英文 README 为 [README.md](README.md)；`resources/readme/` 中保留了上游 README 的多语言翻译，上游文档源在
`docs/` 下（包含 `docs/zh_CN` 等语言目录）。
