# MCMS（Mail Comprehensive Management System）架构与产品设计文档

> **版本**：v1.0
>
> **日期**：2026-12-09
>
> **定位**：方案 A —— 面向个人 / 团队 / 企业自建的**多域名综合邮件管理平台、统一收发中枢与第三方邮件集成底座**  
> **目标部署环境**为轻量 Linux 单节点。下文以 2 vCPU、1.6 GiB 内存和 40 GB 磁盘为预算示例，可按用量扩展。

---

## 0. 当前交付状态与设计对照（v1.0 已实现）

下表记录 M0–M11 的实际交付。后续章节保留原始选型、预算与路线图，历史阶段目标以本表为准。

| 设计方向 | 当前实现与边界 |
| --- | --- |
| 轻量身份与多邮箱授权 | `internal/auth` 复用 Argon2id 密码校验，在 PostgreSQL 持久化会话和三级角色授权，邮箱授权绑定 UID。TOTP 仍是设计目标。 |
| 全局中文检索 | `internal/inbox` 用相邻汉字二元组（Han bigram）、PostgreSQL 全文索引和 `pg_trgm` 搜索。当前无需 `gse`。 |
| 发信引擎与草稿 | `internal/ops` 按发件域选择通道，先预留投递记录和额度，再执行 SMTP 并记录逐收件人结果。支持中继与 Direct MX、失败收件人重试和 PostgreSQL 版本化草稿自动保存。 |
| 静态凭据保护 | `internal/secretbox` 用 AES-256-GCM 加密中继密码与 Webhook 签名密钥，启动时迁移旧明文或用新主密钥重加密。 |
| 第三方集成 | `internal/integration` 在索引事务中写入 Webhook Outbox，调度器投递、重试，拨号时执行 SSRF 检查。开放 API 共 21 个方法与路径组合，包含随机开箱、发信、提交序增量同步和 NDJSON 导出。[OpenAPI 3.1](openapi-open-v1.yaml) |
| 目录完整性与发现 | 邮箱 UID 隔离同址重建前后的授权、草稿、回执和同步任务。PostgreSQL 按授权范围做筛选、分面、排序与分页，触发器维护 `mcms_mailbox_stats`。`MailboxPicker` 按需搜索和精确回填地址。 |
| 后台同步与通知 | Hot/Warm/Cold 调度器默认最多 8 个同步 worker；JMAP 网络往返不持有数据库锁。用量刷新和规则执行限制并发。SSE 对每个订阅做 O(1) 范围匹配，广播仍需遍历订阅者；慢客户端缓冲溢出后收到 `resync`，须重新拉取状态。 |
| 停机与观测 | 收到 `SIGTERM` 后按 20 秒预算排空，Compose 为 MCMS 留出 25 秒。仅超级管理员可通过 `GET /api/v1/admin/runtime` 查看同步调度、用量刷新、规则、Webhook、数据库与 SSE 运行指标。 |
| Web 工作台 | React 19 SPA 按路由拆包。「相关往来」面板串联收件和发件回执，写信支持最近收件人，附件灯箱仅预览 PNG、JPEG、GIF 和 WebP 等受支持的光栅图。 |
| 恢复能力 | [灾备工具](backup-restore-runbook.md)在同一只读快照中导出并审计 PostgreSQL，完整备份还冷拷贝 Stalwart 双卷及私有配置。支持隔离演练；正式切库前清除会话、核对同步序列，放流前还需人工核对凭据与消费者进度。 |

**单机边界**：2 vCPU、1.6 GiB 是整机预算。10,000 个邮箱、100,000 封短文本的合成查询样本不代表同等活跃并发或端到端延迟保证。同步新鲜度受活跃比例、排队、JMAP 和磁盘影响；完整备份和升级需要维护窗口，单节点不提供高可用切换。

## 1. 背景反思与核心设计原则

### 1.1 从 `mail-suite` 吸取的核心教训

我们复盘了旧项目 `mail-suite` 的代码、设计文档和运行情况，归纳出五个影响研发投入与使用体验的问题。

| 旧设计痛点 | 具体表现 | MCMS 的根治方案 |
| --- | --- | --- |
| **单用户孤岛隔离** | `identity_principals` 强制规定管理员不能绑定邮箱、邮箱账号 1:1 死绑单邮箱；开邮箱体验等同于注册孤立的 QQ 邮箱 | **以管理者全局视角为中心**：建立「平台用户 ↔ 多邮箱」多对多授权模型，管理员一屏看全局、聚合收发、多身份发信 |
| **三源身份分裂 + 过重 IdP** | 在 1.6 GiB 内存小机硬塞 Keycloak（512 MiB 限额、4 分钟冷启动），再用轮询 worker 把 Stalwart 派生密码同步到 Keycloak | **移除 Keycloak**：内置轻量认证（Argon2id + Session Cookie + TOTP 2FA），邮件内核用 Stalwart 原生 `impersonate` 代管访问，彻底解耦密码 |
| **双事实源与 RPC 放大** | 把控制元数据拼串塞进 Stalwart `description`，每次查信串行发 7–8 次 HTTP 请求、无缓存、短时密文游标 | **清晰单一职责边界**：原生复用 Stalwart 能力与 JMAP 批量调用；用 PostgreSQL 构建全局检索与投递索引 |
| **过度防御仪式感压垮业务** | 强拆 4 个子域名（`mail/idp/content/mx1`）、60 秒正文票据、管理员 10 分钟看信审批、域名 5 张表状态机，导致 3 个月仍无法发信 | **安全而务实**：单主域名 + MX 域名即可跑通；HTML 正文用服务端白名单清洗 + 严格 `<iframe sandbox>`；域名 1 步创建即用 |
| **缺乏综合管理与开放集成** | 仅开放 25 端口，无发信/别名/Catch-all/DKIM 管理、无跨邮箱内容检索、无第三方 API 与 Webhook 导入能力 | **综合管理 + 开放集成一等公民**：原生涵盖域名/DKIM/别名/Catch-all/多通道发信/全局搜索/队列运维/远程 API/实时 Webhook |

### 1.2 MCMS 五大设计铁律

