# MCMS 收件部署与验收

升级或迁移前，请按[备份、恢复与容量手册](../docs/backup-restore-runbook.md)运行[完整备份](backup-mcms.sh)，并用[恢复脚本](restore-mcms.sh)的 `--verify-isolated` 在隔离环境验收。完整备份会暂停收件，需安排维护窗口。

## 当前入口

| 用途 | 地址或命令 |
| --- | --- |
| Windows 私有管理台 | 配置 SSH 隧道后双击项目根目录 `start-mcms.cmd`，浏览器打开 `http://127.0.0.1:18082/overview`。SSH 转发只绑定本机回环地址。 |
| 网页凭据 | 服务器首次引导时将管理员密码写入 `/opt/mcms/shared/web-login.txt`。新邮箱使用者用自己的完整邮箱地址和创建时设置的密码登录。 |
| 本地开发状态页 | `deploy/start-local.ps1` 启动独立的 WSL 编排，地址为 `http://127.0.0.1:18080/`。 |
| 公网入站 | 以 `example.org` 为例，MX 指向 `mx1.example.org`，外部邮件服务器经 TCP 25 投递到 `inbox@example.org`。 |

Windows 使用远端收件台时，在仓库的 `key` 目录创建 `remote-ssh.json`，替换为自己的 SSH 主机、用户和私钥文件名。相对路径从 `key` 目录解析。先核对服务器 SSH 主机指纹并加入 `known_hosts`，再启动隧道。该目录只在本机保存。

```json
{"host":"mx1.example.org","user":"deploy","identityFile":"id_ed25519"}
```

## 新主机首次安装

以下步骤用于**空白主机的首次安装**。已有 `/opt/mcms/shared` 或 `mcms-receive` 数据卷时请跳到「已有实例升级」。将本版本代码放到 `/opt/mcms/current`。用 root 的 Bash 会话操作，需要 Docker Compose v2、Python 3 和 Certbot。下面各步骤在同一终端执行。

1. 配置 DNS 和网络。先将示例值换成自己的域名及公网地址。为 Web、MX 两个主机名建立 A 记录，为收件域名添加指向 MX 主机的 MX 记录（优先级 `10`）。如启用 AAAA，确保 IPv6 也能接入。入站放行 TCP 25（收信）、80（证书签发）和 443（网页）。

```bash
export MCMS_MAIL_DOMAIN=example.org
export MCMS_WEB_HOST=mail.example.org
export MCMS_MX_HOST=mx1.example.org
export MCMS_MX_ADDRESSES=192.0.2.25
```

2. 构建运行镜像，创建私有配置和初始账号。命令会在原有文件或同名项目数据卷存在时退出。数据库密码及首次引导凭据由随机数生成，直接写进 `0600` 的文件。

```bash
set -eu
umask 077
cd /opt/mcms/current
shared=/opt/mcms/shared
if [ -e "$shared" ] || [ -n "$(docker volume ls -q --filter label=com.docker.compose.project=mcms-receive)" ]; then
  echo '已有收件部署或数据卷，请按已有实例维护。' >&2
  exit 1
fi
docker build -t mcms-receive:domain-v1 .
install -d -m 0700 "$shared"
install -d -m 0755 "$shared/acme"
install -d -g 2000 -m 0750 "$shared/tls"
python3 - <<'PY'
from pathlib import Path
import os
import secrets
with Path('/opt/mcms/shared/runtime.env').open('x') as env:
    for name in ('MCMS_MAIL_DOMAIN', 'MCMS_WEB_HOST', 'MCMS_MX_HOST', 'MCMS_MX_ADDRESSES'):
        env.write(f'{name}={os.environ[name]}\n')
    env.write('MCMS_IMAGE=mcms-receive:domain-v1\n')
    env.write('MCMS_DB_PASSWORD=' + secrets.token_hex(32) + '\n')
    env.write('MCMS_SECRETS_KEY=' + secrets.token_hex(32) + '\n')
    env.write('STALWART_RECOVERY_ADMIN=recovery:' + secrets.token_hex(32) + '\n')
PY
docker run --rm --user 0:0 -v "$shared:/setup" mcms-receive:domain-v1 init-receive /setup "inbox@$MCMS_MAIL_DOMAIN"
chown 65532:65532 "$shared/receive.json"
chmod 0400 "$shared/receive.json"
```

