#!/usr/bin/env python3
"""Root-only, single-hostname private PKI. Never prints Secret data or stderr."""
import base64
import datetime
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile

ROOT = Path('/var/lib/labops-pki')
LABEL = {'labops.pi/managed-by': 'labops-pki'}

def run(args, data=None):
    p = subprocess.run(args, input=data, capture_output=True, timeout=60)
    if p.returncode:
        raise RuntimeError('command failed; sensitive diagnostics suppressed')
    return p.stdout

def kube(*args, obj=None):
    return run(['k3s', 'kubectl', *args], json.dumps(obj).encode() if obj else None)

def get_secret(namespace, name):
    data = kube('get', 'secret', name, '-n', namespace, '--ignore-not-found', '-o', 'json')
    return json.loads(data) if data.strip() else None

def write(path, data):
    with open(path, 'xb') as f:
        f.write(data)

def setup():
    if ROOT.exists():
        raise RuntimeError('PKI directory exists; inspect it instead of replacing keys')
    source = get_secret('default', 'labops-auth-secret')
    if not source or not source.get('data', {}).get('users'):
        raise RuntimeError('existing auth users missing')
    dest = get_secret('labops', 'labops-auth-secret')
    if dest and dest.get('data') != source.get('data'):
        raise RuntimeError('auth copies differ; preserve and investigate')
    if get_secret('labops', 'labops-tls'):
        raise RuntimeError('TLS Secret already exists; preserve it')
    ROOT.mkdir(mode=0o700)
    # Snapshot only in-scope non-secret resources before changing routing.
    write(ROOT / 'routing-before.json', kube('get', 'ingress,middleware,networkpolicy', '-n', 'labops', '-o', 'json'))
    run(['openssl', 'req', '-x509', '-newkey', 'rsa:3072', '-nodes', '-sha256',
         '-days', '3650', '-subj', '/CN=LabOps Private CA',
         '-keyout', str(ROOT / 'ca.key'), '-out', str(ROOT / 'ca.crt'),
         '-addext', 'basicConstraints=critical,CA:TRUE,pathlen:0',
         '-addext', 'keyUsage=critical,keyCertSign,cRLSign',
         '-addext', 'nameConstraints=critical,permitted;DNS:labops.pi'])
    renew(force=True)
    if not dest:
        kube('create', '-f', '-', obj={'apiVersion': 'v1', 'kind': 'Secret',
             'metadata': {'name': 'labops-auth-secret', 'namespace': 'labops'},
             'type': 'Opaque', 'data': {'users': source['data']['users']}})
    print('PKI provisioned; existing login copied without annotations; original preserved.')

def renew(force=False):
    if ROOT.is_symlink() or ROOT.stat().st_uid != 0 or ROOT.stat().st_mode & 0o077:
        raise RuntimeError('PKI directory must be private and root-owned')
    current = get_secret('labops', 'labops-tls')
    if current and current['metadata'].get('labels', {}).get('labops.pi/managed-by') != 'labops-pki':
        raise RuntimeError('refusing to replace unmanaged TLS Secret')
    with tempfile.TemporaryDirectory(dir=ROOT) as d:
        d = Path(d)
        if current and not force:
            write(d / 'current.crt', base64.b64decode(current['data']['tls.crt']))
            check = subprocess.run(['openssl', 'x509', '-checkend', str(30*86400),
                                    '-noout', '-in', str(d / 'current.crt')], capture_output=True)
            if check.returncode == 0:
                print('Certificate has more than 30 days remaining; no change.')
                return
        run(['openssl', 'x509', '-checkend', str(100*86400), '-noout', '-in', str(ROOT / 'ca.crt')])
        run(['openssl', 'req', '-new', '-newkey', 'rsa:2048', '-nodes',
             '-subj', '/CN=labops.pi', '-keyout', str(d / 'tls.key'), '-out', str(d / 'tls.csr')])
        write(d / 'extensions', b'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:labops.pi\n')
        run(['openssl', 'x509', '-req', '-in', str(d / 'tls.csr'), '-CA', str(ROOT / 'ca.crt'),
             '-CAkey', str(ROOT / 'ca.key'), '-set_serial', '0x'+secrets.token_hex(16),
             '-days', '90', '-sha256', '-extfile', str(d / 'extensions'), '-out', str(d / 'tls.crt')])
        run(['openssl', 'verify', '-CAfile', str(ROOT / 'ca.crt'), '-verify_hostname', 'labops.pi', str(d / 'tls.crt')])
        obj = {'apiVersion': 'v1', 'kind': 'Secret', 'type': 'kubernetes.io/tls',
               'metadata': {'name': 'labops-tls', 'namespace': 'labops', 'labels': LABEL},
               'data': {name: base64.b64encode((d / name).read_bytes()).decode() for name in ('tls.crt', 'tls.key')}}
        if current:
            backup = ROOT / ('tls-before-' + datetime.datetime.now(datetime.timezone.utc).strftime('%Y%m%dT%H%M%SZ') + '.json')
            write(backup, json.dumps(current).encode())
            obj['metadata']['resourceVersion'] = current['metadata']['resourceVersion']
        kube('replace' if current else 'create', '-f', '-', obj=obj)
    print('90-day certificate issued and chain/hostname verified.')

