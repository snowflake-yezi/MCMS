import http.client
import runpy
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, call, patch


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

    def test_existing_install_waits_for_local_admin_before_certificate(self):
        run = bootstrap['run']
        steps = Mock()
        local, secure = Mock(), Mock()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'runtime.env').write_text('')
            (root / 'stalwart-admin.json').write_text('{"username":"admin","password":"test"}')
            (root / 'receive.json').write_text(
                '{"mailboxes":[{"address":"a@a.test","login":"a@a.test","password":"test"}]}')
            options = Mock(shared_dir=root, compose_file=root / 'compose.yaml', domain='a.test',
                           mx_host='mx.a.test', web_host='web.a.test')
            with patch.dict('sys.modules', fcntl=Mock()), patch('os.umask'), patch('subprocess.run'), \
                    patch.dict(run.__globals__, require_private=Mock(), check_tls_files=Mock(),
                               Jmap=Mock(side_effect=[local, secure]), wait_admin=steps.wait_admin,
                               provision_cert=steps.provision_cert, get_settings=Mock(), provision_mailboxes=Mock()):
                run(options)
        self.assertEqual(steps.mock_calls, [call.wait_admin(local), call.provision_cert(local), call.wait_admin(secure)])