在 `up -d` 前确保 `/opt/mcms/shared/runtime.env` 已包含上一步生成的 `MCMS_SECRETS_KEY=<64 位十六进制数>`，并私密备份。收件编排只读挂载两个 JSON 文件。若没有主密钥，MCMS 会尝试在 `/run/config` 创建 `secrets.key`，UID 65532 无写权限，启动会报错退出。

3. 准备同时覆盖 Web 和 MX 名称的公信证书。已有证书位于 `/etc/letsencrypt/live/mcms-receive/`。空白主机首次签发时可临时用 Caddy 提供 HTTP-01 验证，Certbot 会保存后续续期使用的 webroot `/opt/mcms/shared/acme`。已有这组有效证书时直接复制证书即可。

```bash
(
  docker run -d --rm --name mcms-first-acme -p 80:80 -v "$shared/acme:/srv/acme:ro" caddy:2-alpine caddy file-server --listen :80 --root /srv/acme
  trap 'docker stop mcms-first-acme >/dev/null' EXIT
  certbot certonly --webroot -w "$shared/acme" --cert-name mcms-receive -d "$MCMS_WEB_HOST" -d "$MCMS_MX_HOST"
)
```

```bash
lineage=/etc/letsencrypt/live/mcms-receive
install -m 0644 "$lineage/fullchain.pem" "$shared/tls/fullchain.pem"
install -g 2000 -m 0640 "$lineage/privkey.pem" "$shared/tls/privkey.pem"
```

4. 初始化 Stalwart，再启动整套服务。脚本会先保管永久管理员凭据，再移除一次性引导凭据，并验证每个邮箱的 JMAP 登录。续期 hook 会复制更新后的证书、重载 Caddy，并重启 Stalwart。

```bash
python3 deploy/bootstrap-receive.py
python3 deploy/provision-directory.py
docker compose --env-file "$shared/runtime.env" -f deploy/receive.compose.yaml up -d --wait
python3 deploy/provision-pause.py
install -d /etc/letsencrypt/renewal-hooks/deploy
install -m 0755 deploy/receive-renew.sh /etc/letsencrypt/renewal-hooks/deploy/mcms-receive
certbot renew --cert-name mcms-receive --dry-run
```

`stalwart-admin.json` 和 `web-login.txt` 仅供主机管理员读取。`receive.json` 供 MCMS 以 UID 65532 读取，其中 `users[].mailboxes` 列出成员可访问的邮箱。调整授权后，重启 `mcms` 服务重新加载配置。

单机 receive Compose 默认设置 `MCMS_AUTO_DETECT_PUBLIC_IP=true`，在自动模式下启动时探测并保存本机公网 IP。多副本或应用与 SMTP 分离部署应在 `runtime.env` 设置 `MCMS_AUTO_DETECT_PUBLIC_IP=false`，并配置实际 SMTP 入口地址。

「邮箱账号」和「域名池」使用 `directory.json` 中独立的 Stalwart 服务身份，文件属主为 UID 65532，权限为 `0400`。新建邮箱的独立密码交由 Stalwart 处理。MCMS 通过 Stalwart 的 `impersonate` 权限读取受管邮箱，这项权限可以代管其他账号，应按高权限服务凭据保护。目录中的邮箱与域名可通过「同步域名和邮箱」恢复。更改部署主机时同步调整 `MCMS_MX_HOST`、`MCMS_MX_ADDRESSES`、内部 JMAP 地址和 TLS 域名。

域名暂停通过 Stalwart 的 SMTP 收件人检查生效。先等待 `up -d --wait` 成功，再运行 `provision-pause.py`。内置 `mcms healthcheck` 在迁移和重加密完成后访问 `/api/v1/status`，PostgreSQL 与 Stalwart 就绪时返回 HTTP 200。安装脚本为 Stalwart 配置独立的只读数据库身份并热加载规则。此后每个收件地址都会读取当前的域名状态。暂停的域名返回 `451`，让发送方稍后重试，已有邮件继续保留。点「启用域名」后，下一次投递即可恢复。若 Stalwart 暂时连不上 PostgreSQL，受管域名的来信也会暂缓，等待发送方重试。

### 单机开箱和停用

