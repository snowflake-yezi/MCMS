# Mail Comprehensive Management System (MCMS)

MCMS 是面向个人和团队的自建多域名邮件管理系统。管理员可以接入域名、开通邮箱和管理收件规则。成员用邮箱地址和独立密码登录，在同一个工作台使用获授权的邮箱收发邮件。GitHub 仓库名为 `MSMS`，应用名为 `MCMS`。

## 当前功能

| 功能 | 可以做什么 |
| --- | --- |
| 目录完整性与查找 | 通过邮箱 UID 区分同址重建前后的账号，隔离授权、草稿和已发送记录。PostgreSQL 在授权范围内完成搜索、汇总、排序和分页，`MailboxPicker` 按需查找邮箱。 |
| 邮件往来 | 在「相关往来」面板查看关联的收件与发件回执，写信时选择最近收件人。附件灯箱只预览支持的光栅图片，不内联打开 SVG 或 HTML。 |
| 同步与运行状态 | 后台任务限制并发，JMAP 网络请求期间不持有数据库锁。SSE 按订阅做 O(1) 权限匹配，缓冲溢出时发送 `resync` 提示重新拉取。支持优雅停机，超级管理员可查看调度、队列、数据库与 SSE 指标。 |
| 备份与灾备 | 完整备份包含 PostgreSQL、Stalwart 双卷和私有配置。发布前核对统计、数据和密文，支持隔离恢复演练、暂存库校验与切换。 |
| 域名与邮箱 | 接入域名、查询注册状态、检查公网 DNS，自动生成和轮换 DKIM。控制台推测 DNS 托管根域，生成适合阿里云、腾讯云和 Cloudflare 的相对主机记录。使用委派子域时可确认实际托管区，越界记录单列。可创建邮箱、管理别名和泛收件地址、重置邮箱密码。 |
| 统一收发工作台 | 跨邮箱检索、聚合收发，用纯文本或 HTML 写信并添加附件，支持回复、全部回复和转发。草稿自动保存到 PostgreSQL，版本检查防止跨标签页覆盖，离开写信路由前会保存。已发送记录列出投递结果，可仅重试失败的收件人。 |
| 阅读与整理 | 按发件人、邮箱域名、本地时区日期、未读、星标和附件筛选，突出显示关键词。安全 HTML 预览默认拦截远程图片，可为单封邮件放行。支持下载附件和 EML。批量整理会校验邮箱 UID 并逐项返回结果，在工作台按 `?` 查看快捷键。 |
| 账号权限与安全 | PostgreSQL 持久化会话，服务重启后有效会话可继续使用。超级管理员、域管理员和普通成员按角色操作，域授权和绑定邮箱 UID 的授权实时生效。平台用户可修改密码、撤销其他会话，当前 Cookie 随之轮换，登录状态跨标签页同步。`secretbox` 用 AES-256-GCM 加密中继密码与 Webhook 签名密钥，支持密钥轮换。Webhook 在拨号时检查目标地址，防御 SSRF。 |
| 运维与出站管理 | 配置 SMTP 中继并一键发送测试邮件，按发件域选择出站路由，以通道每日限额控制发送量。可设置入站规则、处置隔离邮件、按游标翻阅统一入站和出站投递流水、查看审计日志并运行系统诊断。 |
| 第三方开放平台 | `/open/v1` 支持域名、邮箱及限域别名管理，邮件检索、原文和附件下载。发信需要 `messages:send`，已发送查询接受 `messages:send` 或 `messages:read`。创建域名、创建邮箱和发信支持原子 `Idempotency-Key`。每个 Key 分别限制读写频率，写操作记录审计。支持按提交序游标增量同步、NDJSON 批量导出，以及事务性 Webhook Outbox 投递、重试和重放。[中文开发指南](docs/open-api-guide.md) · [OpenAPI 3.1 规范](docs/openapi-open-v1.yaml) |

Stalwart 保存入站邮件原文。Go 控制面通过 JMAP 读取邮件，将正文前 128 KiB 等可搜索内容同步到 PostgreSQL，并通过 SMTP 执行出站投递。React 界面随 Go 程序发布，Caddy 提供网页入口。实现与原始设计的对照见[架构文档](docs/architecture-design.md)。

