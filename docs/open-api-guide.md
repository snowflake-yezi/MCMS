# MCMS Open API v1 开发指南

外部系统可以把目录查询、中文检索和授权判断交给 MCMS，再根据搜索结果下载邮件。服务地址形如 `https://mail.example.org/open/v1`。调用前用 `GET /health` 核对密钥权限、可见域名和服务器公布的连接地址。本文路径均相对于 `/open/v1`。

## MailHub 无订单兼容入口（可选）

以下五个路径为完整路径，仅在 `MCMS_MAILHUB_COMPAT=true` 时启用，不属于 `/open/v1`。必须重新签发 MCMS Bearer 密钥，建议只授权测试域名；原 MailHub Token、后台 Cookie 不互通。与 Open API 共享鉴权、限流和授权域检查。注意 `mailboxes:write` 还授权原生接口重置密码和永久删箱，不能把新密钥直接交给只有开箱权限的客户端；需要隔离原生写入口时在受控后端代调。

|方法及路径|要求及行为|
|---|---|
|`POST /api/v1/mailboxes/direct`|需 `mailboxes:write`。接受空请求体、`{}` 或 `{"domain":"example.org"}`。非空 JSON 需声明类型。201 返回 `data.email_address`、`local_part`、`domain`、`sync_status` 和首次密码。支持 `Idempotency-Key`，重试不要改路径。|
|`GET /api/v1/mailboxes/{address}/messages`|以下读取均需 `messages:read`。实时查 JMAP 收件箱，不等后台索引。页码从 1 开始，默认每页 20，最多 100，可选 `q`；不接受快照游标。|
|`GET /api/v1/emails/{id}/body?mailbox={address}`|正文为 `text_body` 和 `html_body`，`truncated` 为真时请下载原文。|
|`GET /api/v1/emails/{id}/raw?mailbox={address}`|原始 EML 字节流。|
|`GET /api/v1/emails/{id}/attachments/{index}?mailbox={address}`|附件按本次列表或详情的零基索引下载，非 JMAP blob ID。|

JSON 包含 `code`、`message`、`request_id` 和可选 `data`。地址、ID 分别 URL 编码。后续读取务必使用新列表的 `message_id`（MCMS 邮箱内的 JMAP ID）；`rfc_message_id` 仅供关联。旧 ID、服务器与账号数字编号、订单、过滤规则发布和删除/回收协议不在兼容范围。HTTP 409 表示无可分配域、身份冲突或幂等操作进行中；按响应区分，勿自动换键重试。

## 凭据与最小权限

每个 HTTP 请求发送 `Authorization: Bearer <API Key>`。写入 JSON 时使用 `Content-Type: application/json`。密钥由管理员签发，只存于服务端的密钥管理系统。使用 HTTPS，并校验服务器证书。邮箱密码用于 IMAPS 登录，独立于 HTTP 密钥。

|任务|最小 scope|
|---|---|
|探活、下载规范|任意有效密钥|
|列域名、查看 DNS 配置或检查结果|`domains:read`|
|创建域名|`domains:write`|
|查邮箱、配额及汇总|`mailboxes:read`|
|开箱、改配置、重置密码、替换别名、删箱|`mailboxes:write`|
|搜索、详情、附件、原文、同步、导出|`messages:read`|
|发信|`messages:send`|
|查看已发送回执|`messages:send` 或 `messages:read`|

`allowedDomains` 为空表示此密钥没有域名限制。非空时按完整域名授权，跨域别名也受限制。读写权限独立。`webhooks:manage` 为保留权限，订阅在管理端配置。密钥的域名白名单只约束 Open API 调用。掌握邮箱密码的 IMAP 客户端具有该邮箱自身的权限。

## 限流、重试与错误

每个实例按密钥分读写两个令牌桶。默认读取每分钟补充 120 次（突发 30），写入每分钟补充 30 次（突发 10）。`X-RateLimit-Limit` 是当前桶的每分钟速率，`X-RateLimit-Remaining` 是剩余整数令牌。`Retry-After` 出现时按其秒数等待，多个工作进程应共享退避状态并加入随机抖动。

创建域名、创建邮箱、发信支持请求头 `Idempotency-Key`（最多 128 字节）。每项业务操作生成一个唯一键，重试时保留密钥、方法、路径和**完全相同的请求体字节**。缓存回执带 `X-Idempotency-Replayed: true`。同键内容变更返回 409，处理中的请求可带 `Retry-After: 2`。自动生成的邮箱密码仅首次响应可见，应立即安全保存。其他写操作需自行核对状态后重试。

常规错误体形如 `{"error":"检索参数无效"}`。请根据 HTTP 状态码分支处理，文本用于诊断。