域名的「停止分配」只禁止该域新建邮箱，既有邮箱继续收信；不要用「暂停域名」替代。管理员可通过 `PATCH /api/v1/admin/domains/{id}` 单独提交 `{"allocationEnabled":false}`。升级时字段默认开启，迁移旧域名时先关闭分配，再开放创建接口。

超级管理员可在邮箱列表停用和恢复使用默认权限的受管账号，保留密码及历史邮件。自定义权限账号不能直接切换。若显示状态待确认，请核实目录后重试；不要用「删除邮箱」代替停用，删除仍是永久操作。停用不撤回已发起的投递，旧连接可能继续工作。

安装和升级须在 MCMS 数据迁移完成后用本版本重新执行 `python3 deploy/provision-pause.py`。脚本只升级与旧内置规则内容一致的活动脚本，遇到自定义规则会退出。未安装收件策略时，仅修改账号权限不能保证 SMTP 在 RCPT 阶段拒收。安装后，暂停域名、已停用邮箱的主地址和启用中的明确别名返回 451；发送方可能重试，长期停用可能导致退信。上线前单独验证泛收件、加号寻址及其它重写规则。停止分配不应导致 451。

第三方新接入使用 [Open API](../docs/open-api-guide.md)。只在需要迁移 MailHub 客户端的独立实例配置 `MCMS_MAILHUB_COMPAT=true`，重建该 MCMS 容器生效；默认关闭。不应将现有 MailHub 的整个 `/api/v1` 反代切给 MCMS，两者也有各自的后台路由。

## 已有实例升级

**单机升级需要短维护窗口，不保证零停机。** 窗口前把新发布解包到 `/opt/mcms/releases/<tag>`，预先构建或拉取不可变版本标签的镜像（例如 `mcms-receive:v1.0.1`），核对并记录摘要，不复用旧标签或 `latest`。记录旧目录、镜像标签和摘要，保留旧镜像及配置。以下假定 `/opt/mcms/current` 是指向旧发布的软链接；若现为实体目录，先另行安排迁移到版本目录，勿覆盖。

窗口开始后隔离外部流量，暂停任务和其他写入者，直到验收通过。全备会暂时停止 SMTP/IMAP，结束后尝试重启原先运行的服务。普通升级停机时，MCMS 收到 `SIGTERM` 后最多用 20 秒排空请求和后台任务，Compose 的 `stop_grace_period: 25s` 为退出留有余量；不要用强杀代替。按演练耗时另留备份、迁移、验收和回退时间。

**先保留原样检查点，再改配置或迁移数据。** 在带本版恢复工具的发布目录中运行（Linux root，需 `python3-cryptography` 和 OpenSSL）。`old` 指向当前正在运行的旧发布，使用原 Compose 和原 `runtime.env`。当前格式默认严格检查：

```bash
set -euo pipefail
tag=v1.0.1  # 替换为已核验的版本
release=/opt/mcms/releases/$tag
cd "$release"
test -L /opt/mcms/current
previous=$(readlink -f /opt/mcms/current)
old=$previous/deploy/receive.compose.yaml
backup=$(deploy/backup-mcms.sh --compose-file "$old")
deploy/restore-mcms.sh --verify-isolated --backup-dir "$backup"
```

若确认是尚无 `mcms_mailbox_stats`、`mailbox_uid` 或尚未迁移明文凭据的旧实例，改用以下两条（不是绕过校验的重试开关）。已加密的库仍须在私有环境文件中提供匹配的原密钥及旧密钥；不要先生成替代值。升级后重新做严格全备。

```bash
backup=$(deploy/backup-mcms.sh --allow-legacy --compose-file "$old")
deploy/restore-mcms.sh --allow-legacy --verify-isolated --backup-dir "$backup"
```

在私有 `/opt/mcms/shared/runtime.env` 中补入 `MCMS_MAIL_DOMAIN`、`MCMS_WEB_HOST` 和 `MCMS_MX_HOST`，填写实例当前已在使用的裸域名。需要推荐 A/AAAA 记录时，再设置 `MCMS_MX_ADDRESSES`，多个地址用逗号分隔。请保留原有数据库密码、管理员凭据和数据卷。升级前备份数据库和私有配置。

**先归档没有邮箱 UID 的已发邮件。** 迁移使用 `SELECT count(*) FROM mcms_sent_message WHERE mailbox_uid = '' AND deleted_at IS NULL` 检查活跃旧记录。表不存在或计数为零时直接升级。计数大于零时，启动会报告行数并退出。历史版本可能还没有这两列，以下等价查询也适用于这种旧表。在 `/opt/mcms/current` 运行，先停止旧 MCMS 写入，保留 PostgreSQL 运行。

