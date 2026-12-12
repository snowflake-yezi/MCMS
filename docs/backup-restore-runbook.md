# MCMS 单机备份、恢复与容量手册

适用于 [receive 部署](../deploy/receive-guide.md)，默认项目 `mcms-receive`、数据库及用户 `mcms`、PostgreSQL 17。**要恢复邮件原文和附件，必须用同一批完整备份。** PostgreSQL 保存目录、索引和业务状态，不能代替 Stalwart 的邮件库。

## 1. 备份前核对

用 Linux root、Bash、本机 Docker Compose v2、Python 3.10+ 和 `cryptography`（Debian/Ubuntu：`apt install python3-cryptography`）、GNU coreutils、flock、OpenSSL 和 curl。保留整个发布目录，两个脚本依赖同目录的 `recovery-files.py`、`recovery-db.py`、`recovery_credentials.py`、`recovery_compose.py` 及部署工具。预先准备 `postgres:17-alpine`、`caddy:2-alpine`（也用作无网络 tar 工具）、对应版本的 Stalwart 和 MCMS 镜像。记录镜像摘要和发布版本，私有镜像另存到受控仓库。

| 核对项 | 备份内容与边界 |
| --- | --- |
| PostgreSQL | `postgres.dump` 为 `pg_dump -Fc --no-owner --no-acl`；`schema.sql` 为结构核验副本。两个导出与所有 `public.mcms_*` 表计数共享同一只读快照。不是物理备份，不含 WAL、集群角色或自定义授权。 |
| Stalwart | `mail_config.tar.gz` 和 `mail_data.tar.gz` 对应 `/etc/stalwart`、`/var/lib/stalwart`。完整备份先停 MCMS，再停 Stalwart，卷只读挂载。要求普通文件和目录，不接受符号链接或特殊文件。 |
| 私有配置 | `/opt/mcms/shared/runtime.env`、`receive.json`、`directory.json`。如存在也收录 `stalwart-admin.json`、`smtp-pause.json`、`web-login.txt`；启用暂停视图时必须有 `smtp-pause.json`。核对域名、服务身份及其授权。 |
| 密钥 | **另将 `MCMS_DB_PASSWORD`、`MCMS_SECRETS_KEY`、`MCMS_SECRETS_KEY_PREVIOUS` 按备份批次加密离线托管。** 丢失匹配的主密钥将无法解密中继密码和 Webhook 签名密钥。不要重新生成密钥冒充恢复。 |
| TLS | 备份 `tls/`，包括 `fullchain.pem`、`privkey.pem`。另备 Certbot 账户、续期配置和 hook；本套件不复制 `/etc/letsencrypt`、Caddy 缓存、DNS、系统防火墙或外部存储。 |
| 清单 | `manifest.json` 含 UTC 时间、模式、`schema_format`、MCMS 镜像、PG 版本、逐表行数、目录和各载荷 SHA-256；全备还记录源 `network_cidrs`。`SHA256SUMS` 还覆盖清单。散列只能检测损坏，不能证明来源。 |
| 凭据预检 | 全备私有文件 `credential-checks.json` 只含同一快照的中继和 Webhook 密文，用于停服前验证。不得公开。`runtime.env` 采用安装器单行赋值，禁止 `${...}` 占位；建议 32 字节密钥用 64 位十六进制或标准 Base64（可省填充），旧密钥用逗号分隔，不留空项。 |

