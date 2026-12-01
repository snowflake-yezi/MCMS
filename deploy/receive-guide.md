# MCMS 收件部署与验收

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
    env.write('STALWART_RECOVERY_ADMIN=recovery:' + secrets.token_hex(32) + '\n')
PY
docker run --rm --user 0:0 -v "$shared:/setup" mcms-receive:domain-v1 init-receive /setup "inbox@$MCMS_MAIL_DOMAIN"
chown 65532:65532 "$shared/receive.json"
chmod 0400 "$shared/receive.json"
```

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

「邮箱账号」和「域名池」使用 `directory.json` 中独立的 Stalwart 服务身份，文件属主为 UID 65532，权限为 `0400`。新建邮箱的独立密码交由 Stalwart 处理。MCMS 通过 Stalwart 的 `impersonate` 权限读取受管邮箱，这项权限可以代管其他账号，应按高权限服务凭据保护。目录中的邮箱与域名可通过「同步域名和邮箱」恢复。更改部署主机时同步调整 `MCMS_MX_HOST`、`MCMS_MX_ADDRESSES`、内部 JMAP 地址和 TLS 域名。

域名暂停通过 Stalwart 的 SMTP 收件人检查生效。安装 `provision-pause.py` 前，先启动 MCMS 以完成数据库初始化。安装脚本为 Stalwart 配置独立的只读数据库身份并热加载规则。此后每个收件地址都会读取当前的域名状态。暂停的域名返回 `451`，让发送方稍后重试，已有邮件继续保留。点「启用域名」后，下一次投递即可恢复。若 Stalwart 暂时连不上 PostgreSQL，受管域名的来信也会暂缓，等待发送方重试。

## 已有实例升级

在私有 `/opt/mcms/shared/runtime.env` 中补入 `MCMS_MAIL_DOMAIN`、`MCMS_WEB_HOST` 和 `MCMS_MX_HOST`，填写实例当前已在使用的裸域名。需要推荐 A/AAAA 记录时，再设置 `MCMS_MX_ADDRESSES`，多个地址用逗号分隔。请保留原有数据库密码、管理员凭据和数据卷。发布对应版本镜像后，在 `/opt/mcms/current` 运行以下命令，让 Caddy、Stalwart 与 MCMS 读取相同站点配置。

```bash
docker compose --env-file /opt/mcms/shared/runtime.env -f deploy/receive.compose.yaml config --quiet
docker compose --env-file /opt/mcms/shared/runtime.env -f deploy/receive.compose.yaml up -d --wait
```

## 验收

管理员可在服务器运行 `python3 deploy/verify-directory.py`。脚本创建一次性 `.test` 邮件域和邮箱，在真实 SMTP 连接上验证收件、泛收件和域名暂停与恢复，同时检查独立密码登录、访问权限、正文搜索、DNS 和 DKIM 轮换。运行结束后会清理本次创建的测试对象。

从具备 TCP 25 出站的独立机器向自己的测试邮箱投递，记录打印的唯一编号。客户端会在 STARTTLS 中发送 MX SNI，校验证书链及主机名。在能访问工作台 HTTPS 的机器上，用该编号检查同一封邮件。请将示例命令中的主机、邮箱和凭据路径换为实际值。

```bash
python3 deploy/verify-receive.py --submit-only --smtp-host mx1.example.org --mailbox inbox@example.org
python3 deploy/verify-receive.py --check-token '投递生成的唯一编号' --web https://mail.example.org --mailbox inbox@example.org --login-file /opt/mcms/shared/web-login.txt
```

此步骤会核查正文和附件字节、原始 EML、已读与星标状态，以及移入回收站后移回收件箱。服务器本机也可运行 `verify-receive.py`，同时传入 `--smtp-address 127.0.0.1`、`--smtp-host`、`--mailbox`、`--web` 和 `--login-file` 来验证整个链路。

## 产品与端口

mailcow 是把 Postfix、Dovecot、Rspamd、管理后台等组件配好的一套开源自建邮局。Poste.io 把邮件服务、管理后台和 Webmail 打包进一个 Docker 镜像。三者要直接接收互联网来信，都需要让外部邮件服务器能接入 MX 的 TCP 25。直接向对方 MX 发信还需要本机能连接对方的 TCP 25。选择 SMTP 中继代发时可按服务商要求使用 587 或 465。本版交付的是收件链路。

MCMS 的设计侧重于同一账号跨多个授权邮箱检索中文正文，以及后续业务系统的事件和同步接口。设计文档中的十万封邮件查询低于 30 毫秒是性能目标，实际耗时受命中数量、正文长度和设备影响。[架构设计](../docs/architecture-design.md)

2026-11-28 的验收库中有两封邮件。Windows Edge 通过 SSH 隧道按正文编号查询，预热后连续测了 20 次，从发出 API 请求到收到并解析结果，P50 为 20 毫秒，P95 为 21 毫秒。十万封真实邮件的同类测试仍待验证。