```bash
dc=(docker compose -p mcms-receive --env-file /opt/mcms/shared/runtime.env -f "$old")
"${dc[@]}" stop mcms
pg=("${dc[@]}" exec -T postgres psql -X -v ON_ERROR_STOP=1 -U mcms -d mcms)
"${pg[@]}" -Atc "SELECT to_regclass('mcms_sent_message')"   # 空结果可跳过下面的查询
legacy="coalesce(to_jsonb(s)->>'mailbox_uid','')='' AND to_jsonb(s)->>'deleted_at' IS NULL"
"${pg[@]}" -Atc "SELECT count(*) FROM mcms_sent_message s WHERE $legacy"
# 仅当计数大于零时执行。文件包含私人邮件，保存在受限目录。
umask 077
archive=$(mktemp /opt/mcms/shared/legacy-sent.XXXXXXXX.csv)
"${pg[@]}" -c "COPY (SELECT s.* FROM mcms_sent_message s WHERE $legacy) TO STDOUT WITH CSV HEADER" > "$archive"
```

核对私有归档完整后，仅为这次升级在 `runtime.env` 设置 `MCMS_ALLOW_LEGACY_SENT_SCRUB=true`。启动会清除这些无法证明归属的邮件内容。升级成功后移除该变量并重建 MCMS。

**重启前先检查加密密钥。** 若 `/opt/mcms/shared/runtime.env` 缺少 `MCMS_SECRETS_KEY` 且旧库仅含明文，请添加 `MCMS_SECRETS_KEY=<64 位十六进制数>`。在确认该变量完全缺失后，可用以下命令将随机值直接追加到已有的私有文件。若原部署已启用加密（包括使用 `secrets.key` 文件），请将原主密钥安全迁入该变量，保留旧库的解密能力。

```bash
python3 - <<'PY'
from pathlib import Path
import re
import secrets

with Path('/opt/mcms/shared/runtime.env').open('r+') as env:
    if re.search(r'^\s*(?:export\s+)?MCMS_SECRETS_KEY\s*=', env.read(), re.MULTILINE):
        raise SystemExit('已存在主密钥配置，请私下核对其值。')
    env.seek(0, 2)
    env.write('\nMCMS_SECRETS_KEY=' + secrets.token_hex(32) + '\n')
PY
```

MCMS 启动时会自动加密 PostgreSQL 中已有的中继密码和 Webhook 签名密钥。轮换时，在同一私有文件中将原主密钥放入 `MCMS_SECRETS_KEY_PREVIOUS`（多个旧值用逗号分隔），再将新的 64 位十六进制密钥设为 `MCMS_SECRETS_KEY`。用下方 `up -d --wait` 重建服务，使其读取新环境并重加密。等待 MCMS 健康检查成功后可移除旧值并再次重建，旧备份仍应配套保管对应密钥。

**激活新发布。** 在私有 `runtime.env` 中把 `MCMS_IMAGE` 改为已验证的新标签（如 `mcms-receive:v1.0.1`），清除 shell 中同名覆盖变量。确认旧 MCMS 已停止，继续在同一 Bash 会话中执行。`config --quiet` 仅检查编排，不能确认密钥有效。

```bash
unset MCMS_IMAGE
dc=(docker compose -p mcms-receive --env-file /opt/mcms/shared/runtime.env)
"${dc[@]}" -f "$release/deploy/receive.compose.yaml" config --quiet
ln -sT "$release" /opt/mcms/current.next
mv -Tf /opt/mcms/current.next /opt/mcms/current
cd /opt/mcms/current
"${dc[@]}" -f deploy/receive.compose.yaml up -d --wait --wait-timeout 180
curl -fsS http://127.0.0.1:18082/api/v1/status
```

