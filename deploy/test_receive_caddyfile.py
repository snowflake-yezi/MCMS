import unittest
from pathlib import Path


class ReceiveCaddyfileTest(unittest.TestCase):
    def test_http01_accepts_new_hostnames_and_redirects_other_paths(self):
        config = Path(__file__).with_name('receive.Caddyfile').read_text()
        self.assertRegex(config, r'(?m)^:80\s*\{\s*'
                                 r'handle /\.well-known/acme-challenge/\*\s*\{\s*'
                                 r'root \* /srv/acme\s+file_server\s*\}\s*'
                                 r'handle\s*\{\s*redir https://\{\$MCMS_WEB_HOST\}\{uri\} permanent\s*\}\s*\}')