|状态码|处理方式|
|---|---|
|400|修正 JSON、日期、分页范围、密码或业务参数|
|401|检查 Bearer 格式、密钥有效性及停用状态|
|403|核对 scope、目标域名及别名授权|
|404|检查邮箱、域名、邮件、附件或回执是否仍可见|
|409|检查资源冲突、身份变更、幂等键冲突或处理中状态|
|413|缩小请求体，开箱请求的 JSON 上限为 16 KiB|
|415|将请求体编码为 JSON 并声明媒体类型|
|429|降低并发，遵守退避时间，同时检查发送配额|
|500|存储或回执持久化失败，先核对提交结果|
|502|上游邮件服务失败。发信可返回 `error` 和 `message` 回执，按收件人核对部分成功或未知结果|
|503|索引、目录或依赖暂不可用，延时重试读取|

## 专题：一次搜索，两种原文导出方式

先用 `GET /messages` 组合 `mailbox`、`q`、`sender` 和时间范围缩小结果。数据库对中文词元和子串建立索引。响应中的 `(mailboxId, id)` 定位 MCMS 邮件，`messageId` 保存 RFC 5322 头值（含尖括号）。`syncSeq` 供增量读取使用。IMAP UID 只在指定账号、文件夹及 UIDVALIDITY 内有效。

|方案|凭据与网络|从结果到字节流|
|---|---|---|
|纯 API|Bearer 密钥，HTTPS 443|把 `mailboxId` 和 `id` 分别作 URL 路径段编码，下载 `/messages/{mailbox}/{id}/raw`。适合精确归档或没有邮箱密码的作业。|
|MCMS + IMAPS|Bearer 搜索；邮箱地址、密码和 TLS 993 读取|登录结果所属邮箱，选择文件夹，执行 `UID SEARCH HEADER Message-ID "<…>"`，再用 `UID FETCH ... (BODY.PEEK[])` 只读获取原文。适合复用已有 IMAP 流水线。|

`folderRoles` 是角色名，实际 IMAP 文件夹名称由服务器提供。以下示例将搜索限定在收件箱并只读选择 `INBOX`。跨文件夹应先 `LIST`，逐个选择业务范围内的文件夹。IMAP HEADER 搜索按子串匹配，同一 Message-ID 可能属于多个副本。必须校验返回的完整邮件头；无头值、零命中、多命中或需要精确区分副本时，按 API 的 `(mailboxId, id)` 下载 `/raw`。新旧索引切换时，历史邮件的 `messageId` 随后台分批重建逐步补齐。抓取期间移动、删除邮件会改变命中结果。

### 网络与部署

|方向|端口|用途|
|---|---|---|
|集成客户端 → MCMS HTTPS 入口|TCP 443|Open API。代理需允许长时间原文及 NDJSON 响应|
|IMAP 客户端 → Stalwart|TCP 993|隐式 TLS；设置 `MCMS_PUBLIC_IMAP_HOST` 与 `MCMS_PUBLIC_IMAP_PORT`，检查 DNS、证书 SAN、安全组、主机防火墙及 NAT|
|其他邮件服务器 → Stalwart|TCP 25|接收 SMTP 邮件|
|MCMS → Webhook 接收端|通常 TCP 443|允许实际回调地址的出站连接及接收端入站连接|

Compose 发布 `993:993`。应确认 Stalwart 正在该端口监听并提供正确的证书链，例如 `openssl s_client -connect imap.example.org:993 -servername imap.example.org -verify_hostname imap.example.org -verify_return_error`。发布地址元数据本身不会配置监听器。SMTP 客户端提交用的 465/587 和 JMAP 仅在配置并开放相应服务后可用。搜索与导出客户端无需访问 PostgreSQL。

### Python 3：搜索、按头定位并回退到原文

设置环境变量 `MCMS_API`（包含 `/open/v1`）、`MCMS_KEY`、`MAILBOX`、`MAIL_PASSWORD`。下例将第一个匹配结果写入当前目录的新文件 `message.eml`。可用 `QUERY` 指定中文检索词。凭据不要写入日志。