1. **全局掌控优先**：管理台天然可见全部域名、全部邮箱、全部别名与全部邮件，无需切号、无需审批；同时支持给普通成员按需授权单个或多个共享邮箱。
2. **极简多域名体验**：新增域名 1 步完成，自动生成 DKIM 密钥、一页式红绿灯展示 DNS 配置并一键体检，不设无意义的阻塞审批流。
3. **跨邮箱毫秒级内容检索**：突破 JMAP 单账号查询限制，通过轻量化全文索引实现按**邮件正文、主题、发件人、收件人、域名、邮箱、时间、附件**全局秒搜。
4. **第三方集成一等公民**：从第一天设计标准 `/open/v1/*` 远程调用 API（远程建号、查信、发信）与「实时 Webhook 推送 + 游标增量同步 + 批量导出」三合一数据导入架构。
5. **按发件域选择出站通道**：工作台和开放 API 共用 Go SMTP 投递引擎。中继可配置每日限额并实测发信，Direct MX 需要主机可向公网 TCP 25 建立连接。

---

## 2. 技术选型深度调研与结论

### 2.1 底层邮件协议内核调研对比

| 维度 | **Stalwart (v0.16 / v1.0)** ✅ | Postfix + Dovecot + Rspamd | Mox (Go) | WildDuck + Haraka (Node.js) | Apache James Distributed |
| --- | --- | --- | --- | --- | --- |
| **架构形态** | Rust 单二进制全能引擎 | 5+ 独立守护进程拼装 | Go 单二进制 | Node 多服务 + MongoDB + Redis | Java 分布式框架 + Cassandra/OS/MQ |
| **空载内存占用** | **~70–150 MiB**（本机实测已验证） | 1.5–4.0 GiB+ | ~60–120 MiB | 800 MiB–1.5 GiB+ | 4 GiB+ |
| **协议完备度** | SMTP / Submission / IMAP / POP3 / **JMAP** / Sieve | SMTP / IMAP / POP3 / Sieve（无原生 JMAP） | SMTP / IMAP / POP3（**无原生 JMAP**） | SMTP / IMAP（无原生 JMAP） | SMTP / IMAP / JMAP |
| **程序化管理接口** | **统一 JMAP 管理 API**（`urn:stalwart:jmap`，支持单次批量操作） | 无统一 API（依赖改配置文件 + `postmap`/`doveadm`） | 自定义 Sherpa RPC（偏单管理员配置文件驱动） | 原生 REST API | WebAdmin REST API |
| **多邮箱代管访问** | 原生支持 **`impersonate`**（`target%admin`），不干扰用户密码 | 支持 Dovecot Master User | 限制较多，发件身份校验极严 | 支持 API 直接访问 | 支持代理访问 |
| **别名 / Catch-all / DKIM** | **全部原生支持**（含自动 DKIM 生成/轮换、掩码邮箱） | 需跨 Postfix/Rspamd/SQL 多处联动维护 | 原生支持（但 Catch-all 与群组别名有冲突限制） | 原生支持 | 需自行编排 |
| **多通道出站路由** | 原生支持 **Outbound Strategy 表达式**（按域动态路由 `local`/`mx`/`relay`） | 支持 `transport_maps` | 支持 Transports/Routes | 需写 Haraka JS 插件 | 支持 Mailet 路由 |
| **队列与事件观测** | 原生 `QueuedMessage` 管理 + **Telemetry Webhooks + HTTP MTA Hooks** | `postqueue` + 日志解析 | 内置队列 + 简单 Webhook | 依赖外部监控 | 依赖 MQ/外部日志 |
| **开源协议与商业边界** | 社区版 AGPL-3.0，无邮箱数限制，单机/自建核心能力全免费 | 宽松开源 | MIT | EUPL / MIT | Apache-2.0 |

**调研结论**：**选定 Stalwart 作为唯一邮件内核**。
- 在 1.6 GiB 内存下，它是唯一同时满足**极低内存、原生 JMAP/IMAP/SMTP/DKIM/反垃圾、统一管理 API、原生出站策略路由、原生 HTTP Webhook/MTA Hook、原生 `impersonate` 代管访问**的现代引擎。
- **关键使用原则（纠偏旧项目）**：
  1. 使用 Stalwart 的 **`impersonate` 权限**（`target@domain%service-admin`）读取与发送任意邮箱邮件，**彻底废除 HMAC 派生用户密码方案**，用户可自由设置/修改自己的 IMAP/SMTP 密码；
  2. 利用 JMAP 单请求多 `methodCalls` 批量能力 + 内存缓存 `session` 与 `accountId`，将每次请求延迟从 7–8 次串行往返压缩到 **1 次 HTTP 调用**；
  3. 不在 Stalwart `description` 里塞控制面元数据，一切以干净的 Stalwart 对象 ID / 规范化域名地址关联。

### 2.2 控制面、前端与数据库选型

| 层级 | 推荐选型 | 理由与工程权衡 |
| --- | --- | --- |
| **后端控制面 & 开放平台** | **Go 1.24+**（单二进制，内嵌前端静态资源） | 编译成单二进制，常驻内存仅 ~25–40 MiB；高并发处理 Webhook/索引/JMAP 代理极其稳定；内置 `embed.FS` 实现前后端一体化极简部署 |
| **HTTP 路由与 OpenAPI** | `chi`（或 `gin`）+ OpenAPI 3.1 规范 | 轻量无侵入，清晰拆分 `/api/v1/*`（Web 后台）与 `/open/v1/*`（第三方开放 API） |
| **数据库** | **PostgreSQL 17 Alpine**（官方原版镜像） | 仅占 ~30–60 MiB 内存；强一致事务、JSONB（存 Webhook 规则/载荷/DNS 快照）、原生 GIN 索引与 `pg_trgm` 扩展，后续扩容平滑 |
| **数据访问层** | `pgx/v5` + `sqlc` + `goose`（内嵌启动可选自动迁移） | 零 ORM 黑盒、编译期 SQL 类型安全、单二进制自动完成 schema 升级 |
| **全局中文/英文全文检索** | **Go 轻量分词（`gse`）→ PG `tsvector` + 内置 `pg_trgm` 双索引** | 见下节专项论证：无需额外跑 Elasticsearch/Meilisearch（省 500 MiB+），无需编译自定义 Postgres `pg_jieba` 镜像，2C2G 小机毫秒级搜中文正文与主题 |
| **前端 SPA** | **React 19 + TypeScript + Vite + TanStack Query + Tailwind CSS + shadcn/ui** | 生态最成熟，组件美观现代；轻松打造高信息密度的「管理控制台 + 聚合 Webmail」双栖工作台 |
| **边缘 TLS / 反向代理** | **Caddy 2**（或轻量 Nginx） | 仅需维护 1 个 Web 域名 + 1 个 MX 域名；可直挂已有 `/etc/letsencrypt` 证书或自动 ACME 续期 |

