# Mail Comprehensive Management System (MCMS)

MCMS 是面向个人和团队的自建多域名邮件管理系统。管理员可以接入域名、开通邮箱和管理收件规则。成员用邮箱地址和独立密码登录，在同一个工作台处理获授权邮箱的来信。GitHub 仓库名为 `MSMS`，应用名为 `MCMS`。

## 当前功能

| 功能 | 可以做什么 |
| --- | --- |
| 域名与邮箱 | 接入已有域名、查询注册状态、创建邮箱、管理别名和泛收件地址、重置邮箱密码。控制台生成 MX、SPF、DKIM、DMARC 配置，支持检查公网 DNS 及轮换 DKIM 签名。 |
| 收件工作台 | 按邮箱和文件夹浏览，跨授权邮箱搜索主题、地址、附件名及每封邮件前 128 KiB 的正文。支持安全预览、下载附件与原始 EML、标记已读和星标、归档及移至回收站。 |
| 管理与运维 | 设置入站规则，检查隔离邮件，查看审计和投递日志，运行服务诊断。出站中继和按域路由处于 Beta 阶段，可配置通道并验证 SMTP/TLS 握手。 |
| 第三方集成 | 为调用方分配权限受限的 API Key。通过 `/open/v1` 管理域名和邮箱、检索邮件、按游标增量同步和导出 JSONL。Webhook 支持签名、失败重试及重新投递。 |

Stalwart 保存邮件原文。Go 控制面通过 JMAP 读取邮件，并将可搜索内容同步到 PostgreSQL。React 界面随 Go 程序一起发布，Caddy 提供网页入口。当前网页支持收件，写信和真实对外投递仍待交付。更多设计目标见[架构文档](docs/architecture-design.md)。

## 本地启动

在仓库根目录执行命令。开发编排包含 MCMS、PostgreSQL 17、Stalwart 和 Caddy，默认只在本机发布 Web 端口。首次启动可查看服务状态。要登录邮箱并接收外部来信，还需完成下方的收件部署。

**Windows + WSL Ubuntu**。在 Ubuntu 中安装并启动 Docker Engine 和 Compose v2，在 Windows PowerShell 执行启动脚本。

```powershell
.\deploy\start-local.ps1
```

脚本会生成数据库密码、启动服务并打开浏览器。Windows 已安装 Docker Desktop 时，也可以直接使用 Compose。

```powershell
.\deploy\init-env.ps1
docker compose --env-file deploy/.env -f deploy/compose.yaml up -d --build --wait
```

**Linux 或 macOS**。准备 Docker Compose v2 和 OpenSSL，首次运行时生成本地数据库密码。

```sh
if [ ! -f deploy/.env ]; then
  (umask 077 && db_password=$(openssl rand -hex 32) && printf 'MCMS_DB_PASSWORD=%s\n' "$db_password" > deploy/.env)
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

## 源码开发与测试

需要 Go 1.25+、Node.js 22.12+ 和 npm。Go 编译时会嵌入 `web/dist`，请先构建前端。

```sh
npm --prefix web ci
npm --prefix web run build
go run ./cmd/mcms
```

控制面默认监听 `localhost:8080`。另开终端运行 `npm --prefix web run dev` 即可使用前端热更新，Vite 会将 API 请求转发到本地 Go 服务。独立启动 Go 时，通过 `PGHOST` 等 PostgreSQL 环境变量设置数据库连接，通过 `MCMS_JMAP_SESSION_URL`、`MCMS_RECEIVE_CONFIG` 和 `MCMS_DIRECTORY_CONFIG` 接入已配置的邮件服务。

```sh
npm --prefix web run typecheck
go test ./...
go vet ./...
```

数据库集成测试需要将 `MCMS_TEST_POSTGRES` 指向独立的 PostgreSQL 17 测试库。Stalwart 管理集成测试需要一次性本地实例，未配置测试依赖时相应测试会跳过。也可在开发编排中运行十万封合成邮件的数据库搜索基准。它统计预分词短正文查询的 P50、P95 耗时。

```sh
docker compose --env-file deploy/.env -f deploy/compose.yaml exec -T postgres psql -X -U mcms -d mcms < bench/body-search.sql
```