```python
import email, imaplib, json, os, ssl
from email import policy
from urllib.parse import quote, urlencode
from urllib.request import Request, urlopen

base = os.environ['MCMS_API'].rstrip('/')
box = os.environ['MAILBOX']

def read(path):
    req = Request(base + path, headers={'Authorization': 'Bearer ' + os.environ['MCMS_KEY']})
    with urlopen(req, timeout=60) as res:
        return res.read()

query = urlencode(dict(mailbox=box, folder='inbox', limit=1, q=os.getenv('QUERY', '')))
rows = json.loads(read('/messages?' + query))['items']
if not rows:
    raise SystemExit('没有匹配邮件')
row = rows[0]
mid = row.get('messageId')
endpoint = json.loads(read('/health')).get('connection', {}).get('imap')
raw = None
if endpoint and mid and mid.isascii() and all(32 < ord(c) < 127 for c in mid):
    term = '"' + mid.replace('\\', '\\\\').replace('"', '\\"') + '"'
    with imaplib.IMAP4_SSL(endpoint['host'], endpoint['port'],
                           ssl_context=ssl.create_default_context(), timeout=60) as client:
        client.login(box, os.environ['MAIL_PASSWORD'])
        if client.select('INBOX', readonly=True)[0] == 'OK':
            status, data = client.uid('SEARCH', None, 'HEADER', 'Message-ID', term)
            ids = data[0].split() if status == 'OK' and data[0] else []
            if len(ids) == 1:
                status, parts = client.uid('FETCH', ids[0], '(BODY.PEEK[])')
                for part in parts if status == 'OK' else []:
                    if isinstance(part, tuple):
                        msg = email.message_from_bytes(part[1], policy=policy.default)
                        if msg.get_all('Message-ID', []) == [mid]:
                            raw = part[1]
if raw is None:
    raw = read('/messages/{}/{}/raw'.format(quote(row['mailboxId'], safe=''), quote(row['id'], safe='')))
with open('message.eml', 'xb') as out:
    out.write(raw)
```

### Node.js 20+：用相同的搜索结果归档原文

以下脚本只需要 `MCMS_API`、`MCMS_KEY` 和 `MAILBOX`。保存为 `export.mjs`，运行 `node export.mjs`。通过流复制保留 MIME 内容和附件字节。

```js
import {createWriteStream} from 'node:fs';
import {Readable} from 'node:stream';
import {pipeline} from 'node:stream/promises';
const base = process.env.MCMS_API.replace(/\/$/, '');
async function get(path) {
  const r = await fetch(base + path, {headers: {Authorization: `Bearer ${process.env.MCMS_KEY}`}});
  if (!r.ok) throw Error(`HTTP ${r.status}: ${await r.text()}`);
  return r;
}
const qs = new URLSearchParams({mailbox: process.env.MAILBOX, q: process.env.QUERY || '', limit: '1'});
const {items} = await (await get('/messages?' + qs)).json();
if (items.length) {
  const {mailboxId, id} = items[0];
  const response = await get(`/messages/${encodeURIComponent(mailboxId)}/${encodeURIComponent(id)}/raw`);
  await pipeline(Readable.fromWeb(response.body), createWriteStream('message.eml', {flags: 'wx'}));
}
```

### cURL + jq：从检索页提取下载地址

环境变量同 Node.js 示例。用 Bash 内置 `printf` 把密钥通过标准输入传给 `curl -K -`，避免密钥出现在进程参数中。不要启用命令跟踪或 cURL 调试日志。`jq @uri` 分别编码两个路径段。下载成功后再将临时文件交给下游解析。

```bash
set +x
set -euo pipefail
base=${MCMS_API%/}
api_get() {
  printf 'header = "Authorization: Bearer %s"\n' "$MCMS_KEY" | curl -fsS -K - "$@"
}
page=$(api_get -G --data-urlencode "mailbox=$MAILBOX" \
  --data-urlencode "q=${QUERY:-}" --data 'limit=1' "$base/messages")
path=$(printf '%s' "$page" | jq -er '.items[0] | select(. != null) | [.mailboxId,.id] | map(@uri) | join("/")')
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
api_get "$base/messages/$path/raw" -o "$tmp"
mv "$tmp" message.eml
```

## 接口参考

下表给出全部 21 个方法与路径组合。GET 和 DELETE 均无需请求体。表中 JSON 是请求示例及响应字段节选，完整类型、必需字段和各状态码可从当前实例的 `/open/v1/openapi.yaml` 获取。[OpenAPI 3.1 规范](openapi-open-v1.yaml)

### 服务与域名

