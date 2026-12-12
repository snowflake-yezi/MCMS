import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


class OpenAPIDistributionTest(unittest.TestCase):
    def test_source_build_includes_embedded_spec(self):
        context = (ROOT / '.dockerignore').read_text().splitlines()
        copy_steps = (ROOT / 'Dockerfile').read_text().split('RUN CGO_ENABLED')[0]
        for src in ('docs/embed.go', 'docs/openapi-open-v1.yaml'):
            self.assertIn('!' + src, context[context.index('docs/*') + 1:])
            self.assertIn(src, copy_steps)

    def test_guide_matches_imaps_publication(self):
        compose = (ROOT / 'deploy/receive.compose.yaml').read_text(encoding='utf-8')
        guide = (ROOT / 'deploy/receive-guide.md').read_text(encoding='utf-8')
        for setting in ('993:993', 'MCMS_PUBLIC_IMAP_HOST', 'MCMS_PUBLIC_IMAP_PORT'):
            self.assertIn(setting, compose)
            self.assertIn(setting, guide)
        self.assertIn('GET /open/v1/health', guide)
