"""Run with python3 -m unittest docs.test_openapi_schema (PyYAML, jsonschema)."""
import unittest
from pathlib import Path

import yaml
from jsonschema import Draft202012Validator


class MailboxSchemaTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        spec = yaml.safe_load(Path(__file__).with_name('openapi-open-v1.yaml').read_text(encoding='utf-8'))
        cls.paths = spec['paths']
        cls.schemas = spec['components']['schemas']

    def validator(self, path, method):
        content = self.paths[path][method]['requestBody']['content']
        return Draft202012Validator(content['application/json']['schema'])

    def test_create_and_settings_validation(self):
        create = self.validator('/mailboxes', 'post')
        settings = self.validator('/mailboxes/{address}/settings', 'patch')
        self.assertTrue(settings.is_valid({}))
        for quota, valid in ((-1, False), (0, True), (10 << 40, True), ((10 << 40) + 1, False)):
            self.assertEqual(valid, settings.is_valid({'quotaBytes': quota}))
            self.assertEqual(valid, create.is_valid(dict(domain='test.example', localPart='user',
                                                        autoGeneratePassword=True, quotaBytes=quota)))
        for fields, valid in [({}, False), ({'domain': 'test.example'}, False),
                              ({'autoGeneratePassword': True}, False),
                              ({'domainId': 'd', 'autoGeneratePassword': False}, False),
                              ({'domainId': 'd', 'password': 'a' * 12}, True)]:
            self.assertEqual(valid, create.is_valid(dict(localPart='user', **fields)))

    def test_direct_mailbox_only_accepts_optional_domain(self):
        direct = self.validator('/mailboxes/direct', 'post')
        create = self.validator('/mailboxes', 'post')
        for body in ({}, {'domain': 'example.org'}):
            self.assertTrue(direct.is_valid(body))
            self.assertFalse(create.is_valid(body))
        for body in (None, [], {'domain': None}, {'domain': 42}, {'domain': ''}, {'domain': '  '},
                     {'domainId': 'd'}, {'localPart': 'fixed'}, {'password': 'a' * 12},
                     {'domain': 'example.org', 'autoGeneratePassword': True}):
            with self.subTest(body=body):
                self.assertFalse(direct.is_valid(body))
        endpoint = self.paths['/mailboxes/direct']['post']
        self.assertTrue(endpoint['requestBody']['required'])
        self.assertIn({'$ref': '#/components/parameters/IdempotencyKey'}, endpoint['parameters'])
        success = endpoint['responses']['201']
        self.assertIn('X-Idempotency-Replayed', success['headers'])
        self.assertEqual(success['content']['application/json']['schema']['$ref'],
                         '#/components/schemas/CreatedMailbox')
        entry = self.schemas['Entry']
        self.assertIn('allocationEnabled', entry['required'])
        self.assertEqual(entry['properties']['allocationEnabled']['type'], 'boolean')

    def test_batch_mailboxes(self):
        batch = self.validator('/mailboxes/batch', 'post')
        base = dict(domain='example.org', count=1)
        for body in (base, dict(base, count=50, prefix='a1'), dict(base, count=51), dict(base, count=5000)):
            self.assertTrue(batch.is_valid(body))
        for body in ({}, dict(base, count=0), dict(base, count=5001), dict(base, prefix='a-b'),
                     dict(base, domain='  '), dict(base, password='invalid')):
            self.assertFalse(batch.is_valid(body))

    def test_shared_password_in_mailbox_batch(self):
        batch = self.validator('/mailboxes/batch', 'post')
        base = dict(domain='example.org', count=1)
        for size in (12, 128):
            body = dict(base, sharedPassword='界' * size)
            self.assertTrue(batch.is_valid(body))
            self.assertTrue(batch.is_valid(dict(body, localParts=['alice'])))
        for value in (None, 123456789012, '', ' ' * 12, 'x' * 11, 'x' * 129,
                      'x' * 12 + '\n', 'x' * 12 + '\r', 'x' * 12 + '\0'):
            self.assertFalse(batch.is_valid(dict(base, sharedPassword=value)))

    def test_named_mailbox_batch(self):
        batch = self.validator('/mailboxes/batch', 'post')
        base = dict(domain='example.org', count=1, localParts=['alice.01'])
        self.assertTrue(batch.is_valid(base))
        for parts in (None, [], ['a', 'a'], ['a..b'], ['b.'], ['User'], ['u@example.org'],
                      ['a' * 65], [str(i) for i in range(51)]):
            self.assertFalse(batch.is_valid(dict(base, localParts=parts)))
        self.assertFalse(batch.is_valid(dict(base, prefix='team')))
        self.assertFalse(batch.is_valid(dict(base, count=51)))

    def test_reset_requires_password_or_generation(self):
        reset = self.validator('/mailboxes/{address}/password', 'patch')
        self.assertFalse(reset.is_valid({}))
        self.assertFalse(reset.is_valid({'autoGeneratePassword': False}))
        self.assertTrue(reset.is_valid({'autoGeneratePassword': True}))
        self.assertTrue(reset.is_valid({'password': 'a' * 12}))

    def test_mailbox_identity(self):
        for schema in ('Mailbox', 'Send'):
            self.assertEqual(self.schemas[schema]['properties']['mailboxUid']['type'], 'string')
        self.assertIn('mailboxUid', self.schemas['Mailbox']['required'])
        send = Draft202012Validator(self.schemas['Send'])
        message = {'fromMailbox': 'ops@a.test', 'to': ['user@a.test'], 'text': 'hello'}
        self.assertTrue(send.is_valid(message))
        self.assertTrue(send.is_valid(dict(message, mailboxUid='mb_42')))
        self.assertFalse(send.is_valid(dict(message, mailboxUid=42)))
        conflict = self.paths['/messages/send']['post']['responses']['409']
        self.assertIn('mailboxUid', conflict['description'])

    def test_listing_directory_errors(self):
        for path in ('/messages', '/sync/messages', '/export/messages'):
            with self.subTest(path=path):
                response = self.paths[path]['get']['responses']['502']
                self.assertEqual(response['$ref'], '#/components/responses/502')