|方法与路径|权限、参数与用途|成功响应示例|
|---|---|---|
|`GET /openapi.yaml`|有效密钥。`download=1` 设置附件文件名|200 `application/yaml`，首行为 `openapi: 3.1.0`|
|`GET /health`|有效密钥。无参数；发现当前密钥权限与已配置的公网连接|200 `{"ok":true,"keyId":"key_1","keyName":"archive","scopes":["messages:read"],"allowedDomains":["example.org"],"mxHost":"mx.example.org","connection":{"imap":{"host":"imap.example.org","port":993,"security":"TLS"}}}`|
|`GET /domains`|`domains:read`。仅列可见域名。`defaultQuotaBytes:null` 表示继承|200 `{"domains":[{"id":"d1","name":"example.org","enabled":true,"allocationEnabled":true,"mailboxCount":3,"defaultQuotaBytes":null,"effectiveDefaultQuotaBytes":1073741824}]}`|
|`POST /domains`|`domains:write`。请求 `{"name":"example.org"}`，可带幂等键|201 `{"domain":{"id":"d1","name":"example.org","enabled":true}}`|
|`GET /domains/{id}/dns`|`domains:read`。路径接受 ID 或域名；可选 `check=true` 触发检查|200 `{"records":[{"type":"MX","name":"example.org","value":"10 mx.example.org."}],"checks":[]}`|

管理员可凭管理会话从 `/api/v1/admin/openapi.yaml?download=1` 下载同一文件，超级管理员和域管理员均可使用。

### 邮箱目录与管理

|方法与路径|权限、参数或请求 JSON|成功响应示例与注意事项|
|---|---|---|
|`GET /mailboxes`|`mailboxes:read`。见下表|200 `{"mailboxes":[{"address":"ops@example.org","mailboxUid":"mb_42","aliases":[],"messageCount":12,"unreadCount":2}],"total":1,"totalAll":1,"hasMore":false,"domains":[{"name":"example.org","count":1,"unreadCount":2}],"defaultQuotaBytes":0,"mxHost":"mx.example.org","summary":{"total":12,"unread":2,"mailboxCount":1,"aliasCount":0}}`|
|`POST /mailboxes`|`mailboxes:write`。`{"domain":"example.org","localPart":"ops","autoGeneratePassword":true,"description":"工单","quotaBytes":1073741824,"aliases":[]}`。`domainId` 优先于 `domain`；也可传 `password`|201 `{"mailbox":{"id":"ops@example.org","address":"ops@example.org","domain":"example.org","quotaBytes":1073741824,"description":"工单","aliases":[]},"passwordOnlyReturnedOnce":true,"password":"示例占位"}`。可带幂等键，配置后附 `connection`|
|`POST /mailboxes/direct`|`mailboxes:write`。无需订单。发送 `{}` 自动选域，或发送 `{"domain":"example.org"}` 指定域名|201，响应结构同 `POST /mailboxes`。系统生成随机前缀和密码，沿用域名的有效默认配额|
|`PATCH /mailboxes/{address}/settings`|`mailboxes:write`。路径为完整地址；`{"description":"值班","quotaBytes":0}`，可单独更新一个字段|200 `{"mailbox":{"address":"ops@example.org","description":"值班","quotaBytes":0}}`。配额以字节计，0 表示不限|
|`PATCH /mailboxes/{address}/password`|`mailboxes:write`。`{"autoGeneratePassword":true}` 或 `{"password":"replace-this-password"}`|200 `{"ok":true,"address":"ops@example.org","password":"示例占位"}`。仅自动生成时返回密码|
|`PUT /mailboxes/{address}/aliases`|`mailboxes:write`。`{"aliases":[{"localPart":"help","domain":"example.org","enabled":true}]}`。传入完整目标列表|200 `{"address":"ops@example.org","aliases":[{"address":"help@example.org","enabled":true}]}`。空列表清除别名；替换要求具有相关域的权限|
|`DELETE /mailboxes/{address}`|`mailboxes:write`。路径为目标完整地址，删除前确认账号及别名范围|200 `{"deleted":true,"address":"ops@example.org"}`|

#### 批量创建与导出

管理员在邮箱管理页选择「批量创建」，也可以通过带有 `mailboxes:write` 权限的密钥调用 `POST /open/v1/mailboxes/batch`。接口仅接受授权范围内已启用、允许分配的域名。请求类型为 `application/json`，最大 4 KiB。每次提交都要用新的 UUID 作为 `Idempotency-Key`。下面的请求创建三个邮箱。

```json
{"domain":"example.org","count":3,"prefix":"team"}
```

