import argparse
import http.cookiejar
import json
import os
import smtplib
import ssl
import time
import uuid
from email.message import EmailMessage
from email.utils import formatdate, make_msgid
from pathlib import Path
from urllib.parse import quote, urlencode
from urllib.request import Request, build_opener, HTTPCookieProcessor


def check(cond, message):
    if not cond:
        raise RuntimeError(message)


def main():
    parser = argparse.ArgumentParser(description="SMTP to MCMS inbox acceptance")
    parser.add_argument("--smtp-host", default=os.environ.get('MCMS_MX_HOST'), help="MX hostname for TLS (MCMS_MX_HOST)")
    parser.add_argument("--smtp-address", help="Connect to this IP while validating the MX hostname")
    parser.add_argument("--helo", help="SMTP client hostname (defaults to the local hostname)")
    parser.add_argument("--smtp-port", type=int, default=25)
    web_host = os.environ.get('MCMS_WEB_HOST')
    mail_domain = os.environ.get('MCMS_MAIL_DOMAIN')
    parser.add_argument("--web", default='https://' + web_host if web_host else None, help="web origin (MCMS_WEB_HOST)")
    parser.add_argument("--mailbox", default='inbox@' + mail_domain if mail_domain else None, help="test recipient (default: inbox@MCMS_MAIL_DOMAIN)")
    parser.add_argument("--login-file", type=Path)
    parser.add_argument("--submit-only", action="store_true")
    parser.add_argument("--check-token", help="Verify a previously submitted message")
    args = parser.parse_args()
    if not args.mailbox or args.mailbox.count('@') != 1 or not all(args.mailbox.split('@')):
        parser.error("provide --mailbox or set MCMS_MAIL_DOMAIN")
    if not args.check_token and not args.smtp_host:
        parser.error("provide --smtp-host or set MCMS_MX_HOST")
    if not args.submit_only and not (args.web and args.login_file):
        parser.error("web verification requires --login-file and either --web or MCMS_WEB_HOST")
    marker = args.check_token or uuid.uuid4().hex
    payload = ("MCMS attachment " + marker + "\n").encode()
    if not args.check_token:
        message = EmailMessage()
        message["From"] = args.mailbox
        message["To"] = args.mailbox
        message["Subject"] = "MCMS 收信验收"
        message["Date"] = formatdate(localtime=False)
        message["Message-ID"] = make_msgid(domain=args.mailbox.split("@", 1)[1])
        message.set_content("这是一封经 SMTP 投递的收件验收邮件。\n正文检索编号 " + marker)
        message.add_attachment(payload, maintype="application", subtype="octet-stream", filename="验收附件.txt")
        class CheckedSMTP(smtplib.SMTP):
            def _get_socket(self, host, port, timeout):
                return super()._get_socket(args.smtp_address or host, port, timeout)

        with CheckedSMTP(args.smtp_host, args.smtp_port, local_hostname=args.helo, timeout=30) as smtp:
            code, greeting = smtp.ehlo()
            if code != 250:
                raise smtplib.SMTPHeloError(code, greeting)
            smtp.starttls(context=ssl.create_default_context())
            smtp.ehlo()
            smtp.send_message(message)
        print("SMTP accepted", marker, flush=True)

    if args.submit_only:
        return

    client = build_opener(HTTPCookieProcessor(http.cookiejar.CookieJar()))
    def request(path, method="GET", data=None):
        req = Request(args.web.rstrip("/") + "/api/v1/" + path,
                      data=None if data is None else json.dumps(data).encode(), method=method,
                      headers={"Content-Type": "application/json"})
        with client.open(req, timeout=30) as response:
            content = response.read()
            return json.loads(content) if response.headers.get_content_type() == "application/json" else content

    credentials = dict(line.split("=", 1) for line in args.login_file.read_text(encoding="utf-8").splitlines() if line)
    request("login", "POST", credentials)
    boxes = request("mailboxes")["mailboxes"]
    check(args.mailbox in [box["address"] for box in boxes], "missing mailbox grant")
    params = urlencode({"q":marker, "folder":"all", "mailbox":args.mailbox})
    deadline = time.monotonic() + 120
    while True:
        found = request("messages?" + params)["items"]
        if found:
            break
        if time.monotonic() >= deadline:
            raise RuntimeError("Timed out waiting for indexed body " + marker)
        time.sleep(2)
    path = "mailboxes/" + quote(args.mailbox, safe="") + "/messages/" + quote(found[0]["id"], safe="")
    detail = request(path)
    check(marker in detail["text"], "body mismatch")
    attachment = next(part for part in detail["attachments"] if part["name"] == "验收附件.txt")
    downloaded = request(path + "/attachments/" + quote(attachment["id"], safe=""))
    check(downloaded == payload, "attachment mismatch")
    raw = request(path + "/raw")
    check(b"multipart/mixed" in raw, "missing original MIME")
    request(path, "PATCH", {"unread":False, "starred":True})
    state = request(path)
    check(not state["unread"] and state["starred"], "message flags not persisted")
    for folder in ["trash", "inbox"]:
        request(path, "PATCH", {"folder":folder})
        results = request("messages?" + urlencode({"folder":folder, "q":marker, "mailbox":args.mailbox}))["items"]
        check(any(item["id"] == detail["id"] for item in results), "folder move not indexed")
    request(path, "PATCH", {"unread":True, "starred":False})
    request("logout", "POST", {})
    print("PASS SMTP receipt, search, body, attachment, original EML, flags and folder moves", marker)


if __name__ == "__main__":
    main()
