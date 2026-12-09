import http.client
import runpy
import unittest
from pathlib import Path
from unittest.mock import Mock, patch


bootstrap = runpy.run_path(str(Path(__file__).with_name('bootstrap-receive.py')))


class StalwartReadinessTest(unittest.TestCase):
    def test_retries_until_healthy(self):
        with patch.object(http.client, 'HTTPConnection') as connect, patch('time.sleep'):
            conn = connect.return_value
            conn.getresponse.side_effect = [ConnectionRefusedError(), Mock(status=503), Mock(status=200)]
            bootstrap['wait_for_stalwart_http']('http://127.0.0.1:18081/healthz/live')
            self.assertEqual(conn.request.call_count, 3)
            conn.request.assert_called_with('GET', '/healthz/live')
            self.assertEqual(conn.close.call_count, 3)

    def test_expired_deadline(self):
        with patch.object(http.client, 'HTTPConnection') as connect, patch('time.monotonic', side_effect=[0, 0, 1, 2]), patch('time.sleep'):
            connect.return_value.getresponse.return_value.status = 503
            with self.assertRaises(bootstrap['SetupError']):
                bootstrap['wait_for_stalwart_http']('http://127.0.0.1:18081/healthz/live', timeout=1)
            connect.assert_called_once_with('127.0.0.1', 18081, timeout=1)