- `count` 为 1 到 5000 的整数。默认邮箱名为 8 位随机小写字母与数字的组合，例如 `k7p3x9ma@example.org`。可选的 `prefix` 最多 16 位小写英文字母或数字，填写后加在这 8 位之前。
- 密码默认按邮箱独立随机生成。随机生成邮箱名和文件导入都可选择「统一密码」，或在请求中传入 `sharedPassword`。长度为 12–128 个字符，不可全为空白或包含换行、回车、空字符。该字段不能传空字符串或 `null`。统一密码只用于本批新建的邮箱，已有账号不受影响。一个密码泄露会影响整批账号。
- 使用统一密码时，响应包含 `"passwordMode":"shared"`，服务端不会回传密码。续建和重试时必须保持原密码不变。前端确认回执后，用本次输入的密码导出成功账号。切回随机密码、关闭窗口或进入下一批时清空输入。密码无需写进导入模板。
- 一次 HTTP 请求最多执行 50 个。超过 50 时响应包含 `total` 和本组起点 `offset`。首次不传 offset，后续仅当返回 `nextOffset` 时继续。用同一个身份、同一 UUID 和字节完全相同的 JSON 提交 `POST /open/v1/mailboxes/batch?offset=50`（示例中上一组的 nextOffset 为 50）。每次按实际返回值推进，不能跳组。5000 个需要 100 组。
- HTTP 200 的 `created` 和 `failed` 仅计本组。逐项核对 `results`，成功项含 `address`，独立随机密码仅在首次成功时以 `password` 返回。失败项含 `address` 和 `error`。每组先妥善保存密码，再继续请求。若未返回 nextOffset 且累计处理数小于总数，后续组未提交，请核对目录。重试必须保留当前 offset。
- 管理页面自动逐组提交，显示已处理数量、成功与失败数、平均速度和预计剩余时间。速度按已处理数量和实际请求时间估算，暂停时间不计入。可以在组间暂停并导出。请保持当前标签页及会话有效，关闭页面后不会继续提交，也无法恢复未导出的随机密码。整个批次应在首组创建后的 24 小时内完成。
- 未设置默认容量限制时，服务端每次最多向 Stalwart 提交 5 个邮箱，分段保存创建结果。已存在的地址计入失败，保留其密码和邮件，继续创建其余地址。结果不明确时停止后续创建，请核对邮箱目录。设置默认容量限制的域名仍逐个创建并应用配额。
- 管理页在提交期间用同一会话、`X-MCMS-Session-Key` 和 `Idempotency-Key` 请求 `GET /api/v1/admin/mailboxes/batch/progress?offset=0`，offset 与当前提交一致。返回的 `processed`、`created`、`failed` 只统计当前组，不含地址和密码。无匹配的执行中请求时返回 HTTP 204。最终结果以创建请求的回执为准。
- 超时或 429 后应保留同一调用身份、UUID、路径和原始 JSON 字节重试。24 小时内重放已有回执会省略密码。不要用新 UUID 重试整个批次。丢失密码应按实际创建的地址由管理员重置。
- 管理页面使用 `POST /api/v1/admin/mailboxes/batch`，需管理员会话和 `X-MCMS-Session-Key`。CSV 和 JSON 仅导出本次成功且页面有可用密码的条目，字段为 `email,password,imap_host,imap_port`。密码可能被表格软件识别为公式时请使用 JSON。文件含明文凭据，导入后请安全删除。
- 可用 `MCMS_EXPORT_IMAP_HOST` 和 `MCMS_EXPORT_IMAP_PORT` 指定导出用的服务器和端口，端口默认 993。未指定时沿用公开 IMAP 配置。响应中对应字段为 `imapHost` 和 `imapPort`。请确认目标系统能够访问该地址并验证 TLS 证书。修改导出字段不会开放 IMAP 端口。

##### 指定邮箱名与文件导入

管理页的「批量创建 → 文件导入」支持 XLSX、CSV、TXT。在「填写示例与模板下载」中选择单列或双列模板，保留表头，从第 2 行填写，保存后选择文件。单列填邮箱名，双列分开填英文名和数字，均无需填写域名和密码。模板只含表头，页面上的示例不会导入。需要保留 `01` 等前导零时，建议用已设好文本格式的 XLSX 模板。

浏览器在本地读取文件，单个文件最多 5 MB，每张表最多 50000 条非空记录。请只保留 A、B 两列，使用文本或整数，公式需先粘贴为值。TXT 可以用空格、制表符或逗号分列。可选择工作表、确认首行是否为表头。

- 单列直接使用 A 列内容。按行拼接使用同一行的 A、B 两列。交叉组合按 A 列顺序依次遍历 B 列，分别去空、去重，最多展开 25 万种组合。
- 可为所有结果加公共前缀、在两列之间加分隔符。例如两行数据 `alice,01` 和 `bob,02`，前缀 `x`，分隔符 `.`，按行得到 `xalice.01`、`xbob.02`，交叉组合还包括 `xalice.02`、`xbob.01`。最终名称转为小写，按首次出现顺序去重，已有账号不覆盖。
- 预览按去重后的序号选择范围，每次最多 5000 个。保存本批密码后点击「准备下一批」，界面保留文件和设置，进入下一段预览，再次确认后才创建。关闭窗口后如需继续，请使用同一文件和相同设置，起始序号填上一批的结束序号加一。

