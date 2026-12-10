# LabOps HTTPS access

Live URL: **https://labops.pi**. Use the existing BasicAuth username/password.
No SSH tunnel is needed. This is intended for LAN use; no router forwarding,
public DNS, or shared Traefik settings were changed. Internet reachability of
the home router was not independently tested.

## One-time device setup

1. Ensure `labops.pi` resolves to `192.168.10.189` through your LAN DNS or the
   device's hosts file. The operator workstation already resolved it correctly
   during deployment; the Pi did not. Do not browse by IP: the certificate is
   for the hostname only.
2. Import [the public LabOps CA certificate](../labops/labops-ca.crt) into the
   device/browser's trusted certificate authorities. This file contains no
   private key. Verify its SHA-256 fingerprint first:

   `96:ED:1E:EF:D1:21:01:6A:93:EE:60:5A:50:01:5E:07:9D:56:76:93:2E:15:6A:9C:26:29:AB:DA:D0:B9:24:A6`

3. Restart the browser if required, open the URL, and use your existing login.
   Do not bypass a certificate warning. Do not send your password in chat.

Trust installation is a deliberate operator action, not performed by the
deployment. On Debian/Ubuntu, from the `llm` repository, the usual commands are:

```sh
sudo install -m 0644 labops/labops-ca.crt /usr/local/share/ca-certificates/labops-ca.crt
sudo update-ca-certificates
```

Other operating systems and browsers have their own trust stores; Firefox may
require importing the CA through its certificate-authority settings. Only trust
this CA on devices you administer. Its certificate restricts DNS issuance to
`labops.pi` and its subdomains and disallows subordinate CAs.

## Deployment and verification — 2026-09-16

- Fixed generated Secret namespace; copied the existing auth entry into
  `labops/labops-auth-secret` without copying its last-applied annotation.
  Preserved the original `default` Secret and local `users` file.
- HTTPS router uses `labops/labops-tls`, with BasicAuth applied to all paths.
  Traefik strips the Authorization header before proxying.
- Separate HTTP router redirects to HTTPS, without an auth challenge.
- NetworkPolicy allows only the existing Traefik instance in `kube-system`
  to reach LabOps on TCP 8080. Existing egress rules are unchanged.
- TLS chain and hostname validation passed without insecure/bypass flags.
- Anonymous `/` and `/api/overview`: 401. Incorrect login on API: 401.
- HTTP: 301 to the correct HTTPS hostname, without WWW-Authenticate.
- Traefik-to-backend API request: 200. LabOps pod and both nodes healthy.
- Successful operator login is **not yet verified**: only the operator has the
  password. No temporary credential or authentication bypass was introduced.

## Certificate lifecycle and recovery

The single-hostname PKI lives root-only on the Pi at `/var/lib/labops-pki`.
The root CA expires in September 2036. Server certificates last 90 days.
`labops-cert-renew.timer` checks daily, with up to one hour of jitter.
A missed run is caught up after boot.

`/usr/local/sbin/labops-pki` is installed from `scripts/labops-pki.py`. The
service runs `labops-pki check-backops` to verify the chain, hostname, expiry
and SealedSecret ownership of `backops/labops-tls`. From the 30-day renewal
window onward, the service exits with a renewal message. Issue the new leaf
certificate with the existing CA and update the `backops/labops-tls`
SealedSecret in `pi-cluster-vault`. Sync that resource in place with pruning
disabled, then verify the certificate served by Traefik and rerun the service.
CA renewal is manual.

```sh
ssh the-bear 'sudo systemctl status labops-cert-renew.timer --no-pager'
ssh the-bear 'sudo systemctl start labops-cert-renew.service'
ssh the-bear 'sudo journalctl -u labops-cert-renew.service --no-pager -n 20'
```

The online private CA key is root-only and lives on the Pi.
There is **no off-host encrypted PKI backup yet** and no external alert for
renewal-service failure. Those remain follow-up work; losing the CA requires
reissuing certificates and replacing device trust. Back up this directory only
to an explicitly selected encrypted destination; never attach its contents.

Pre-change in-scope routing resources are saved root-only at
`/var/lib/labops-pki/routing-before.json`; rotations save the previous managed TLS
Secret there. Do not blindly apply the historical routing snapshot: it restores
HTTP. A safe emergency fallback is to disable only the two LabOps ingress
resources after reviewing their current state and use the maintenance tunnel.
Do not delete the CA, auth Secret, or TLS Secret as a first response.

The application remains read-only; direct ClusterIP/port-forward access is not
authenticated by Traefik. Do not weaken NetworkPolicy or add a NodePort.
Do not apply `labops/` from a checkout without the operator's ignored `users`
file; future auth changes should use server-side apply to avoid embedding
credential material in last-applied annotations.

References: [Traefik redirect middleware](https://doc.traefik.io/traefik/v3.0/middlewares/http/redirectscheme/),
[OpenSSL certificate extensions](https://docs.openssl.org/3.4/man5/x509v3_config/).