### 2.3 全局跨邮箱中文检索方案论证（2C2G 小机专项）

因为 Stalwart 的 JMAP `Email/query` 是**单邮箱隔离**的，且短小中英文混合正文在通用分词下容易漏检，要实现用户要求的**“管理平台上全局按邮件正文/主题检索全部邮箱”**，我们在 1.6 GiB RAM 限制下对比了 4 种方案：

| 方案 | 内存开销 | 运维复杂度 | 中文主题/正文召回 | 结论 |
| --- | --- | --- | --- | --- |
| Elasticsearch / Meilisearch | 500 MiB – 2 GiB+ | 高（需独立维护搜索引擎与同步） | 优秀 | ❌ 1.6 GiB 机器不可承受 |
| PGroonga 插件 | 高（内部独立缓存，易触发 OOM） | 中（需非官方 PG 镜像） | 良好 | ❌ 2G 小机风险高 |
| `pg_jieba` 插件 | 低 | 中（需自建编译 PG 镜像，升级麻烦） | 优秀 | ⚠️ 运维镜像有额外负担 |
| **Go 侧 `gse` 轻量分词 + PG 原生 `tsvector('simple')` + 内置 `pg_trgm`** ✅ | **极低（Go 词典 ~15 MiB + PG 原生 GIN）** | **极低（官方原版 `postgres:17-alpine` 零魔改）** | **优秀（语义分词 + 精确子串双保障）** | ✅ **最佳方案** |

**工作原理**：
- 邮件入站/发站进入索引管道时，Go 端使用轻量分词器（`gse` 精简词典，常驻内存约 15 MiB）将 `subject` 与归一化纯文本 `body_text`（截断至前 128 KB）分词为空格分隔的词元串，写入 `mail_index.search_vector`（`tsvector` 类型，使用 `'simple'` 配置建 GIN 索引）；
- 同时对 `subject`、`from_addr`、`to_addrs` 建 PG 原生自带的 `pg_trgm` GIN 索引，支持任意邮箱片段、订单号、验证码、短词模糊子串命中；
- 查询时同时走 `tsvector @@ plainto_tsquery('simple', tokenized_q)`（带权重排序：主题权重 A > 附件名/发件人 B > 正文 C）+ 短词/地址 `ILIKE` trigram 兜底，单表十万级邮件跨全库检索延迟 **< 30 ms**。

---

## 3. 系统总体架构与核心数据流

### 3.1 极简 3+1 容器部署拓扑

```mermaid
flowchart TB
    subgraph Public["公网入口（开放端口：25 / 80 / 443 / 465 / 587 / 993）"]
        Browser["管理员 / 成员浏览器"]
        MailClient["桌面/手机客户端<br/>IMAP(993) / SMTP(465,587) / JMAP(443)"]
        ExtSMTP["外部发信/收信 MX (TCP 25)"]
        ThirdParty["第三方业务系统<br/>(REST API 调用 / Webhook 接收)"]
    end

    subgraph Host["单节点主机（Docker 内网隔离）"]
        Proxy["Caddy / Nginx 边缘代理<br/>HTTPS(443) / HTTP(80)"]

        subgraph MCMS["MCMS 单体服务 (Go + 内嵌 React SPA)"]
            WebUI["Web 工作台 & 管理后台 (/api/v1)"]
            OpenAPI["第三方开放平台 (/open/v1)"]
            CoreBridge["Stalwart JMAP/Impersonate 适配层"]
            Indexer["邮件索引管道 (gse分词 + 定时对账)"]
            HookBus["Webhook 分发与重试引擎"]
        end

        Stalwart["Stalwart 邮件内核<br/>SMTP / Submission / IMAP / JMAP<br/>DKIM / 反垃圾 / 队列 / 出站路由"]
        PG[("PostgreSQL 17<br/>控制元数据 / 全局检索索引<br/>投递日志 / Webhook 队列")]
    end

    subgraph Outbound["多通道出站目标"]
        DirectMX["直连目标 MX (25)"]
        RelayAPI["第三方 SMTP Relay<br/>(SES / Resend / 阿里云推送)"]
        RelayB["自建海外中继机 B (465/587)"]
    end

    Browser -->|HTTPS| Proxy
    ThirdParty -->|HTTPS + API Key| Proxy
    MailClient -->|JMAP HTTPS| Proxy
    MailClient -->|IMAP 993 / SMTP 465,587| Stalwart
    ExtSMTP -->|SMTP 25| Stalwart

    Proxy --> WebUI
    Proxy --> OpenAPI
    Proxy -->|/jmap| Stalwart

    WebUI --> CoreBridge
    OpenAPI --> CoreBridge
    WebUI --> PG
    OpenAPI --> PG

    CoreBridge <-->|内部 HTTPS JMAP + Impersonate| Stalwart
    Stalwart -->|MTA Hook / Telemetry Webhook| Indexer
    Indexer --> PG
    Indexer --> HookBus
    HookBus -->|HTTPS POST + HMAC-SHA256| ThirdParty

    Stalwart -->|策略路由| DirectMX
    Stalwart -->|策略路由| RelayAPI
    Stalwart -->|策略路由| RelayB
```

### 3.2 清晰的单一事实源（Source of Truth）边界

绝不重复旧项目“双边存储互相打架”的覆辙，每类数据只认一个权威源：