调用同一批量接口时，指定 `localParts` 可按顺序创建确切的邮箱名。每组使用独立的 UUID，不传 `offset` 或 `prefix`。每组最多 50 个，`count` 必须与数组长度相同。

```json
{"domain":"example.org","count":2,"localParts":["xalice.01","xbob.02"]}
```

只传 `@` 前的部分，每个名称为 1–64 位小写英文字母、数字或 `._+-`，以字母或数字开头，不能有连续的点或以点结尾。组内重复或格式无效时整组返回 400。已被占用的地址单独返回错误。满 50 个且响应中 `canContinue` 为 `true` 才可提交下一组。重试必须沿用当前组的 UUID 和原始请求体。首次返回密码、权限和导出规则与随机模式相同。

#### 随机开箱

调用 `POST /open/v1/mailboxes/direct` 时必须发送 JSON 对象。唯一可选字段是 `domain`。请求体为空、域名无效或传入 `null` 均返回 400。传入 `domainId`、`localPart`、`password` 等额外字段也会返回 400。需要自定义前缀、密码或别名时，使用 `POST /open/v1/mailboxes`。

- 发送 `{}` 时，系统只在密钥授权且 `enabled` 和 `allocationEnabled` 均为 `true` 的域名中选择。优先选择 `mailboxCount` 最小的域名，数量相同按域名升序选择。
- 指定 `domain` 时只尝试该域名。越权返回 403。指定域名不可分配或自动选择时没有符合条件的域名，返回 409。
- 建议每次开箱使用独立的 `Idempotency-Key`。首次成功后立即保存 `mailbox.address` 和 `password`。在幂等记录的 24 小时有效期内，用相同密钥、路径、幂等键和请求体重试时，即使原域名已停止分配，也只返回原回执，省略 `password`。如果密钥已失去原域名权限，返回 403。未提供幂等键或记录已过期时，重复请求可能创建多个邮箱。

#### 邮箱列表

|`GET /mailboxes` 查询参数|含义|
|---|---|
|`address`|精确地址；存在但为空时结果为空。地址限定也用于汇总|
|`q`、`domain`|分别按地址、描述、可见别名的子串及精确域名过滤，忽略大小写|
|`unreadOnly=true`|仅列有未读邮件的邮箱|
|`sort`|`address`（默认）、`unread`、`usage`、`recent`。后三种依次按未读数、配额使用率、最近收件时间降序，平局按地址排序，使用率相同时先比较用量|
|`limit`、`offset`|可选 1–200 条，偏移量从 0 开始。省略 limit 返回全部匹配项|

`total` 是过滤后的邮箱数，`totalAll`、`domains` 和 `summary` 在授权和精确地址限定后、搜索和分页前统计。`summary` 提供 total、unread、starred、inbox、inboxUnread、archive、junk、trash、usedBytes、quotaBytes、mailboxCount、aliasCount。每行另有 id、domain、description、usedBytes、quotaBytes、starredCount、inboxCount、inboxUnread、archiveCount、junkCount、trashCount、lastReceivedAt（无邮件时为 null）。

|`GET /mailboxes` 响应字段|身份边界|
|---|---|
|`mailboxes[].mailboxUid`|必需字符串，标识邮箱的这一代实例，不是 IMAP UID。删箱后用相同地址重建会得到新 UID。按 `(address, mailboxUid)` 隔离缓存、授权映射与任务；发现 UID 改变时停止旧任务，重新核对授权并初始化同步，不把旧邮件归给新账号。|

### 收件搜索、详情和导出

以下六个接口都需要 `messages:read`。路径中的 `{mailbox}` 是完整邮箱地址，`{id}` 来自该邮箱搜索结果的 `id`。

