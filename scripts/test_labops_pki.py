import importlib.util
from pathlib import Path
import subprocess
import unittest
from unittest.mock import call, patch

spec = importlib.util.spec_from_file_location('pki', Path(__file__).with_name('labops-pki.py'))
pki = importlib.util.module_from_spec(spec)
spec.loader.exec_module(pki)


class PKITests(unittest.TestCase):
    def test_diagnostics_do_not_disclose_captured_data(self):
        with patch.object(pki.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1, b'PRIVATE', b'PRIVATE')):
            with self.assertRaises(RuntimeError) as err:
                pki.run(['test'])
            self.assertNotIn('PRIVATE', str(err.exception))

    def test_checks_backops_tls_using_the_ingress_hostname(self):
        secret = {
            'metadata': {'ownerReferences': [{'kind': 'SealedSecret', 'uid': 'uid-123'}]},
            'type': 'kubernetes.io/tls',
            'data': {'tls.crt': 'Y2VydGlmaWNhdGU='},
        }
        sealed = {
            'metadata': {'uid': 'uid-123'},
            'status': {'conditions': [{'type': 'Synced', 'status': 'True'}]},
        }
        ingress = {'spec': {'tls': [{'secretName': 'labops-tls', 'hosts': ['ops.example.test']}]}}

        with patch.object(pki, 'kube', side_effect=[secret, sealed, ingress]) as kube, \
             patch.object(pki, 'run') as verify, \
             patch.object(pki.subprocess, 'run', return_value=subprocess.CompletedProcess([], 0)):
            pki.check_backops()
        self.assertEqual(kube.call_args_list, [
            call('backops', 'secret', 'labops-tls'),
            call('backops', 'sealedsecret', 'labops-tls'),
            call('backops', 'ingress', 'labops'),
        ])
        self.assertEqual(verify.call_args.args[0][4:6], ['-verify_hostname', 'ops.example.test'])

    def test_rejects_tls_without_the_expected_owner(self):
        secret = {'metadata': {}, 'type': 'kubernetes.io/tls'}
        with patch.object(pki, 'kube', side_effect=[secret, {}]), patch.object(pki, 'run') as verify:
            with self.assertRaisesRegex(RuntimeError, 'expected SealedSecret'):
                pki.check_backops()
            verify.assert_not_called()


if __name__ == '__main__':
    unittest.main()