| 数据类别 | 唯一权威源 | 同步 / 访问机制 |
| --- | --- | --- |
| 原始邮件 MIME / 附件 Blob / 文件夹 / 已读星标 Flags | **Stalwart** | MCMS 通过 `impersonate` JMAP 实时读取/操作，不重复存储大附件与原始 EML |
| SMTP 实时队列 / DKIM 私钥签名 / 入站反垃圾评分 | **Stalwart** | MCMS 通过 `urn:stalwart:jmap` 管理接口直接查询与操控 |
| 域名、邮箱、别名、Catch-all、出站路由 | **MCMS 为唯一配置入口 → 同步直写 Stalwart** | MCMS 写操作先同步提交 Stalwart API，成功后落库记录目录；并提供一键“从内核对账/同步”按钮兜底，取消 8 状态异步大状态机 |
| 平台登录用户、多邮箱授权关系（RBAC）、Session、API Key | **PostgreSQL (MCMS)** | 完全由 MCMS 自主掌控，与邮箱 IMAP/SMTP 密码解耦 |
| 全局跨邮箱搜索索引（`mail_index`） | **PostgreSQL (MCMS)** | 准实时派生索引：由 Stalwart Hook 触发即时入库 + 后台轻量 JMAP `Email/changes` 游标补偿，保证最终一致 |
| 投递事件日志、Webhook 订阅与推送历史 | **PostgreSQL (MCMS)** | 由 Stalwart Telemetry Webhook 写入 + MCMS 内部 Worker 负责退避重试 |

### 3.3 三大核心链路时序

#### 链路 A：入站收信 → 全局索引 → 第三方实时导入（Webhook）

```mermaid
sequenceDiagram
    participant Ext as 外部发件服务器
    participant ST as Stalwart 邮件内核
    participant MCMS as MCMS 索引与事件引擎
    participant PG as PostgreSQL
    participant TP as 第三方业务系统

    Ext->>ST: SMTP DATA 投递邮件
    ST->>ST: SPF/DKIM/DMARC 校验 + 反垃圾 + 落盘邮箱
    ST->>MCMS: 内部 Webhook / Hook 通知 (message.ingested / account)
    MCMS->>ST: JMAP Impersonate 拉取邮件头、纯文本、附件元数据
    MCMS->>MCMS: Go gse 中英文分词 + 摘要提取
    MCMS->>PG: UPSERT mail_index (tsvector + pg_trgm)
    MCMS->>PG: 匹配 webhook_subscriptions 过滤规则并写入待发任务
    MCMS->>TP: HTTP POST JSON (X-MCMS-Signature HMAC-SHA256)
    alt 第三方返回 2xx
        MCMS->>PG: 标记 delivery = succeeded
    else 超时或非 2xx
        MCMS->>PG: 指数退避重试 (10s -> 1m -> 5m -> 30m -> 2h)
    end
```

#### 链路 B：管理员统一发信 / 第三方 API 发信 → 多通道出站路由

```mermaid
sequenceDiagram
    participant Caller as 管理员 Webmail / 第三方 API
    participant MCMS as MCMS 后端
    participant ST as Stalwart 邮件内核
    participant Route as 出站路由引擎 (MX / Relay / B机)
    participant PG as PostgreSQL

    Caller->>MCMS: 发送邮件 (from_identity, to, subject, body, attachments)
    MCMS->>MCMS: 校验调用者对该发件邮箱/别名的发信权限
    MCMS->>ST: JMAP Impersonate 上传附件 + Email/set + EmailSubmission/set
    ST->>Route: 按发件域 / 收件域匹配 Outbound Strategy
    Route-->>ST: 投递结果 (Delivered / Deferred / Bounced + SMTP Code)
    ST->>MCMS: Telemetry Webhook (delivery.delivered / failed / deferred)
    MCMS->>PG: 更新 delivery_logs 状态 & 写入已发送 mail_index
    MCMS-->>Caller: 实时状态查询 / 可选触发 delivery.* Webhook
```

#### 链路 C：第三方远程 API 创建邮箱账号

```mermaid
sequenceDiagram
    participant TP as 第三方业务系统
    participant MCMS as MCMS Open API (/open/v1)
    participant ST as Stalwart 邮件内核
    participant PG as PostgreSQL

    TP->>MCMS: POST /open/v1/mailboxes (Bearer API Key + Idempotency-Key)
    MCMS->>MCMS: 校验 API Key Scope (mailboxes:write) & 允许域名范围
    MCMS->>PG: 检查 Idempotency-Key（重放则直接返回历史结果）
    MCMS->>ST: JMAP x:Account/set 创建邮箱账号（设置密码/配额/别名）
    ST-->>MCMS: 返回 Stalwart Account ID
    MCMS->>PG: 写入 mailboxes 目录记录 + 审计日志
    MCMS-->>TP: 201 Created (mailbox_id, address, imap/smtp 连接参数, 初始密码)
```

---

## 4. 核心功能模块详细设计

### 4.1 极简多域名管理与绑定

彻底告别旧项目“域名绑定请求 + 所有权挑战 + 变更请求 + 接管 + 墓碑” 5 张表折腾流程，把域名接入压缩到 **30 秒完成**：

1. **一步添加域名**：
   - 输入域名（如 `example.com`），可选配置「默认发信通道」「Catch-all 目标邮箱」「默认单邮箱配额」；
   - 点击确定 → MCMS 立即在 Stalwart 创建 Domain 并**自动生成 DKIM 密钥（默认 Ed25519 + RSA-2048 双签或 RSA-2048 最大兼容）**；
   - **立即可用，不阻塞开邮箱**（自建系统你是域名所有者，无需强制卡死在 TXT 挑战验证才能建邮箱）。
2. **一页式 DNS 体检面板（红绿灯可视化）**：
   - 自动给出该域名所需全部 DNS 记录（一键复制表格）：
     - `MX` → `10 mx1.example.org.`
     - `TXT (SPF)` → 自动根据所选出站通道动态拼装（如选中阿里云/Resend Relay 自动包含对应 `include:`）
     - `TXT (DKIM)` → 直接展示刚生成的公钥记录名与值
     - `TXT (DMARC)` → 推荐起步策略 `v=DMARC1; p=quarantine; rua=mailto:dmarc@...`
   - **一键实时检测**：并发解析公共 DNS，逐项标绿/标黄/标红，并明确提示具体差异值（可选接入阿里云 DNS / Cloudflare Token 实现一键自动下发 DNS 记录）。
3. **域名级快速开关**：
   - 一键启用/暂停收信、一键配置 **Catch-all 泛收件**（`* @domain` 全部归集到指定邮箱）、一键轮换 DKIM 密钥、一键切换该域名的出站发信通道。

### 4.2 全局用户、邮箱与别名管理（打破“单账号孤岛”）