def check_backops():
    current = get_secret('backops', 'labops-tls')
    if not current or current.get('type') != 'kubernetes.io/tls':
        raise RuntimeError('Backops TLS Secret is missing or invalid')
    sealed = json.loads(kube('get', 'sealedsecret', 'labops-tls', '-n', 'backops', '-o', 'json'))
    if not any(owner['uid'] == sealed['metadata']['uid'] and owner['kind'] == 'SealedSecret'
               for owner in current['metadata'].get('ownerReferences', [])):
        raise RuntimeError('Backops TLS Secret is not owned by the expected SealedSecret')
    if not any(condition['type'] == 'Synced' and condition['status'] == 'True'
               for condition in sealed.get('status', {}).get('conditions', [])):
        raise RuntimeError('Backops TLS SealedSecret is out of sync')
    with tempfile.TemporaryDirectory() as directory:
        certificate = Path(directory) / 'tls.crt'
        write(certificate, base64.b64decode(current['data']['tls.crt']))
        run(['openssl', 'verify', '-CAfile', str(ROOT / 'ca.crt'),
             '-verify_hostname', 'labops.pi', str(certificate)])
        check = subprocess.run(['openssl', 'x509', '-checkend', str(30 * 86400),
                                '-noout', '-in', str(certificate)], capture_output=True)
        if check.returncode:
            sys.exit('Backops TLS certificate needs renewal through pi-cluster-vault.')
    print('Backops TLS certificate verified and valid for more than 30 days.')

def install_timer():
    target = Path('/usr/local/sbin/labops-pki')
    if target.exists():
        raise RuntimeError('renewal script already installed; review before replacement')
    write(target, Path(__file__).read_bytes())
    os.chmod(target, 0o700)
    write(Path('/etc/systemd/system/labops-cert-renew.service'), b'''[Unit]
Description=Renew only the LabOps private HTTPS certificate
After=k3s.service
[Service]
Type=oneshot
ExecStart=/usr/local/sbin/labops-pki renew
UMask=0077
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=/var/lib/labops-pki
''')
    write(Path('/etc/systemd/system/labops-cert-renew.timer'), b'''[Unit]
Description=Daily LabOps certificate renewal check
[Timer]
OnCalendar=daily
RandomizedDelaySec=1h
Persistent=true
[Install]
WantedBy=timers.target
''')
    run(['systemctl', 'daemon-reload'])
    run(['systemctl', 'enable', '--now', 'labops-cert-renew.timer'])
    run(['systemctl', 'start', 'labops-cert-renew.service'])
    print('Daily renewal timer installed and initial service run passed.')

if __name__ == '__main__':
    try:
        if os.geteuid() != 0:
            raise RuntimeError('root required')
        os.umask(0o077)
        {'setup': setup, 'renew': renew, 'check-backops': check_backops,
         'install-timer': install_timer}[sys.argv[1]]()
    except Exception:
        print('LabOps PKI action failed; sensitive diagnostics suppressed. Inspect before retrying.', file=sys.stderr)
        sys.exit(1)
