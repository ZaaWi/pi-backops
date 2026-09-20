import importlib.util
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('pki', Path(__file__).with_name('labops-pki.py'))
pki = importlib.util.module_from_spec(spec)
spec.loader.exec_module(pki)


class PKITests(unittest.TestCase):
    def test_diagnostics_do_not_disclose_captured_data(self):
        with patch.object(pki.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1, b'PRIVATE', b'PRIVATE')):
            with self.assertRaises(RuntimeError) as err:
                pki.run(['test'])
            self.assertNotIn('PRIVATE', str(err.exception))

    def test_setup_preserves_existing_pki(self):
        with tempfile.TemporaryDirectory() as root, patch.object(pki, 'ROOT', Path(root)), patch.object(pki, 'kube') as kube:
            with self.assertRaises(RuntimeError):
                pki.setup()
            kube.assert_not_called()

    def test_setup_rejects_different_existing_auth(self):
        with tempfile.TemporaryDirectory() as root, patch.object(pki, 'ROOT', Path(root) / 'new'), \
             patch.object(pki, 'get_secret', side_effect=[{'data': {'users': 'original'}}, {'data': {'users': 'different'}}]), \
             patch.object(pki, 'kube') as kube:
            with self.assertRaises(RuntimeError):
                pki.setup()
            kube.assert_not_called()
            self.assertFalse(pki.ROOT.exists())


if __name__ == '__main__':
    unittest.main()