|方法与路径|参数|成功响应示例与注意事项|
|---|---|---|
|`GET /messages`|见下表|200 `{"items":[{"id":"M1","mailboxId":"ops@example.org","syncSeq":37,"messageId":"<abc@example.net>","folderRoles":["inbox"]}],"hasMore":false}`。按收件时间倒序浏览|
|`GET /messages/{mailbox}/{id}`|路径参数，无查询参数|200 `{"id":"M1","messageId":"<abc@example.net>","replyTo":["help@example.net"],"toAddresses":["ops@example.org"],"cc":[],"inReplyTo":[],"references":[],"deliveredTo":["ops@example.org"],"folderRoles":["inbox"],"text":"正文","html":"<p>正文</p>","truncated":false,"attachments":[]}`。`from`、`to` 是展示字符串。角色查询有时间上限；有内嵌图片时服务端尝试展开 CID。展示 HTML 时仍需隔离不可信内容|
|`GET /messages/{mailbox}/{id}/raw`|同上|200 `application/octet-stream`，附件 `message.eml`，内容是完整 MIME 字节。适用于 `truncated=true` 或需要保真的情况|
|`GET /messages/{mailbox}/{id}/attachments/{part}`|`part` 取详情中 `attachments[].id`|200 `application/octet-stream`，文件名从 Content-Disposition 读取。写盘时自行分配安全路径|
|`GET /sync/messages`|可选 `domain`、`mailbox`、`cursor`（非负，初始 0）、`limit`（1–200，默认 50）|200 `{"items":[{"syncSeq":37,"id":"M1","messageId":"<abc@example.net>"}],"nextCursor":37,"hasMore":false}`。按 syncSeq 升序。先提交下游数据，再持久化 nextCursor；每个权限范围独立保存游标|
|`GET /export/messages`|可选 `domain`、`mailbox`、`q`、`folder`、`limit`（1–5000，默认 1000）|200 `application/x-ndjson`，每行一个摘要对象，如 `{"id":"M1","messageId":"<abc@example.net>","syncSeq":37}`。按 syncSeq 升序；导出中断会断开传输，完整读取后再提交文件|

|`GET /messages` 查询参数|语义|
|---|---|
|`q`|最多 256 字符。按不区分大小写的片段匹配，空白分隔的词必须全部命中，顺序不限。%、_ 和 ! 按字面匹配|
|`searchIn`|默认 `all` 搜索综合索引。传 `body` 时 `q` 必填，只在正文索引中匹配，不包含主题、地址或附件名。成功响应含 `"searchIn":"body"`，空结果同样返回。仅检索 Stalwart 提供的已索引正文，最多 128 KiB，历史邮件将在后台同步时分批补齐。正文检索的 `snippet` 返回首个查询词附近的纯文本，最多 512 字节。省略 `mailbox` 时跨当前密钥的授权邮箱检索，用 `mailboxId`、`mailboxUid` 和 `id` 共同定位命中。|
|`mailbox`、`domain`|精确地址及域。未授权域查询返回空页；无权访问指定邮箱通常返回 404|
|`sender`|发件人展示字符串的子串，忽略大小写，最多 320 字符|
|`after`、`before`|日期 `YYYY-MM-DD` 包含指定 UTC 当天。RFC 3339 时间戳的下界包含、上界排除|
|`messageId`|精确匹配、保留大小写。接受 `abc@example.net` 或 `<abc@example.net>`，含尖括号最多 256 字节，禁用空白与控制字符|
|`folder`|`all`（默认）、`inbox`、`archive`、`junk`、`trash`、`starred`|
|`unread`、`starred`、`attachments`|设为 `true` 分别只取未读、星标、有附件的邮件|
|`limit`、`offset`|每页 1–100，默认 30；偏移量非负，默认 0。并发收件时 offset 页可能移动|

`/sync/messages` 适合持续拉取新增索引行，其游标不能用来追踪所有标志变更或删除。`/export/messages` 适合有界的摘要导出，获取原文仍需 `/raw` 或 IMAPS。Webhook 和游标消费都应允许幂等重放。

### 灾备后的游标对账与重放