1. **清晰的二层实体模型**：
   - **Platform User（平台账号）**：用于登录 MCMS Web 界面，支持角色：`super_admin`（全局超级管理员）、`domain_admin`（指定域名管理员）、`member`（普通成员）。
   - **Mailbox（邮箱实体）**：隶属于某个域名，拥有独立存储配额、独立 IMAP/SMTP 客户端密码、启用状态。
   - **多对多授权（`user_mailbox_grants`）**：
     - `super_admin` **天然拥有全部域名、全部邮箱的读取、发信与管理权限**，一屏总览全站所有配置邮箱（状态、已用容量、收发数、所属域名、最近收信时间、绑定成员、客户端密码重置入口）；
     - 可把多个邮箱（例如 `support@example.org` + `ops@example.net`）授权给同一个团队成员，也可把一个共享邮箱同时授权给多个成员协作处理。
2. **丰富的地址与路由能力**：
   - **无限虚拟别名（Aliases）**：支持 `1 对 1`（如 `sales@example.org → admin@example.org`）和 `1 对多`（群发组如 `team@example.org → [u1@, u2@]`）；
   - **掩码邮箱（Masked Alias）**：一键为注册外部网站生成随机/语义别名（如 `github-8x2@example.org → 主邮箱`），一旦泄露收垃圾邮件，一键开关停用，主邮箱零污染；
   - **Catch-all 泛收件**：域名未显式创建的任意地址均可落入指定收件箱，且在 Webmail 中保留原始 `Delivered-To`，回复时自动以该地址发出；
   - **转发与自动回复**：支持按邮箱配置外部转发规则、假期自动回复、可视化 Sieve 过滤规则（按发件人/主题自动归类文件夹或打标签）。
3. **标准客户端无缝接入**：
   - 每个邮箱详情页内置「客户端配置卡片」，清晰列出 **IMAP (993 SSL/TLS)**、**SMTP (465 SSL / 587 STARTTLS)**、**JMAP (443)** 服务器地址与端口，支持独立生成/重置**应用专用密码（App Password）**，完全不影响 MCMS Web 登录。

### 4.3 统一收发工作台 & 全局跨邮箱全文检索

1. **三栏式双栖界面（左栏全局导航，管理与收发一键切换）**：
   - **收发视图**：
     - 顶部/左侧可瞬间切换范围：**「🌐 全部邮箱聚合」 / 「按域名查看」 / 「单个邮箱」**；
     - 邮件列表清晰展示「归属邮箱徽标（如 `support@example.org`）」「发件人」「主题」「正文摘要」「附件标记」「时间」「入站验签状态（SPF/DKIM 绿标）」。
   - **全局检索栏（核心亮点）**：
     - 输入任意中英文关键词，**跨全部域名与全部邮箱**同时匹配**主题、正文内容、发件人、收件人、附件文件名**；
     - 支持高级筛选组合：`域名` + `邮箱` + `收/发方向` + `发件人` + `收件人` + `时间区间` + `仅含附件` + `未读/星标`；
     - 命中结果高亮关键词上下文片段，点击直接打开完整邮件详情。
   - **多身份写信与回复（Send As / Reply As）**：
     - 点击「写信」时，发件人下拉框直接列出你有权使用的**所有邮箱 + 别名**（支持输入搜索）；
     - 点击「回复 / 全部回复」时，自动以该封邮件的**原始收件地址**（含别名或 Catch-all 命中地址）作为默认发件身份；
     - 支持富文本/纯文本切换、草稿自动保存、多附件上传、定时/立即发送。
   - **安全邮件阅读**：
     - 服务端通过 `bluemonday` 白名单严格清洗 HTML（剔除 `<script>`、事件属性、表单、`javascript:` 链接）；
     - 前端采用 `<iframe sandbox="" referrerpolicy="no-referrer" srcdoc="...">` 零权限隔离渲染，默认拦截外部追踪像素图片（提供「显示远程图片」按钮）；
     - 支持附件安全下载（`Content-Disposition: attachment` + `X-Content-Type-Options: nosniff`）与原始 EML 源码查看/下载。

### 4.4 多通道出站发信路由（Direct MX + SMTP Relay）

初版蓝图拟将发件邮箱、发件域和收件域规则映射到 Stalwart 的 `MtaOutboundStrategy`。当前由 Go `internal/ops` 解析发件域的路由或选用默认通道，支持 Direct MX 和外部或自建 SMTP 中继。管理员可在工作台指定中继，在通道卡片上测试连接或实际发信。Webmail 和开放 API 均可查询已发送回执。

### 4.5 投递可观测性、队列管控与安全运维

- **邮件队列面板**：实时读取 Stalwart `QueuedMessage`，查看积压邮件的发件人、收件人、所走通道、已重试次数、下次重试时间及上次 SMTP 错误码；支持一键**立即重试**或**删除**。
- **收发投递日志（Delivery Logs）**：汇总每封邮件的入站/出站轨迹（`accepted` / `delivered` / `deferred` / `bounced` / `rejected`），支持按发件人、收件人、状态、Message-ID 筛选，快速排查“为什么对方没收到/退信原因是什么”。
- **基础安全策略**：单邮箱/单域每小时发信限流（防凭据泄露被刷爆中继额度）、入站发件人/IP 黑白名单、系统健康监控（CPU/内存/磁盘水位预警 + TLS 证书剩余有效期提醒）。

---

## 5. 第三方开放平台与数据导入架构（核心专题）

为满足**“做好第三方调用架构，可以把邮件信息导入到第三方，或远程调用方法创建账号”**的核心诉求，MCMS 将开放能力设计为独立的 `/open/v1/*` 契约层，与 Web 后台解耦并保持长期向后兼容。

### 5.1 认证、鉴权与安全边界

- **API Key 格式**：`mcms_live_<32字节随机Base62>`，仅在创建时展示一次明文，PostgreSQL 仅存储 `key_prefix`（用于识别）与 `SHA-256` 哈希。
- **请求方式**：`Authorization: Bearer mcms_live_...`
- **细粒度权限 Scope**：
  - `domains:read` / `domains:write`
  - `mailboxes:read` / `mailboxes:write`（远程创建/修改/停用/删除邮箱与别名）
  - `messages:read`（检索、读取正文、下载附件/EML、增量同步）
  - `messages:send`（远程调用发信与查询投递状态）
  - `webhooks:manage`（管理 Webhook 订阅）
