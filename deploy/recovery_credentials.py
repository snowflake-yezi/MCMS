"""Read installer settings without expansion and authenticate secretbox v1 values."""
import base64
import hashlib
import re
import sys

try:
    from cryptography.exceptions import InvalidTag
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM
except ImportError:
    sys.exit('Recovery requires Python cryptography (python3-cryptography)')


def require(condition, message):
    if not condition:
        sys.exit(message)


def decode_key(value, setting):
    # secretbox.decodeKey prefers 32-byte hex, then standard/raw standard
    # base64. For the raw passphrase fallback require >=32 bytes and reject
    # malformed lookalikes of the installer's encoded keys.
    error = f'Invalid {setting} in runtime.env'
    if re.fullmatch('[0-9a-fA-F]{64}', value):
        return bytes.fromhex(value)
    if re.fullmatch('[A-Za-z0-9+/]{43}=?', value):
        return base64.b64decode(value.rstrip('=') + '=', validate=True)
    raw = value.encode()
    require(len(raw) >= 32 and len(raw) not in (43, 44, 64) and
            not re.search(r'[\s,$\x00]', value), error)
    return raw if len(raw) == 32 else hashlib.sha256(raw).digest()


def settings(path, allow_legacy):
    values = {}
    primary, previous = 'MCMS_SECRETS_KEY', 'MCMS_SECRETS_KEY_PREVIOUS'
    for line in path.read_text().splitlines():
        if not line.strip() or line.lstrip().startswith('#'):
            continue
        require('${' not in line, 'Unresolved variable in runtime.env')
        match = re.fullmatch(r'\s*(?:export\s+)?(\w+)\s*=\s*(.*)', line)
        require(match, 'Invalid runtime.env assignment')
        key, value = match.groups()
        if key not in (primary, previous, 'MCMS_DB_PASSWORD', 'MCMS_IMAGE', 'MCMS_MX_HOST', 'MCMS_WEB_HOST'):
            continue
        require(key not in values, 'Duplicate runtime.env setting')
        value = re.split(r'\s+#', value)[0].strip()
        if value.startswith(('"', "'")):
            require(len(value) > 1 and value[-1] == value[0], 'Malformed runtime.env quotes')
            value = value[1:-1]
        require(not value.startswith('#') and not re.search(r'[$"\'\\\x00]', value),
                f'Invalid {key} in runtime.env')
        values[key] = value
    require(values.get('MCMS_DB_PASSWORD'), 'Missing MCMS_DB_PASSWORD in runtime.env')
    require(re.fullmatch(r'[\w./:@-]+', values.get('MCMS_IMAGE', '')), 'Invalid MCMS_IMAGE')
    keys = []
    if primary in values:
        keys.append(decode_key(values[primary].strip(), primary))
    else:
        require(allow_legacy and not values.get(previous), 'Missing MCMS_SECRETS_KEY in runtime.env')
    if values.get(previous):
        keys.extend(decode_key(item.strip(), previous) for item in values[previous].split(','))
    return values, keys


def authenticate(ciphertexts, keys):
    boxes = [AESGCM(key) for key in keys]
    error = 'Cannot decrypt relay/webhook credential; check MCMS_SECRETS_KEY and previous keys'
    for value in ciphertexts:
        require(re.fullmatch(r'enc:v1:[A-Za-z0-9+/]+', value), error)
        encoded = value[7:]
        require(len(encoded) % 4 != 1, error)
        data = base64.b64decode(encoded + '=' * (-len(encoded) % 4), validate=True)
        require(len(data) >= 12 + 16, error)
        for box in boxes:
            try:
                box.decrypt(data[:12], data[12:], None)
                break
            except InvalidTag:
                continue
        else:
            sys.exit(error)