1. 恢复前暂停消费者，按密钥及查询范围保存已提交的 `nextCursor`。把最高值报给运维，尤其在旧主机丢失时，供[恢复脚本](backup-restore-runbook.md#4-整机恢复与回退)设置 `--min-sync-seq`。内部称为 `afterSeq` 的下界，在 HTTP 请求中写作 `GET /sync/messages?cursor=12000`，不要传 `?afterSeq=12000`。
2. 恢复后必须核对脚本报告的 `sync_seq` 高水位、权限和邮箱 UID。提高序列只能防止新邮件落在旧游标之后的盲区，不能补回快照之后丢失的数据。不要把序列值直接当作已消费游标。
3. 从确认无缺口的较早检查点重放；不确定时从 `cursor=0` 全量分页。按邮箱实例和邮件 ID 幂等写入，逐页提交后再保存 `nextCursor`。对照独立归档、Webhook 记录和下游副本核查缺件、删除与重复，完成对账再恢复常规轮询。

### 发信与回执

|方法与路径|范围、参数与请求示例|成功响应示例与注意事项|
|---|---|---|
|`POST /messages/send`|`messages:send`。`{"fromMailbox":"ops@example.org","to":["it@example.net"],"subject":"工单更新","text":"已处理"}`。可带 `fromAddress`（主地址或已启用的授权别名）、`fromName`、cc、bcc、html、inReplyTo、references、retryOf、attachments|200 `{"message":{"id":"S1","mailboxId":"ops@example.org","status":"sent","deliveries":[]}}`。使用 Idempotency-Key。单次 to/cc/bcc 总数最多 50，附件最多 5 个、解码合计 10 MiB，请求体最多 16 MiB。每个附件含 name、type、contentBase64。路由按域/默认配置决定|
|`GET /sent`|`messages:send` 或 `messages:read`。可选 `mailbox`、`q`、`limit`（1–100，默认 30）、`offset`（默认 0）|200 `{"items":[{"id":"S1","mailboxId":"ops@example.org","subject":"工单更新"}],"total":1,"hasMore":false}`。仅显示当前授权邮箱身份的记录|
|`GET /sent/{id}`|同上。`id` 是提交回执 ID|200 `{"message":{"id":"S1","status":"sent","subject":"工单更新","deliveries":[]}}`。重试前检查每个收件人投递结果，避免向已成功的收件人重复发送|

## Webhook：接收新邮件通知

管理员配置目标 HTTPS URL、订阅事件、域名和邮箱等过滤条件，并将签名密钥安全交给接收端。新邮件通知与索引写入同一事务。需要补偿时结合 `/sync/messages` 和已持久化的游标。订阅可选择包含 `text_body`，正文可能截断，完整内容从原文端点读取。

```json
{
  "event": "message.received",
  "delivery_id": "whd_123",
  "occurred_at": "2026-04-01T10:00:02Z",
  "data": {
    "message_id": "M1", "sync_seq": 37, "domain": "example.org",
    "mailbox": "ops@example.org", "from": "Alice <alice@example.net>",
    "to": "ops@example.org", "subject": "工单", "snippet": "请处理",
    "has_attachments": true, "received_at": "2026-04-01T10:00:00Z",
    "attachments": [{"id":"blob1","filename":"ticket.txt","content_type":"text/plain","size":123}]
  }
}
```

`data.message_id` 对应 MCMS 的 `id`。要与 IMAP 联动，请先用 `data.mailbox` 和 `data.message_id` 查询详情，再读取响应的 `messageId`。

|请求头|含义|
|---|---|
|`X-MCMS-Event`|事件类型，如 `message.received`|
|`X-MCMS-Delivery`|投递标识，兼容头 `X-MCMS-Delivery-ID` 提供同一值|
|`X-MCMS-Timestamp`|本次投递的 Unix 时间戳（秒，十进制字符串）|
|`X-MCMS-Signature`|`sha256=` 加小写十六进制 HMAC-SHA256|

验签输入为**时间戳的 ASCII 字节 + 一个英文句点 + HTTP 原始请求体字节**，密钥为订阅 secret 的文本字节。先按原始字节校验，再解析 JSON。以下函数采用五分钟容差，接收端需保持时钟同步。验证通过后使用签名体内的 `delivery_id` 去重，以事务方式持久化事件，再返回 2xx。重复投递应返回成功，只有已经落库的事件才能被跳过。

**Python 3**（传入 `request.get_data()` 等返回的 bytes）

```python
import hashlib, hmac, re, time

def verify(secret, ts, signature, body):
    if not re.fullmatch(r'[0-9]{1,12}', ts or '') or abs(time.time() - int(ts)) > 300:
        return False
    digest = hmac.new(secret.encode(), ts.encode('ascii') + b'.' + body, hashlib.sha256)
    return hmac.compare_digest(('sha256=' + digest.hexdigest()).encode(), (signature or '').encode())
```

**Node.js**（`body` 为原始 Buffer）

```js
import {createHmac, timingSafeEqual} from 'node:crypto';
export function verify(secret, ts, signature, body) {
  if (!/^\d{1,12}$/.test(ts ?? '') || Math.abs(Date.now()/1000 - Number(ts)) > 300) return false;
  const expected = Buffer.from('sha256=' + createHmac('sha256', secret)
    .update(ts + '.', 'ascii').update(body).digest('hex'));
  const actual = Buffer.from(signature ?? '');
  return actual.length === expected.length && timingSafeEqual(actual, expected);
}
```

**Go**（`body` 为读取并限制大小后的 `[]byte`）

```go
package webhook

import (
    "crypto/hmac"
    "crypto/sha256"
    "encoding/hex"
    "strconv"
    "time"
)

func Verify(secret, ts, signature string, body []byte) bool {
    sec, err := strconv.ParseInt(ts, 10, 64)
    now := time.Now().Unix()
    if err != nil || sec < now-300 || sec > now+300 { return false }
    mac := hmac.New(sha256.New, []byte(secret))
    mac.Write([]byte(ts + "."))
    mac.Write(body)
    return hmac.Equal([]byte("sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(signature))
}
```