- **资源限定（可选）**：每个 API Key 可绑定 `allowed_domains`（如只允许操作 `example.org` 域名下的账号与邮件），实现最小权限安全隔离。
- **幂等与限流**：所有写接口（建账号、建别名、发邮件）支持标准 `Idempotency-Key` 请求头（24 小时防重放）；支持按 Key 配置 QPS 限流，所有调用记入 `api_audit_logs`。

### 5.2 远程调用 REST API 契约清单（`/open/v1`）

| 类别 | 方法与路径 | 用途说明 |
| --- | --- | --- |
| **域名** | `GET /open/v1/domains` | 列出全部可管理域名及 DNS/DKIM 状态 |
| | `POST /open/v1/domains` | 远程新增域名并自动生成 DKIM 记录 |
| | `GET /open/v1/domains/{id}/dns` | 获取域名 DNS 推荐记录与实时检测结果 |
| **远程账号管理** | `GET /open/v1/mailboxes` | 列出全部邮箱账号（支持按域名、状态、关键词筛选） |
| | `POST /open/v1/mailboxes` | **远程创建邮箱账号**（支持指定或自动生成密码、配额、显示名，返回客户端连接参数） |
| | `PATCH /open/v1/mailboxes/{id}` | 远程启用/停用、修改配额、重置密码 |
| | `DELETE /open/v1/mailboxes/{id}` | 远程删除邮箱账号 |
| | `POST /open/v1/aliases` / `DELETE /open/v1/aliases/{id}` | 远程创建/删除别名或掩码邮箱 |
| **全局检索与读取** | `GET /open/v1/messages` | **全局跨邮箱检索**：支持 `q`（全文搜主题+正文）、`subject`、`from`、`to`、`domain`、`mailbox`、`direction`、`has_attachment`、`since`/`until`、分页 |
| | `GET /open/v1/messages/{id}` | 获取单封邮件完整结构化详情（头信息、纯文本、安全 HTML、附件列表、SPF/DKIM 结果） |
| | `GET /open/v1/messages/{id}/raw` | 流式下载原始 `.eml` 邮件源码 |
| | `GET /open/v1/messages/{id}/attachments/{att_id}` | 流式下载指定附件 |
| **远程发信** | `POST /open/v1/messages/send` | 远程代发邮件（支持文本/HTML/附件/指定发件身份与通道，返回 `delivery_id`） |
| | `GET /open/v1/deliveries/{id}` | 查询该封邮件实时投递状态与 SMTP 回执 |
| **第三方增量导入** | `GET /open/v1/sync/messages?cursor={seq}&limit=100` | **基于单调递增序号的增量拉取接口**，供第三方定时同步全部或指定域/邮箱邮件，保证不漏不重 |
| | `POST /open/v1/exports` / `GET /open/v1/exports/{id}` | 发起异步批量导出（`jsonl` / `eml_zip` / `mbox`），获取下载链接 |

> **示例：第三方远程创建邮箱请求**
> ```http
> POST /open/v1/mailboxes
> Authorization: Bearer <API_KEY>
> Idempotency-Key: create-mailbox-alice-001
> Content-Type: application/json
>
> {
>   "domain": "example.org",
>   "local_part": "alice",
>   "display_name": "Alice",
>   "quota_mb": 2048,
>   "auto_generate_password": true
> }
> ```

### 5.3 邮件信息导入第三方的三种模式（覆盖所有集成场景）

| 模式 | 适用场景 | 机制保障 |
| --- | --- | --- |
| **1. 实时 Push（Webhook 事件总线）** | 验证码自动提取、工单系统实时建单、飞书/钉钉/Telegram 通知、AI Agent 实时处理邮件 | 支持按「域名 / 邮箱 / 别名 / 发件人 / 主题正则 / 收发方向」配置过滤条件；`HMAC-SHA256` 验签；失败自动指数退避重试；后台保留完整请求/响应日志并支持一键重放 |
| **2. 增量 Pull（游标同步 API）** | 第三方在内网无法被公网 Webhook 回调，或 CRM/BI/归档系统定时同步 | 每条索引邮件分配严格单调递增的 `sync_seq` (`BIGSERIAL`)，第三方只需持久化上次 `next_cursor`，断网恢复后无缝续传，零丢单 |
| **3. 批量 Export（离线导入）** | 数据迁移、合规归档、离线分析/训练语料导入 | 按域名/邮箱/检索条件生成标准 `JSONL`（含结构化正文）或 `EML ZIP` / `MBOX` 文件 |

> **Webhook 推送载荷示例（`message.received`）**：
> ```json
> {
>   "event": "message.received",
>   "delivery_id": "whd_01JF...",
>   "occurred_at": "2026-12-09T08:30:12Z",
>   "data": {
>     "message_id": "msg_01JF...",
>     "sync_seq": 10482,
>     "rfc_message_id": "<msg-10482@sender.example.net>",
>     "domain": "example.org",
>     "mailbox": "support@example.org",
>     "delivered_to": "vip-support@example.org",
>     "from": { "name": "张三", "address": "zhangsan@example.com" },
>     "to": [{ "name": "", "address": "vip-support@example.org" }],
>     "subject": "订单 #8821 发票申请",
>     "text_body": "你好，请帮忙开具发票...",
>     "snippet": "你好，请帮忙开具发票...",
>     "has_attachments": true,
>     "attachments": [
>       { "id": "att_1", "filename": "invoice.pdf", "content_type": "application/pdf", "size": 45210 }
>     ],
>     "auth_verdict": { "spf": "pass", "dkim": "pass", "dmarc": "pass" },
>     "received_at": "2026-12-09T08:30:10Z"
>   }
> }
> ```
> *注：可在订阅配置中按需勾选「仅推元数据」「包含纯文本正文（默认上限 64 KB）」「包含清洗后 HTML」，避免大邮件拖慢第三方接口；附件始终按需通过 `GET /open/v1/messages/{id}/attachments/{att_id}` 拉取。*

---

## 6. 数据库精简 Schema 设计（12 张核心表）

相较于旧项目 21 张过度拆分的表，MCMS 仅需 **12 张高内聚表**即可覆盖全部综合管理、全文检索与开放集成能力：

