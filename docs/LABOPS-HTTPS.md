# LabOps HTTPS access

The `labops` Ingress in `backops` serves HTTPS with Traefik BasicAuth. The
`labops-http` Ingress redirects HTTP to HTTPS. Traefik reads password hashes
from `labops-auth-secret`, serves the certificate in `labops-tls`, and
strips the Authorization header before proxying.

## Connect

1. Read the configured hostname with
   `kubectl -n backops get ingress labops -o jsonpath='{.spec.rules[0].host}'`.
2. Confirm that your device resolves the hostname to the ingress endpoint.
   For private PKI, obtain the public CA certificate and its fingerprint from
   the platform administrator. Verify the fingerprint before importing the
   certificate into the device or browser trust store.
3. Open the hostname over HTTPS and sign in with your BasicAuth credentials.

Verify that HTTP redirects to HTTPS, anonymous and invalid logins return
HTTP 401, and an authenticated request to `/api/overview` returns HTTP 200.
Use the configured hostname so the client can verify the certificate.

## Certificate and credential maintenance

The vault manages both Secrets. The maintenance host runs
`labops-pki check-backops` from [the PKI script](../scripts/labops-pki.py) to
check SealedSecret ownership and sync status, certificate trust, hostname,
and the 30-day renewal window. The script uses the local CA certificate in
`/var/lib/labops-pki/ca.crt`. Renew the certificate through the vault and
rerun the check after synchronization.

[The password reset script](../scripts/reset-password.sh) accepts
`LABOPS_SSH_HOST` and defaults to `backops`. Run it with `--dry-run` to
preview the operation. An interactive reset updates the live BasicAuth Secret
and verifies anonymous, invalid, and valid requests against the HTTPS route.
Coordinate the credential change with the vault owner so reconciliation
preserves the intended password.

## Maintenance access

Set `LABOPS_SSH_HOST` and run `scripts/labops-tunnel.sh` for an SSH-backed
port forward to `service/labops`. The script prints the local URL.
Port-forwarded traffic bypasses Traefik authentication. Use this path only
from an authorized maintenance workstation.