确认实际镜像摘要正确、状态接口返回 200，核对管理员和邮箱登录、目录、检索、收发及附件，再按下节验收并分阶段恢复流量。**回退**：若启动或验收失败，保持隔离并停止新 MCMS。确认数据库、配置和密钥向后兼容后，恢复旧 `MCMS_IMAGE` 和配置，将 `release` 设为 `$previous`，重复激活及健康检查。若已发生不兼容迁移，按[整机恢复与回退](../docs/backup-restore-runbook.md#4-整机恢复与回退)用旧 Compose、旧镜像和升级前的同批完整备份恢复，完成凭据与游标对账后才可放流。

## 验收

管理员可在服务器运行 `python3 deploy/verify-directory.py`。脚本创建一次性 `.test` 邮件域和邮箱，在真实 SMTP 连接上验证收件、泛收件和域名暂停与恢复，同时检查独立密码登录、访问权限、正文搜索、DNS 和 DKIM 轮换。运行结束后会清理本次创建的测试对象。

从具备 TCP 25 出站的独立机器向自己的测试邮箱投递，记录打印的唯一编号。客户端会在 STARTTLS 中发送 MX SNI，校验证书链及主机名。在能访问工作台 HTTPS 的机器上，用该编号检查同一封邮件。请将示例命令中的主机、邮箱和凭据路径换为实际值。

```bash
python3 deploy/verify-receive.py --submit-only --smtp-host mx1.example.org --mailbox inbox@example.org
python3 deploy/verify-receive.py --check-token '投递生成的唯一编号' --web https://mail.example.org --mailbox inbox@example.org --login-file /opt/mcms/shared/web-login.txt
```

此步骤会核查正文和附件字节、原始 EML、已读与星标状态，以及移入回收站后移回收件箱。服务器本机也可运行 `verify-receive.py`，同时传入 `--smtp-address 127.0.0.1`、`--smtp-host`、`--mailbox`、`--web` 和 `--login-file` 来验证整个链路。

## 登录代理与公开客户端地址

Caddy 用 TCP 对端覆盖 `X-Real-IP`。`MCMS_TRUSTED_PROXIES` 接受逗号分隔的 IP、CIDR 或代理主机名。Compose 默认仅信任 `caddy` 主机名解析出的容器 IP，并定期刷新 DNS 缓存。经 SSH 隧道直连时，登录限流与审计日志均使用 TCP 对端地址。

收件 Compose 将宿主机 TCP 993 映射到 Stalwart（`993:993`）。开放公网 IMAPS 时，在防火墙和云安全组放行 TCP 993。Stalwart 复用收件 TLS 证书，证书需覆盖对外公布的 IMAP 主机名。在 `runtime.env` 设置 `MCMS_PUBLIC_IMAP_HOST`（`MCMS_PUBLIC_IMAP_PORT` 默认 993）、`MCMS_PUBLIC_SMTP_HOST`（`MCMS_PUBLIC_SMTP_SSL_PORT` 默认 465，`MCMS_PUBLIC_SMTP_STARTTLS_PORT` 默认 587）或 `MCMS_PUBLIC_JMAP_URL`。经认证的 `GET /open/v1/health` 与 `POST /open/v1/mailboxes` 仅在 `connection` 中返回已配置的协议，未配置时省略 `connection`。这些变量仅控制响应内容。

## 产品与端口

mailcow 是把 Postfix、Dovecot、Rspamd、管理后台等组件配好的一套开源自建邮局。Poste.io 把邮件服务、管理后台和 Webmail 打包进一个 Docker 镜像。三者要直接接收互联网来信，都需要让外部邮件服务器能接入 MX 的 TCP 25。直接向对方 MX 发信还需要本机能连接对方的 TCP 25。选择 SMTP 中继代发时可按服务商要求使用 587 或 465。MCMS 支持公网收件及通过已配置的 SMTP 中继发信。管理员可按发件域路由、设置通道每日限额，并一键发送测试邮件。Webmail 按超级管理员、域管理员、普通成员和邮箱授权开放操作，第三方可用具有 `messages:send` 权限的 API Key 调用 `POST /open/v1/messages/send`。

MCMS 的设计侧重于同一账号跨多个授权邮箱检索中文正文，以及供业务系统使用的 Webhook 事件和游标同步接口。设计文档中的十万封邮件查询低于 30 毫秒是性能目标，实际耗时受命中数量、正文长度和设备影响。[架构设计](../docs/architecture-design.md)

2026-11-28 的验收库中有两封邮件。Windows Edge 通过 SSH 隧道按正文编号查询，预热后连续测了 20 次，从发出 API 请求到收到并解析结果，P50 为 20 毫秒，P95 为 21 毫秒。十万封真实邮件的同类测试仍待验证。
