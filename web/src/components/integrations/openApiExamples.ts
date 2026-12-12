import { createMailboxBody, shQuote } from './openApiCatalog'

export function examples(base: string, domain: string) {
  const body = JSON.stringify(createMailboxBody(domain))
  return {
    cURL: `# Bash + jq。设置 MCMS_API_KEY 和本次建箱的 OPERATION_ID，安全保存首次返回的密码。
set -eu
base=${shQuote(base)}
auth="Authorization: Bearer $MCMS_API_KEY"
curl -fsS -H "$auth" "$base/health"
curl -fsS -H "$auth" -H 'Content-Type: application/json' \\
  -H "Idempotency-Key: \${OPERATION_ID:?set a unique operation ID}" \\
  --data ${shQuote(body)} "$base/mailboxes"

# 调整发件人和日期以匹配实际邮件
page=$(curl -fsSG -H "$auth" "$base/messages" \\
  --data-urlencode 'q=工单' --data-urlencode 'sender=alice' \\
  --data 'after=2026-04-01' --data 'before=2026-04-30')
if ref=$(jq -er '.items[0] | select(.) | [.mailboxId,.id] | map(@uri) | join("/")' <<<"$page"); then
  curl -fsS -H "$auth" "$base/messages/$ref/raw" -o message.eml
fi
curl -fsS -H "$auth" "$base/sync/messages?cursor=0&limit=50"`,
    Python: String.raw`# Python 3.9+ · 设置 MCMS_API_KEY、MAILBOX 和 MAIL_PASSWORD
import email, hashlib, hmac, imaplib, json, os, re, ssl, time
from email import policy
from urllib.parse import quote, urlencode
from urllib.request import Request, urlopen

def verify_webhook(secret, timestamp, signature, raw_body):
    if not re.fullmatch(r'[0-9]{1,12}', timestamp or '') or abs(time.time() - int(timestamp)) > 300:
        return False
    mac = hmac.new(secret.encode(), timestamp.encode('ascii') + b'.' + raw_body, hashlib.sha256)
    return hmac.compare_digest(('sha256=' + mac.hexdigest()).encode(), (signature or '').encode())

def read(path):
    req = Request(${JSON.stringify(base)} + path, headers={'Authorization': 'Bearer ' + os.environ['MCMS_API_KEY']})
    with urlopen(req, timeout=60) as response:
        return response.read()

box = os.environ['MAILBOX']
query = urlencode(dict(mailbox=box, folder='inbox', q=os.getenv('QUERY', '工单'), limit=1))
rows = json.loads(read('/messages?' + query))['items']
if not rows:
    raise SystemExit('没有匹配邮件')
row = rows[0]
mid = row.get('messageId')
raw = None
imap = json.loads(read('/health')).get('connection', {}).get('imap')
if imap and mid and all(32 < ord(c) < 127 for c in mid):
    msg_id = '"' + mid.replace('\\', '\\\\').replace('"', '\\"') + '"'
    with imaplib.IMAP4_SSL(imap['host'], imap['port'], ssl_context=ssl.create_default_context(), timeout=60) as client:
        client.login(box, os.environ['MAIL_PASSWORD'])
        if client.select('INBOX', readonly=True)[0] == 'OK':
            status, data = client.uid('SEARCH', None, 'HEADER', 'Message-ID', msg_id)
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
    out.write(raw)`,
    'Node.js': `// Node.js 20+ · 保存为 archive.mjs。设置 MCMS_API_KEY、OPERATION_ID 和 MESSAGE_ID。
import crypto from 'node:crypto';
import {createWriteStream} from 'node:fs';
import {Readable} from 'node:stream';
import {pipeline} from 'node:stream/promises';

export function verifySignature(secret, ts, signature, rawBody) {
  if (!/^\\d{1,12}$/.test(ts ?? '') || Math.abs(Date.now()/1000 - Number(ts)) > 300) return false;
  const mac = crypto.createHmac('sha256', secret).update(ts + '.', 'ascii').update(rawBody);
  const expected = Buffer.from('sha256=' + mac.digest('hex'));
  const actual = Buffer.from(signature ?? '');
  return actual.length === expected.length && crypto.timingSafeEqual(actual, expected);
}
async function request(path, options = {}) {
  const response = await fetch(${JSON.stringify(base)} + path, {...options, headers: {
    Authorization: 'Bearer ' + process.env.MCMS_API_KEY, ...options.headers
  }});
  if (!response.ok) throw Error('HTTP ' + response.status + ' ' + await response.text());
  return response;
}
if (!process.env.OPERATION_ID || !process.env.MESSAGE_ID) throw Error('设置 OPERATION_ID 与 MESSAGE_ID');
const created = await (await request('/mailboxes', {
  method: 'POST', headers: {'Content-Type': 'application/json', 'Idempotency-Key': process.env.OPERATION_ID},
  body: JSON.stringify(${body})
})).json(); // 首次响应中的 password 应写入密钥库
console.log(created.mailbox.address);
const query = new URLSearchParams({q: process.env.QUERY || '', messageId: process.env.MESSAGE_ID});
const {items} = await (await request('/messages?' + query)).json();
if (items.length) {
  const path = [items[0].mailboxId, items[0].id].map(encodeURIComponent).join('/');
  const raw = await request('/messages/' + path + '/raw');
  await pipeline(Readable.fromWeb(raw.body), createWriteStream('message.eml', {flags: 'wx'}));
}
let cursor = 0;
while (true) {
  const page = await (await request('/sync/messages?cursor=' + cursor)).json();
  for (const item of page.items) console.log(item.syncSeq, item.id);
  cursor = page.nextCursor; // 下游事务提交后持久化游标
  if (!page.hasMore) break;
}`,
  }
}
