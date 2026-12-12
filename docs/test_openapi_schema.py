"""Run with python3 -m unittest docs.test_openapi_schema (PyYAML, jsonschema)."""
import unittest
from pathlib import Path

import yaml
from jsonschema import Draft202012Validator


class MailboxSchemaTest(unittest.TestCase):
    def test_create_and_settings_validation(self):
        paths = yaml.safe_load(Path(__file__).with_name('openapi-open-v1.yaml').read_text(encoding='utf-8'))['paths']

        def validator(path, method):
            return Draft202012Validator(paths[path][method]['requestBody']['content']['application/json']['schema'])

        create = validator('/mailboxes', 'post')
        settings = validator('/mailboxes/{address}/settings', 'patch')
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