## 本地启动

在仓库根目录执行命令。开发编排包含 MCMS、PostgreSQL 17、Stalwart 和 Caddy，默认只在本机发布 Web 端口。首次启动可查看服务状态。要登录邮箱并接收外部来信，还需完成下方的收件部署。

**Windows + WSL Ubuntu**。在 Ubuntu 中安装并启动 Docker Engine 和 Compose v2，在 Windows PowerShell 执行启动脚本。

```powershell
.\deploy\start-local.ps1
```

脚本首次运行时会生成数据库密码和凭据加密密钥、启动服务并打开浏览器。Windows 已安装 Docker Desktop 时，也可以直接使用 Compose。

```powershell
.\deploy\init-env.ps1
docker compose --env-file deploy/.env -f deploy/compose.yaml up -d --build --wait
```

**Linux 或 macOS**。准备 Docker Compose v2 和 OpenSSL，首次运行时生成独立的数据库密码和凭据加密密钥。已有 `.env` 时请保留原值，按升级指南补齐缺少的加密密钥。

```sh
if [ ! -f deploy/.env ]; then
  (umask 077 && db_password=$(openssl rand -hex 32) && secrets_key=$(openssl rand -hex 32) &&
    printf 'MCMS_DB_PASSWORD=%s\nMCMS_SECRETS_KEY=%s\n' "$db_password" "$secrets_key" > deploy/.env)
fi
docker compose --env-file deploy/.env -f deploy/compose.yaml up -d --build --wait
```

