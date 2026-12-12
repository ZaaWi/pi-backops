#!/usr/bin/env bash
set -euo pipefail

# Open the read-only LabOps console without relying on a fixed remote
# port-forward port. LABOPS_SSH_COMMAND may be set to a wrapper such as
# "cluster ssh"; plain ssh is the default.
host="${LABOPS_SSH_HOST:?Set LABOPS_SSH_HOST to the maintenance SSH destination}"
ssh_command="${LABOPS_SSH_COMMAND:-ssh}"
namespace="${LABOPS_NAMESPACE:-backops}"
local_port="${LABOPS_LOCAL_PORT:-}"
remote_port="${LABOPS_REMOTE_PORT:-}"

if [[ ! "$namespace" =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]]; then
  printf 'Invalid LABOPS_NAMESPACE\n' >&2
  exit 1
fi

read -r -a ssh_args <<< "$ssh_command"
for port in "$local_port" "$remote_port"; do
  if [[ -n "$port" ]] && { [[ ! "$port" =~ ^[1-9][0-9]{0,4}$ ]] || ((port > 65535)); }; then
    printf 'Invalid LabOps port: %s\n' "$port" >&2
    exit 1
  fi
done

if [[ -z "$local_port" ]]; then
  local_port="$(python3 -c 'import socket
ports = [8080, *range(18081, 18101)]
for port in ports:
    sock = socket.socket()
    try:
        sock.bind(("127.0.0.1", port))
    except OSError:
        sock.close()
        continue
    sock.close()
    print(port)
    break
else:
    raise SystemExit("no local LabOps port available")')"
fi

if [[ -z "$remote_port" ]]; then
  remote_port="$("${ssh_args[@]}" -- "$host" 'for port in $(seq 28080 28120); do
    if ! sudo -n ss -H -ltn "sport = :$port" | grep -q .; then
        printf "%s\n" "$port"
        exit 0
    fi
done
printf "%s\n" "no remote LabOps port available" >&2
exit 1')"
fi

printf 'LabOps: http://127.0.0.1:%s (remote port %s; Ctrl-C to stop)\n' "$local_port" "$remote_port" >&2
exec "${ssh_args[@]}" \
  -o ExitOnForwardFailure=yes \
  -L "${local_port}:127.0.0.1:${remote_port}" \
  -- "$host" \
  "sudo -n k3s kubectl -n ${namespace} port-forward --address 127.0.0.1 service/labops ${remote_port}:8080"