轮换密钥前做一次完整备份。将旧主密钥加入 `MCMS_SECRETS_KEY_PREVIOUS`（多个用逗号分隔），设置新的 64 位十六进制主密钥，按[升级步骤](../deploy/receive-guide.md#已有实例升级)重建。健康检查和中继、Webhook 验收通过后再移除旧值并重建，重新备份。旧批次过期前不要销毁其密钥。禁止把运行环境、含凭据的 JSON、`docker inspect` 全文或 `compose config` 输出放进工单；不要用 `bash -x`。

## 2. 执行与调度

安排低峰维护窗口，暂停发布、证书轮换、配置修改及外部写入，检查磁盘和 inode。完整备份期间 SMTP/IMAP 暂停，直到卷归档、数据库导出及逻辑检查结束；外部发送方一般会重试，不能保证不丢信。脚本给每个服务最多 120 秒停止时间，确认 MCMS 与 Stalwart 均已退出且退出码为 `0` 或 `143`（SIGTERM）才读卷。`1`、`137` 等异常退出会中止备份；查明原因并确认数据一致后再重试。脚本会尝试重启原本运行的服务，操作后核查健康状态。

```bash
set -euo pipefail
umask 077
cd /opt/mcms/current
install -d -m 0700 /opt/mcms/backups
backup=$(deploy/backup-mcms.sh --compose-file deploy/receive.compose.yaml \
  --env-file /opt/mcms/shared/runtime.env --shared-dir /opt/mcms/shared \
  --output-dir /opt/mcms/backups --retention-days 14)
(cd "$backup" && sha256sum -c SHA256SUMS)
curl -fsS http://127.0.0.1:18082/api/v1/status
```

[备份脚本](../deploy/backup-mcms.sh)在目标目录内暂存，成功后原子改名为 `mcms-full-<UTC>-<随机串>`，所有目录 `0700`、文件 `0600`，标准输出只给出路径。不要复制 `.partial-*`。`--postgres-only` 不停服、不复制卷，仍备份运行环境和现有共享配置，适合快速演练，**不能用于 `--apply`**。不同项目可用 `--project-name`；若改共享目录，Compose 绑定路径也必须一致。

两种模式都在导出的同一只读快照内核对统计、UID、序号等行约束及中继和 Webhook 密文。当前格式必须全部通过，才会在 `manifest.json` 记录 `"logical_verified": true` 并发布；失败不发布、不轮转。此标记不代替隔离恢复演练。

默认不删除。指定 `--retention-days` 后，只有当前格式、`logical_verified` 为布尔值 `true` 且重新核对清单、模式、完整文件及目录集合和 `SHA256SUMS` 均通过的备份，才计入**每种模式至少保留最近三份**的下限。旧清单缺标记、标记为 `false`（包括 legacy）、损坏或内容不符的目录会告警并跳过，不自动删除。另行调查并预留扫描时间和磁盘空间。

**升级前检查点**：先不要改旧发布、密钥或数据库。在含本版工具的目录中使用原运行实例的 Compose。当前实例执行第一组；只有确认旧库缺少 `mcms_mailbox_stats`、邮箱 UID 或仍未迁移明文凭据时才用第二组。不要在同一实例上顺序运行两组。

```bash
old=/opt/mcms/current/deploy/receive.compose.yaml
# current
backup=$(deploy/backup-mcms.sh --compose-file "$old")
deploy/restore-mcms.sh --verify-isolated --backup-dir "$backup"

# legacy（替代上面两条）
backup=$(deploy/backup-mcms.sh --allow-legacy --compose-file "$old")
deploy/restore-mcms.sh --allow-legacy --verify-isolated --backup-dir "$backup"
```

`--allow-legacy` 不迁移或清洗旧数据。旧库仍比对全部表及行数、有统计表时核对统计、逐条认证已有密文，但不套用新版行约束。若原来用密钥文件，先安全地把**原值**迁入私有环境配置，不能用新密钥代替。当前格式即使传该参数也不跳过严格检查。恢复旧检查点须同时指定 `--allow-legacy --compose-file "$old"` 和相容旧镜像；升级完成后重新做当前格式的备份和演练。

示例 `/etc/cron.d/mcms-backup`（主机时区，每晚 02:15 全备，每小时第 45 分钟做逻辑备份；按实际耗时错开）。脚本用共享目录锁互斥，冲突会报错退出，需要告警重试。

```cron
SHELL=/bin/bash
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
15 2 * * * root cd /opt/mcms/current && deploy/backup-mcms.sh --retention-days 14
45 0,1,4-23 * * * root cd /opt/mcms/current && deploy/backup-mcms.sh --postgres-only --retention-days 3
```

**本地产物含明文密钥和用户邮件。** 备份盘必须加密。每次成功后由独立任务把已发布目录写入异地加密仓库（如 restic，凭据文件限 root、仓库启用不可变保留），确认上传成功、定期执行 `restic check` 和抽样取回。照 3-2-1 原则另留一份离线副本，恢复凭据与仓库分开。监控退出码、最后成功异地副本年龄、容量、校验结果和停服时间。按此调度，完整恢复点通常相隔一天，失败或异地延迟会拉长间隔；小时级逻辑备份不能缩短完整邮件库的恢复点间隔。恢复耗时以实际取回、导入、验收计时为准。

## 3. 隔离演练

至少每月及每次升级、换钥后，从异地取回一份可信备份，在独立演练主机的私有目录中解密，先核对仓库认证或离线签名。只接受受信任的归档，数据库导入可能执行 SQL。不要在小内存生产机上并行压测或演练。

```bash
cd /opt/mcms/current
backup=/srv/dr/verified-copy  # 替换为含 SHA256SUMS 的目录
deploy/restore-mcms.sh --verify-isolated --backup-dir "$backup"
```

[恢复脚本](../deploy/restore-mcms.sh)先核对完整文件集合、SHA-256、清单、主密钥和必要产物；完整模式还检查两个 tar 的内容类型和路径。失败即退出，不能重算散列掩盖损坏。验证模式不调用生产 Compose，不挂生产卷，不启动 MCMS、Stalwart 或投递任务。它使用独立内部网络和一次性 `mcms-pg-f2`（保留 `127.0.0.1:54335`，通过 `docker exec` 操作）。同名或端口冲突时先查占用，不能删除其他人的实例。`--verify-isolated` 按原始清单核对行数，包括 `mcms_session`，不清会话、不改序列。

当前格式验收要求：`pg_restore` 单事务无错误，所有表名和行数完全相同；按邮箱重算全部八项统计及末次收信时间，双向比对无差异；缺失标识、异常序号、负用量、活动回执缺 UID、旧明文凭据等检查为零。隔离导入和正式切库前均对库内中继密码和 Webhook 密钥逐条做 AES-256-GCM 解密认证，不输出明文。当前五组 schema 共 23 张 MCMS 表。记录批次、执行时间、退出码和 `corrupt rows: 0`，确认容器、匿名卷与临时网络已移除。证书过期或密钥不配对在隔离演练时会告警。演练不验证每封原文或真实邮件投递，还需要整机验收。

自动回归在独立 Linux/WSL 测试机仓库根运行 `sudo python3 deploy/test_backup_restore.py`。需空闲 54335、18082 和上述镜像。非 root 会跳过完整应用测试。测试使用真实 PostgreSQL 17 和临时服务替身验证卷、配置、切库、HTTP 健康检查和清理，不连接真实邮件系统。

## 4. 整机恢复与回退

1. 先完成隔离演练并取得变更授权。优先使用新主机；原地恢复前另做当前状态完整备份，保留旧发布及镜像。确认数据库双份、WAL、归档及解压所需空间。禁止使用 `docker compose down -v` 清场。
2. **先在外部隔离入站流量和外发 SMTP、Webhook**，停止其他写入者和定时任务，确保没有外部数据库会话。恢复会重启服务，积压的队列可能立即重试；检查幂等记录和已投递回执后再开通出站。演练机不得接生产 MX。
3. 从可信发布目录操作，清除会覆盖 `runtime.env` 的同名环境变量。准备相同镜像、Compose、主机目录以及 TLS 域名。旧 `pgdata` 必须能用归档中的密码登录，不匹配时改用空白目标，不能直接改备份文件。不要在备份源目录上覆盖恢复。
4. 暂停 Open API 消费者，汇总每个授权范围已提交的 `nextCursor` 和旧库最后记录的 `sync_seq` 高水位。**新主机无法读取旧库时，务必用 `--min-sync-seq N` 传入已知最大值**，替换下面的示例值；原地恢复也可提供下限。若完全无记录，不能假定旧游标安全，必须从零重放。

```bash
cd /opt/mcms/current
deploy/restore-mcms.sh --backup-dir "$backup" --apply --confirm-destructive --min-sync-seq 12000
curl -fsS http://127.0.0.1:18082/api/v1/status
```

5. 停服前检查 Compose 实际解析的镜像、凭据、项目标签、容器挂载、`pgdata`、`mail_config`、`mail_data` 卷身份和共享路径冲突。发现错配先查项目名及绑定路径，不要强行重标记已有卷。脚本停止 MCMS、Stalwart、Caddy，等待 PG TCP 和密码登录就绪，在 `mcms_restoring_<时间_随机串>` 中导入并核验；切换前失败会尝试删除本次创建的暂存库。
6. 核对原始行数后，`--apply` 在暂存库中清空 `mcms_session`（如存在）。脚本读取停写后的旧库序列和恢复序列，记录 `pre-restore`、`snapshot`、`minimum` 和 `post-restore`。新库无旧序列时旧值按 0 计。只有旧值或指定下限高于快照值时，才将暂存库序列设为三者最大值加 1000。记录输出；只提高后续分配的序号，不重编号已有邮件。
7. 存在 `smtp-pause.json` 时重建只读角色与授权。随后覆盖配置和**清空重建两个卷的内容**，切换数据库名并强制重建服务。`runtime.env` 为 root `0600`，`receive.json`、`directory.json` 为 `65532:65532`、`0400`，TLS 私钥为 `root:2000`、`0640`。旧数据库 `mcms_before_<时间_随机串>` 禁止连接，旧 TLS 目录为 `tls.before-<时间_随机串>`，验收并按保留策略处理后再清理。

数据库改名是事务操作，但两个邮件卷与主机文件**无法整体事务回滚**。失败时保持流量隔离，确认应用和邮件服务已停，按报错阶段查容量、镜像、挂载、数据库连接和权限。勿混用旧数据库与新邮件卷；修复后从完整批次重做。

### 放流前必做检查

- **会话与凭据**：历史 Cookie 不再有效，管理员、成员及邮箱用户都必须重新登录。对照独立审计记录，重新撤销快照之后吊销的 `mcms_api_key`，复核授权范围，重新停用已禁用用户，重做受影响的平台及邮箱密码重置。无法确认的密钥或账号先停用或轮换。脚本不会自动恢复这些变更。
- **消费者**：在受控网络内逐一核对 `afterSeq`（HTTP 参数为 `cursor`）、授权和邮箱 UID。提高序列不等于补回快照之后的邮件。按[游标对账与重放](open-api-guide.md#灾备后的游标对账与重放)从可靠检查点或 `cursor=0` 幂等重放，核查历史缺口，不能直接把 `post-restore` 写成消费进度。
- **业务**：核对域名与暂停策略、管理员及邮箱登录、附件和原文、草稿、回执、正文搜索、证书及续期。只向受控接收端验证中继和 Webhook，按[收件验收](../deploy/receive-guide.md#验收)测试收件，全部通过后再分阶段放流。

### 灾备证书与新主机网段

正式恢复前用 OpenSSL 检查叶证书生效及过期时间、PEM 私钥和公钥配对；异常时停服前退出。若已过期，先通过 DNS-01 等方式重新签发覆盖 Web 和 MX 域名的可信完整链，另核对 SAN、信任链和续期。将新证书与未加密私钥作为普通文件放在独立 root 私有目录（不要用 Certbot 的符号链接，也不要放在目标 `shared/tls` 内）。改用下列命令；只安装验证通过的新文件，不改归档或 `SHA256SUMS`：

```bash
deploy/restore-mcms.sh --backup-dir "$backup" --apply --confirm-destructive --tls-dir /srv/dr/reissued --min-sync-seq 12000
```

Stalwart 目录服务密码的 `allowedIps` 随邮件卷恢复。对比 `manifest.json` 的 `network_cidrs` 和 `docker network inspect -f '{{json .IPAM.Config}}' mcms-receive_default`。新主机可提前在目标 Compose 的 `networks.default.ipam.config` 固定无冲突的原私网子网。若网段改变，脚本会告警；**保持流量隔离**，使用本机 Stalwart 管理入口核对 `directory.json` 对应服务账号，保留原密码和权限，把该密码的 `allowedIps` 改为 `127.0.0.1`、`::1` 及新 Compose 私网 CIDR，移除旧网段，切勿放开公网。`provision-directory.py` 检测不匹配时会拒绝，不会代替这次迁移。

`/api/v1/status` 的 200 只说明服务就绪。正常 receive 配置下脚本还用 `MCMS_MX_HOST` 和恢复的目录凭据经本机 TLS 发起 `x:Domain/query`。若切换后鉴权失败，脚本会停应用服务；先在隔离状态只启动 Stalwart 修正限制，再启动其余服务，勿盲目重新导入覆盖修正。用实际存在的普通邮箱执行以下检查，验证私网限制、目录读取、代理登录和收件箱。最后从 MCMS 管理界面验证受管域和邮箱访问再放流。没有 `MCMS_MX_HOST` 的自定义编排必须自行完成鉴权检查。

```bash
python3 deploy/provision-directory.py --docker-network mcms-receive_default --verify-mailbox inbox
```

### 单机短维护窗口升级与回退

单节点不能保证零停机。窗口前准备 `/opt/mcms/releases/<tag>` 和不可变版本标签的镜像，核对摘要，保留旧发布、镜像及配置。冻结写入，完成第 2 节全备与第 3 节演练。按[收件升级步骤](../deploy/receive-guide.md#已有实例升级)停旧服务；正常 Compose 停机使用 `stop_grace_period: 25s`，其中应用收到 `SIGTERM` 后有 20 秒排空预算。不要强杀。归档、迁移和健康检查另计时间。

在私有 `runtime.env` 中将 `MCMS_IMAGE` 改为所选发布对应的已验证标签。以下命令用软链接原子切换 `current`，不会消除服务重建期间的中断。`up --wait`、状态检查、登录和收发验收通过后才恢复流量。

```bash
set -euo pipefail
release=/opt/mcms/releases/v1.0.1  # 替换为目标版本目录
test -L /opt/mcms/current && test -f "$release/deploy/receive.compose.yaml" || exit 1
dc=(docker compose -p mcms-receive --env-file /opt/mcms/shared/runtime.env)
"${dc[@]}" -f "$release/deploy/receive.compose.yaml" config --quiet
"${dc[@]}" -f /opt/mcms/current/deploy/receive.compose.yaml stop mcms
ln -s "$release" /opt/mcms/current.next
mv -Tf /opt/mcms/current.next /opt/mcms/current
"${dc[@]}" -f /opt/mcms/current/deploy/receive.compose.yaml up -d --wait
curl -fsS http://127.0.0.1:18082/api/v1/status
```

**回退**：验收失败时保持隔离。仅在数据库迁移、配置及密钥格式兼容时，恢复旧 `MCMS_IMAGE`，将 `release` 指向旧目录并重复切换和验收。若不兼容，使用带恢复工具的发布目录指定旧版 `--compose-file`，按上面的完整流程恢复升级前同批数据、配置和镜像。不要在不兼容的新库上启动旧二进制。

## 5. 单机容量与实测

**2 vCPU、1.6 GiB RAM 是整机预算**，系统、PG、Stalwart、MCMS 和代理共同使用。下表是合成 SQL 样本，不是该整机的并发承诺。先小批启用真实邮箱；观察内存压力、OOM、磁盘余量与延迟、同步队列最老等待时间和实际收信到可搜索的 P95，再决定是否扩容或分离存储与数据库。

| 维度 | 判断依据 |
| --- | --- |
| 目录容量 | 本次 50 域、10,000 邮箱，每个邮箱一个 JSON 别名，配额 1 至 5 GiB。支持生成至 100,000 个邮箱不代表已测过该规模。目录汇总及使用率排序仍需处理整个授权集合。配额不是已分配磁盘。 |
| 索引容量 | 100,000 封短文本，平均每箱 10 封。此样本 `pg_total_relation_size('mcms_inbox_message')` 为 125,157,376 字节（含索引），不含 Stalwart 原文、附件、其他表、WAL 或备份。不能据此外推长正文和附件库容量。 |
| 活跃邮箱新鲜度 | 启动或目录对账时，已有邮箱首次登记为 Cold，首次到期时间在冷周期内错开，避免集体进入 Hot。显式创建邮箱会立刻将新邮箱提升到 Hot。默认最近活跃不足 5 分钟为 Hot，间隔 2 秒；之后 30 分钟为 Warm，15 秒；满 35 分钟为 Cold，90 秒加 0 至 10 秒抖动。最多 8 个同步 worker，排队、分页、JMAP 延迟和退避都会拉长实际时间。 |

估算到期需求可用 `Hot/2 + Warm/15 + Cold/95` 次/秒，与 `8 / 单次平均耗时（秒）` 比较并预留余量。仅 10,000 个全冷邮箱就约需 105 次/秒，8 个 worker 平均每次须低于约 76 毫秒才可能跟上；这是算术估算，不是测量。不要把一万条目录记录解释为一万个邮箱都能两秒刷新。

### PostgreSQL 17.12 查询计划

WSL Docker `postgres:17-alpine`（x86_64，`--cpus=2 --memory=1g`，`shared_buffers=128MB`，`work_mem=4MB`）。[基准 SQL](../bench/directory-scale.sql)加载仓库真实目录和收件 schema，由触发器生成 10,000 行统计，补建应用启动时创建的部分索引。生成后 `ANALYZE`，在同一事务单连接顺序执行一次 `EXPLAIN (ANALYZE, BUFFERS)`，最后回滚。[完整原始计划](../bench/directory-scale-plan.txt)含估算、实际行数、循环和缓冲明细。所列时间单位毫秒，缓冲为执行根节点 shared hit，均为缓存命中；不含应用、传输、并发、JMAP 或冷启动，不是 P50/P95。

| 业务查询 | 主要计划 | 规划 ms | 执行 ms | 命中块 |
| --- | --- | ---: | ---: | ---: |
| 1a 超管全局汇总及 50 域分面 | MixedAggregate，51 行 | 0.918 | 39.472 | 436 |
| 1b 使用率降序前 50 | Hash Left Join、Sort、Limit | 0.467 | 12.235 | 438 |
| 2a 域管 `managed=true`，`q=billing` 分面 | GroupAggregate，域内 200 邮箱 | 0.456 | 6.038 | 436 |
| 2b 同条件别名搜索前 50 | Nested Loop Left Join、Sort，67 个匹配 | 0.545 | 4.699 | 472 |
| 3a `ResolveMailbox` 精确地址 | 邮箱及统计主键 Index Scan | 0.369 | 0.133 | 6 |
| 3b 列表 `?address=` 分面 | GroupAggregate，域和总计各 1 行 | 0.340 | 0.197 | 7 |
| 3c 同地址列表页 | Nested Loop Left Join、Sort、Limit，1 行 | 0.253 | 0.119 | 6 |
| 4a `OverviewAggregates` 总计 | Hash Left Join、Aggregate | 0.271 | 32.076 | 435 |
| 4b 24 小时计数和 7 天 UTC 分组 | `mcms_inbox_by_date` Bitmap Index Scan、HashAggregate | 0.423 | 19.848 | 2350 |
| 4c 最近 8 封 | 日期索引、Nested Loop、Incremental Sort | 0.465 | 12.623 | 283 |
| 5 聚合收件箱查“退款” | `mcms_inbox_terms` GIN 命中 990，收件箱及归属过滤后 847，返回 51 | 0.591 | 6.941 | 1672 |
| 6a 单箱精确 `message_id`，定制计划 | `mcms_inbox_by_message_id` 部分索引，1 行 | 0.416 | 0.072 | 7 |
| 6b 同参数，通用计划 | `mcms_inbox_by_mailbox_date` 位图扫描，10 行中过滤出 1 行 | 0.290 | 0.085 | 16 |

排除地址 `directory-svc@domain01.example` 使 JSON 别名过滤在 1a 和 4a 各执行 10,000 次。3a 是单独的解析查询，列表实际需要 3b 和 3c。消息搜索文本按生产字段顺序用换行拼接，汉字单字及相邻双字去重后用 `array_to_tsvector` 建索引。6a、6b 使用同一条 `PREPARE` 语句（`mailbox_id = ANY($1::text[])`，另传排除列表和消息 ID）；通用计划不能依赖已知非空 ID 选中部分索引，单箱邮件量大时应另测。

### 复测命令

只在独立测试机仓库根目录运行，确保端口及容器名空闲。把 `mailboxes` 调至 50 至 100000，按目标负载另调 `messages`；切勿拿生产库跑。

```bash
(
  set -euo pipefail
  export POSTGRES_PASSWORD
  POSTGRES_PASSWORD=$(openssl rand -hex 32)
  id=$(docker create --name mcms-pg-m11 -p 127.0.0.1:54333:5432 --cpus=2 --memory=1g \
    -e POSTGRES_PASSWORD -e POSTGRES_USER=mcms postgres:17-alpine)
  trap 'docker rm -fv "$id" >/dev/null' EXIT
  docker start "$id" >/dev/null
  tar cf - bench/directory-scale.sql internal/{domain,inbox}/schema.sql | docker exec -i "$id" tar xf - -C /tmp
  for i in {1..60}; do docker exec "$id" pg_isready -q -h 127.0.0.1 -U mcms && break; sleep 1; done
  docker exec "$id" psql -X -U mcms -v mailboxes=10000 -v messages=100000 -f /tmp/bench/directory-scale.sql
)
```