| 序号 | 表名 | 职责说明 | 关键字段与索引 |
| --- | --- | --- | --- |
| 1 | `users` | 平台登录账号（超管 / 域管理员 / 普通成员） | `id`, `username`, `email`, `password_hash(argon2id)`, `role`, `totp_secret_enc`, `status` |
| 2 | `sessions` | 平台 Web 登录会话 | `id`, `user_id`, `token_hash(sha256)`, `expires_at`, `ip`, `user_agent` |
| 3 | `domains` | 托管邮件域名 | `id`, `name(UNIQUE)`, `stalwart_id`, `status`, `catch_all_mailbox_id`, `outbound_channel_id`, `dkim_selector`, `dkim_public_key`, `dns_snapshot(jsonb)` |
| 4 | `mailboxes` | 全部邮箱账号目录 | `id`, `domain_id`, `local_part`, `address(UNIQUE)`, `stalwart_id`, `display_name`, `quota_bytes`, `used_bytes`, `status`, `last_synced_state` |
| 5 | `aliases` | 虚拟别名 / 掩码邮箱 / 转发组 | `id`, `domain_id`, `source_address(UNIQUE)`, `targets(text[])`, `kind(alias\|masked\|group)`, `enabled`, `note` |
| 6 | `user_mailbox_grants` | 平台用户 ↔ 邮箱多对多授权 | `(user_id, mailbox_id)` PK, `can_read`, `can_send`, `can_manage`（超管绕过默认全权） |
| 7 | `outbound_channels` | 多通道发信配置（Direct MX / Relay `[Beta]` / B 机 `[Beta]`） | `id`, `name`, `type`, `host`, `port`, `tls_mode`, `username`, `secret_enc(aes-gcm)`, `is_default`, `stalwart_route_id`, `status` |
| 8 | `outbound_rules` | 细粒度发信路由规则 `[Beta]` | `id`, `priority`, `match_sender_domain`, `match_sender_addr`, `match_rcpt_domain`, `channel_id`, `enabled` |
| 9 | `mail_index` | **全局跨邮箱检索与增量同步索引** | `id`, **`sync_seq(BIGSERIAL UNIQUE)`**, `domain_id`, `mailbox_id`, `stalwart_email_id`, `direction(in\|out)`, `folder_role`, `rfc_message_id`, `from_addr`, `to_addrs(text[])`, `subject`, `snippet`, `body_text`, `attachment_names(text[])`, `has_attachments`, `is_unread`, `is_starred`, `auth_verdict(jsonb)`, `received_at`, **`search_vector(tsvector)`**。<br/>索引：`GIN(search_vector)`、`GIN(subject gin_trgm_ops)`、`GIN(from_addr gin_trgm_ops)`、`BTREE(mailbox_id, received_at DESC)`、`BTREE(sync_seq)` |
| 10 | `delivery_logs` | 收发投递追踪日志 | `id`, `direction`, `mailbox_id`, `envelope_from`, `recipient`, `channel_id`, `status`, `smtp_code`, `detail`, `occurred_at` |
| 11 | `api_keys` | 第三方开放 API 凭据 | `id`, `name`, `key_prefix`, `key_hash(UNIQUE)`, `scopes(text[])`, `allowed_domains(text[])`, `rate_limit_rpm`, `last_used_at`, `expires_at`, `enabled` |
| 12 | `webhook_subscriptions` & `webhook_deliveries` | 第三方邮件导入订阅与推送重试日志 | 订阅：`id`, `name`, `target_url`, `secret_enc`, `events(text[])`, `filter_rules(jsonb)`, `include_body`, `enabled`<br/>投递：`id`, `subscription_id`, `event_type`, `payload(jsonb)`, `status`, `attempts`, `next_retry_at`, `last_http_status`, `last_response_body` |

*(注：外加一张轻量 `idempotency_keys` 或 `audit_logs` 记录关键运维与远程 API 操作即可，整库结构清晰克制、易读易维护。)*

---

## 7. 项目代码组织结构

保持**单一清晰 Monorepo**，彻底消除多二进制与冗余抽象层：

```text
MCMS/
├── cmd/
│   └── mcms/                  # 唯一后端入口（集成 API + Web SPA + 索引/Webhook 后台协程 + 自动迁移）
├── internal/
│   ├── config/                # 环境变量与密钥加载
│   ├── db/                    # pgxpool、goose 内嵌迁移、sqlc 生成代码与 SQL 查询
│   ├── auth/                  # Argon2id 密码、Session、TOTP 2FA、RBAC & 多邮箱授权
│   ├── stalwart/              # 干净轻量的 Stalwart JMAP Management + Impersonate Mail Client
│   ├── domain/                # 极简域名管理、DKIM 管理、DNS 实时检测
│   ├── mailbox/               # 邮箱、别名、掩码邮箱、Catch-all、客户端密码管理
│   ├── mail/                  # 聚合收件箱、多身份发信、HTML 安全清洗、全文分词与全局检索
│   ├── routing/               # 多通道出站配置与 Stalwart Outbound Strategy 同步
│   ├── ops/                   # 队列查询/重试、投递日志、系统健康与证书巡检
│   ├── integration/           # 第三方开放平台：API Key、/open/v1 处理器、Webhook 引擎、增量同步与导出
│   └── httpserver/            # 统一路由装配、中间件、内嵌前端 SPA 服务
├── web/                       # React 19 + TypeScript + Vite + Tailwind + shadcn/ui
│   └── src/
│       ├── api/               # 类型安全的 API Client
│       ├── pages/
│       │   ├── mail/          # 统一聚合收发工作台（含全局搜索 & 多身份写信）
│       │   ├── domains/       # 多域名管理与一页式 DNS/DKIM 体检
│       │   ├── mailboxes/     # 全部邮箱/别名/Catch-all/共享授权总览
│       │   ├── routing/       # 多通道出站路由与测试发信
│       │   ├── ops/           # 实时队列、投递追踪日志、反垃圾策略
│       │   └── integrations/  # API Keys、Webhook 订阅与推送日志、API 文档调试
├── deploy/
│   ├── compose.yaml           # 极简 3+1 容器编排（postgres + stalwart + mcms + caddy）
│   ├── Caddyfile              # 自动或复用既有 TLS 证书的边缘代理配置
│   └── stalwart/              # Stalwart 初始化配置模板
├── docs/
│   ├── architecture-design.md # 本文档
│   └── openapi-open-v1.yaml   # 第三方开放 API 规范
└── .gitignore                  # 排除部署凭据、本地配置与生成文件
```

