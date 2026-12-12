#!/usr/bin/env python3
"""Verify the vault-managed LabOps HTTPS certificate."""
import argparse
import base64
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

ROOT = Path('/var/lib/labops-pki')
SECRET = 'labops-tls'
RENEW_BEFORE = str(30 * 86400)


def run(args):
    result = subprocess.run(args, capture_output=True, timeout=60)
    if result.returncode:
        raise RuntimeError('command failed; sensitive diagnostics suppressed')
    return result.stdout


def kube(namespace, resource, name):
    return json.loads(run(['k3s', 'kubectl', '-n', namespace, 'get', resource, name, '-o', 'json']))


def check_backops(namespace='backops'):
    current = kube(namespace, 'secret', SECRET)
    if current.get('type') != 'kubernetes.io/tls':
        raise RuntimeError('invalid LabOps TLS Secret type')

    sealed = kube(namespace, 'sealedsecret', SECRET)
    if not any(owner['uid'] == sealed['metadata']['uid'] and owner['kind'] == 'SealedSecret'
               for owner in current['metadata'].get('ownerReferences', [])):
        raise RuntimeError('LabOps TLS Secret is not owned by the expected SealedSecret')
    if not any(condition['type'] == 'Synced' and condition['status'] == 'True'
               for condition in sealed.get('status', {}).get('conditions', [])):
        raise RuntimeError('LabOps TLS SealedSecret is out of sync')

    ingress = kube(namespace, 'ingress', 'labops')
    hosts = {host for tls in ingress['spec'].get('tls', []) if tls.get('secretName') == SECRET
             for host in tls.get('hosts', [])}
    if len(hosts) != 1:
        raise RuntimeError('expected one LabOps TLS hostname')
    hostname = hosts.pop()

    with tempfile.TemporaryDirectory() as directory:
        certificate = Path(directory) / 'tls.crt'
        certificate.write_bytes(base64.b64decode(current['data']['tls.crt'], validate=True))
        run(['openssl', 'verify', '-CAfile', str(ROOT / 'ca.crt'),
             '-verify_hostname', hostname, str(certificate)])
        check = subprocess.run(['openssl', 'x509', '-checkend', RENEW_BEFORE,
                                '-noout', '-in', str(certificate)], capture_output=True, timeout=60)
        if check.returncode:
            sys.exit('LabOps TLS certificate needs renewal through the vault.')
    print('LabOps TLS certificate verified and valid for more than 30 days.')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', nargs='?', default='check-backops', choices=['check-backops'])
    parser.add_argument('--namespace', default=os.environ.get('LABOPS_NAMESPACE') or 'backops')
    args = parser.parse_args()
    if not re.fullmatch(r'[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?', args.namespace):
        parser.error('invalid Kubernetes namespace')
    try:
        check_backops(args.namespace)
    except Exception:
        print('LabOps PKI check failed; sensitive diagnostics suppressed.', file=sys.stderr)
        sys.exit(1)


if __name__ == '__main__':
    main()