启动后可以[打开本地工作台](http://localhost:18080/)。

`GET /healthz` 检查 MCMS 进程，`GET /api/v1/status` 检查数据库和邮件内核。需要换端口时，在 `deploy/.env` 中设置 `MCMS_WEB_PORT` 并重新启动编排。以下命令停止服务并保留数据卷。

```sh
docker compose --env-file deploy/.env -f deploy/compose.yaml down
```

Docker 安装在 WSL 中时，可从 Ubuntu 执行这条命令，也可在 PowerShell 的 `docker` 前加 `wsl -d Ubuntu --`。

## 部署远端收件服务

准备一台具备公网入站 TCP 25 的 Linux 主机、一个自己持有的域名，以及 Docker Compose v2、Python 3 和 Certbot。用自己的域名替换示例中的 `example.org`。

1. 为网页主机 `mail.example.org` 和邮件主机 `mx.example.org` 设置 DNS 地址记录。将收件域名 `example.org` 的 MX 指向 `mx.example.org`，并放行 25、80、443 端口。
2. 按部署指南配置站点名称和 TLS，在空白实例初始化收件账号及 Stalwart 管理权限，启动收件编排。已有实例升级前备份配置和数据卷。
3. 登录 Web 管理台，在「域名池」接入域名并检查 DNS，在「邮箱账号」开通邮箱。新邮箱可使用完整地址和独立密码登录。
4. 从能向目标 TCP 25 发起连接的另一台机器运行 SMTP 验收。脚本使用 STARTTLS 投递含附件的测试邮件，并可按唯一编号核查工作台中的正文、附件与原始 EML。

首次安装、证书续期、私有管理入口和完整验收命令见[收件部署指南](deploy/receive-guide.md)。

部署使用的 SSH 私钥、网页和数据库密码、证书私钥与邮箱数据应保存在自己的环境中。Windows 隧道读取本机的 `key/remote-ssh.json`，服务器从 `/opt/mcms/shared/runtime.env` 读取站点参数与数据库密码。

## 升级与运维

单机升级需要短维护窗口。按[备份、恢复与容量手册](docs/backup-restore-runbook.md)运行[备份脚本](deploy/backup-mcms.sh)，用[恢复脚本](deploy/restore-mcms.sh)的 `--verify-isolated` 验证检查点，再按[升级步骤](deploy/receive-guide.md#已有实例升级)切换版本。正式恢复会清空历史会话，重新开放流量前必须核对凭据、授权和 Open API 消费游标。

## 源码开发与测试

需要 Go 1.25+、Node.js 22.12+ 和 npm。Go 编译时会嵌入 `web/dist`，请先构建前端。

```sh
npm --prefix web ci
npm --prefix web run build
go run ./cmd/mcms
```

另开终端运行 `npm --prefix web run dev` 使用热更新。Vite 将 `/api`、`/open`、`/healthz` 转发到 `http://127.0.0.1:8080`。

| 环境变量 | 用途 |
| --- | --- |
| `MCMS_LISTEN` | Go 监听地址，源码运行默认 `127.0.0.1:8080`。 |
| `PGHOST`、`PGDATABASE`、`PGUSER`、`PGPASSWORD`、`PGSSLMODE` | 设置主机后启用 PostgreSQL。其余参数分别指定数据库、用户、密码和 TLS 模式。 |
| `MCMS_SECURE_COOKIES` | 设为 `true` 给会话 Cookie 加 Secure 标志，生产环境使用 HTTPS。 |
| `MCMS_TRUSTED_PROXIES` | 允许提供客户端 IP 的反向代理，逗号分隔，可填写 IP、CIDR 或代理主机名。直接运行默认不信任代理。Compose 默认仅信任 `caddy` 主机名解析出的容器 IP。 |
| `MCMS_PUBLIC_IMAP_HOST`、`MCMS_PUBLIC_IMAP_PORT` | 已发布的 IMAP 主机及端口（默认 993）。 |
| `MCMS_PUBLIC_SMTP_HOST`、`MCMS_PUBLIC_SMTP_SSL_PORT`、`MCMS_PUBLIC_SMTP_STARTTLS_PORT` | 已发布的 SMTP 客户端主机及 TLS、STARTTLS 端口（默认 465、587）。 |
| `MCMS_PUBLIC_JMAP_URL` | 已发布的 JMAP 会话 URL。创建邮箱仅返回已配置的协议端点，这些变量不会开放端口。 |
| `MCMS_SECRETS_KEY`、`MCMS_SECRETS_KEY_PREVIOUS` | 主密钥建议用 32 个随机字节的十六进制编码。轮换时用逗号分隔旧密钥，启动时以新主密钥重新加密。 |
| `MCMS_SECRETS_KEY_FILE` | 未提供主密钥时读取此文件，否则回退到 `MCMS_RECEIVE_CONFIG` 同目录的 `secrets.key`。文件缺失时会尝试创建，需可写的持久目录。无密钥、无文件路径且无收件配置时，旧明文库只记录告警，已加密库会拒绝启动。 |
| `MCMS_RECEIVE_CONFIG`、`MCMS_DIRECTORY_CONFIG` | 分别指定收件账号 JSON 和 Stalwart 目录服务身份 JSON。目录服务需要已启用收件配置。 |
| `MCMS_DIRECTORY_JMAP_URL`、`MCMS_JMAP_SESSION_URL` | 分别指定目录管理 JMAP 端点和邮箱 JMAP 会话发现地址。 |
| `MCMS_AUTO_DETECT_PUBLIC_IP` | 设为 `true` 时，自动模式会在启动时探测公网 IP 并写入共享入口设置。单机 receive Compose 默认开启，独立运行默认关闭。多副本或 SMTP 分离部署请设为 `false`。 |
| `MCMS_MX_HOST`、`MCMS_MX_ADDRESSES` | MX 主机名，以及用于推荐 A/AAAA 记录的逗号分隔 IP 地址。 |
| `MCMS_STALWART_HEALTH_URL` | 状态检查请求的 Stalwart 健康端点。 |

验证命令如下。前端 `test` 依次运行 Vitest 和 Node 生命周期测试。

```sh
npm --prefix web run test
npm --prefix web run typecheck
npm --prefix web run build
go vet ./...
go test -count=1 ./...
```

数据库集成测试需要将 `MCMS_TEST_POSTGRES` 指向独立的 PostgreSQL 17 测试库。Stalwart 管理集成测试需要一次性本地实例，未配置测试依赖时相应测试会跳过。也可在开发编排中运行十万封合成邮件的数据库搜索基准。它统计预分词短正文查询的 P50、P95 耗时。

```sh
docker compose --env-file deploy/.env -f deploy/compose.yaml exec -T postgres psql -X -U mcms -d mcms < bench/body-search.sql
```