---

## 8. 单节点资源预算与旧部署迁移

### 8.1 内存与磁盘对比（2 vCPU / 1.6 GiB RAM / 40 GB Disk）

| 组件 | 旧 `mail-suite`（实际/上限） | 新 **MCMS**（预计常驻 / 上限） |
| --- | --- | --- |
| Keycloak | 174–259 MiB（峰值触顶 512 MiB） | **已彻底移除（0 MiB）** |
| Stalwart | 72–216 MiB / 320 MiB | ~80–150 MiB / 320 MiB |
| PostgreSQL 17 | 25–60 MiB / 384 MiB | ~40–80 MiB / 256 MiB |
| 控制面 + Worker + Web | API + Worker + Nginx 3 容器（~50 MiB / 352 MiB） | **MCMS 单容器**（含分词与内嵌 SPA）~40–70 MiB / 256 MiB |
| Caddy 边缘代理 | — | ~15–25 MiB / 64 MiB |
| **合计常驻内存** | **~350–550 MiB + 1.0 GiB Swap** | **~180–320 MiB（整机富余 > 1.2 GiB，零 Swap 抖动）** |
| **磁盘占用** | **37 GB / 40 GB（97% 危急）** | **清理后约 5–6 GB / 40 GB（~15% 健康水位）** |

### 8.2 旧部署迁移与下线

迁移旧版 `mail-suite` 时，先备份邮件、数据库和配置，并验证可从备份恢复。

1. **回收旧部署的磁盘空间**
   - 核对 Compose 项目、容器和数据卷的归属，确认切换成功后停止旧服务。
   - 按项目移除已停用的镜像和构建缓存。
   - 按保留策略归档历史发布包，确认旧邮件已迁移后再回收对应存储。
   - 验证新证书的自动续期，再移除旧项目专用的续期任务和部署脚本。
2. **端口与新环境准备**：
   - 按部署开放 SMTP（25）、HTTPS（443）和所需的 Submission / IMAP 端口。使用 HTTP 验证证书时还需开放 80 端口。

---

## 9. 原始分阶段研发与交付路线图（先完成除真实外发外全部核心能力）

采用“**先闭环管理、收件、全局检索与第三方集成，再集中验收真实外发**”的务实顺序，避免被当前机器 25 端口出站限制拖慢节奏：

| 阶段 | 核心交付目标 | 验收里程碑 |
| --- | --- | --- |
| **Phase 0：服务器清理与工程骨架** | 迁移旧 `mail-suite`，回收磁盘空间。在项目根目录初始化 Go + React + Compose 脚手架、Stalwart + PG 编排与 TLS 配置 | `docker compose up` 后 Stalwart、PG 和 MCMS 健康运行，资源占用符合单节点预算 |
| **Phase 1：身份认证、极简多域名与全用户/邮箱管理** | 内置认证（Argon2id + Session + TOTP）与多对多 RBAC；1 步添加域名 + 自动 DKIM + 一页式 DNS 红绿灯体检；管理台一屏查看全部配置域名/邮箱/别名/掩码邮箱/Catch-all；客户端密码重置与 IMAP/JMAP 配置向导 | 1 分钟内绑定新域名、建好邮箱和别名，管理台全局一览所有账号，原生客户端成功接入 |
| **Phase 2：统一聚合收件台与全局跨邮箱内容/主题检索** | Stalwart `impersonate` JMAP 接入；Go `gse` 分词 + PG `tsvector`/`pg_trgm` 实时索引管道；真实外部 SMTP 来信落盘即索引；管理台全部邮箱聚合视图 + **按中文正文/主题/发件人/域名/附件秒搜全库** + 安全 HTML 渲染 + 附件/EML 导出 + 邮件整理（已读/星标/移动/删除） | 外部真实来信秒级进入聚合收件箱，跨多域名多邮箱按正文/主题关键词毫秒级精准检索与阅读 |
| **Phase 3：第三方开放平台与邮件数据导入架构** | Scoped API Key 管理与审计；完整 `/open/v1/*` 远程调用 API（**远程创建/管理邮箱与别名、全局搜信/读信/下附件/原 EML**）；**邮件导入第三方三合一**：实时 Webhook 推送（过滤规则/HMAC-SHA256 签名/退避重试/日志与手工重放）+ 游标增量拉取 API（`sync_seq`）+ 批量导出（JSONL/EML/MBOX）；OpenAPI 3.1 规范 | 第三方脚本调用一次 HTTP 接口即可远程建号；新邮件到达后自动推送结构化 JSON 到第三方系统，支持断点续传增量拉取 |
| **Phase 4：真实发信闭环（25 端口直连）与多通道中继 `[Beta]`** | 多身份写信/回复/草稿/附件发信、`/open/v1/messages/send` 远程发信、投递追踪日志与实时队列操控；在具备 25 端口出站的服务器上完成 **Direct MX 真实外发与退信验收**；开放 **多通道 SMTP Relay 路由 `[Beta]`** 与反垃圾/Sieve/自动回复/定时备份等运维能力 | 多身份写信与第三方 API 真实外发稳定送达外部主流邮箱，队列与退信轨迹清晰可查 |

---

## 10. 当前状态与下一步动作

- **当前可操作的管理入口**：管理员登录后进入「邮箱账号」，选择「创建邮箱」、域名、名称与独立密码。创建完成后可以直接打开收件箱。邮箱使用者用完整邮件地址和独立密码登录。「域名池」负责接入自有域名、查看和检查 DNS、配置 Catch-all 和管理 DKIM。「注册互联网域名」查询注册局信息，并交由注册商办理购买与实名。操作说明见[收件部署与开户](../README.md#部署远端收件服务)。
- **当前收件能力**：管理员可在「收件箱」聚合或筛选受管邮箱，按正文、主题、发件人等条件检索并阅读邮件、下载附件或原始 EML。部署地址、网络限制和可重复执行的验证命令见[收件部署与验收](../deploy/receive-guide.md)。
- **出站验收**：在「发信中继」配置通道并选择测试收件地址，检查实际收信与投递回执。Direct MX 的公网可达性和信誉需在目标部署环境验证。
