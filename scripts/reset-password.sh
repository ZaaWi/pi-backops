#!/usr/bin/env bash
set +x +v +a
set -euo pipefail
ulimit -c 0
unset password confirmation
trap 'unset password confirmation' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

readonly cluster_host=the-bear
readonly username_pattern='^[A-Za-z0-9_.@+-]{1,128}$'

# Rows contain the service ID, display name, URL, auth backend, and handler.
# An empty handler marks a service whose reset workflow is pending.
services=(
  'labops|LabOps|https://labops.pi|Traefik BasicAuth labops/labops-auth-secret|reset_labops'
  'argocd|ArgoCD|http://argocd.pi|ArgoCD local accounts|'
  'opencode|OpenCode|http://opencode.pi|OpenCode server BasicAuth|'
  'home-keep|Home Keep|http://home-keep.pi|Home Keep application accounts|'
  'grafana|Grafana|http://grafana.pi|Grafana local accounts|'
)

die() {
  printf '%s\n' "$1" >&2
  exit 1
}

usage() {
  printf '%s\n' \
    'Usage: reset-password.sh [--service SERVICE] [--dry-run]' \
    'Run without --service to choose from the menu.' \
    'Services: labops, argocd, opencode, home-keep, grafana (LabOps reset available).' \
    '--dry-run shows the plan without connecting or collecting a password.'
}

open_terminal() {
  { exec 3<>/dev/tty; } 2>/dev/null || die 'An interactive terminal is required.'
}

ask() {
  printf '%s' "$1" >&3
  IFS= read -r -u 3 "$2" || die 'Input ended.'
}

ask_hidden() {
  if ! IFS= read -r -s -p "$1" -u 3 "$2" 2>&3; then
    printf '\n' >&3
    die 'Input ended.'
  fi
  printf '\n' >&3
}

choose_service() {
  local row id name url backend handler choice index=1
  for row in "${services[@]}"; do
    IFS='|' read -r id name url backend handler <<< "$row"
    printf '  %s) %s (%s — %s)' "$index" "$name" "$url" "$backend" >&3
    if [[ -z "$handler" ]]; then
      printf ' [pending]' >&3
    fi
    printf '\n' >&3
    ((index += 1))
  done

  while :; do
    ask 'Select a service: ' choice
    index=1
    for row in "${services[@]}"; do
      if [[ "$choice" == "$index" ]]; then
        selected_row=$row
        return
      fi
      ((index += 1))
    done
    printf 'Enter a number from the menu.\n' >&3
  done
}

valid_username() {
  local LC_ALL=C
  [[ "$1" =~ $username_pattern ]]
}

choose_password() {
  local LC_ALL=C mode
  while :; do
    ask 'Password mode ([1] enter custom, [2] auto-generate): ' mode
    case "$mode" in
      1)
        ask_hidden 'New password: ' password
        if [[ -z "$password" || ${#password} -gt 72 || "$password" =~ [[:cntrl:]] ]]; then
          printf 'Use 1–72 bytes with no control characters.\n' >&3
          unset password
          continue
        fi
        ask_hidden 'Confirm new password: ' confirmation
        if [[ "$password" == "$confirmation" ]]; then
          unset confirmation
          return
        fi
        unset password confirmation
        printf 'Passwords differ. Try again.\n' >&3
        ;;
      2)
        password=$(openssl rand -base64 15 2>/dev/null) || die 'Password generation failed.'
        [[ ${#password} -eq 20 ]] || die 'Password generation failed.'
        generated=1
        return
        ;;
      *) printf 'Enter 1 or 2.\n' >&3 ;;
    esac
  done
}

offer_keychain() {
  local account=$1 keychain_service=$2 answer escaped
  if [[ $(uname -s) != Darwin ]] || ! command -v security >/dev/null; then
    return
  fi
  ask 'Save the password in macOS Keychain? [y/N] ' answer
  [[ "$answer" == [yY] ]] || return 0

  # security -i reads the command from a pipe so the password stays out of argv.
  export -n escaped
  escaped=${password//\\/\\\\}
  escaped=${escaped//\"/\\\"}
  if printf 'add-generic-password -U -a "%s" -s "%s" -w "%s"\n' \
      "$account" "$keychain_service" "$escaped" | security -i >/dev/null 2>&1; then
    printf 'Saved in macOS Keychain.\n'
  else
    printf 'macOS Keychain save failed.\n' >&2
    return 1
  fi
}

# Keep Secret objects, kubectl diagnostics, and credential handling on the-bear.
# Only the list operation returns data, limited to validated usernames.
labops_remote() {
  local operation=$1 program quoted
  program=$(cat <<'PYTHON'
import base64
import json
import os
import re
import resource
import secrets
import subprocess
import sys
import tempfile
import time

import bcrypt

resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
os.environ.pop("SSLKEYLOGFILE", None)
NAME = "labops-auth-secret"
CA = "/var/lib/labops-pki/ca.crt"
ANNOTATION = "kubectl.kubernetes.io/last-applied-configuration"
USERNAME = re.compile(rb"[A-Za-z0-9_.@+-]{1,128}")
KUBE = ["sudo", "-n", "k3s", "kubectl", "-n", "labops", "--request-timeout=10s"]


def run(args, payload=b"", pass_fds=()):
    return subprocess.run(args, input=payload, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, timeout=15, pass_fds=pass_fds)


def read_secret():
    result = run(KUBE + ["get", "secret", NAME, "-o", "json"])
    result.check_returncode()
    secret = json.loads(result.stdout)
    users = base64.b64decode(secret.get("data", {}).get("users", ""), validate=True)
    return secret, users.splitlines(keepends=True)


def account_of(line):
    name, separator, _ = line.partition(b":")
    return name if separator else b""


def update_users(lines, username, password):
    digest = bcrypt.hashpw(password, bcrypt.gensalt(rounds=12))
    entry = username + b":" + digest
    updated = []
    replaced = False
    for line in lines:
        if account_of(line) != username:
            updated.append(line)
        elif not replaced:
            updated.append(entry + line[len(line.rstrip(b"\r\n")):])
            replaced = True
    if not replaced:
        if updated and not updated[-1].endswith(b"\n"):
            updated.append(b"\n")
        updated.append(entry + b"\n")
    return base64.b64encode(b"".join(updated)).decode("ascii")


def probe(fd, username=None, password=None):
    args = [
        "curl", "-q", "-s", "-o", "/dev/null", "-w", "%{http_code}",
        "--max-time", "5", "--noproxy", "*", "--cacert", f"/proc/self/fd/{fd}",
        "--resolve", "labops.pi:443:127.0.0.1", "https://labops.pi",
    ]
    header = b""
    if username is not None:
        args += ["--header", "@-"]
        header = b"Authorization: Basic " + base64.b64encode(username + b":" + password) + b"\n"
    result = run(args, header, pass_fds=(fd,))
    return result.stdout if result.returncode == 0 else b""


def rotate(username, password):
    # Exit codes distinguish preparation, patch, and post-patch outcomes.
    status = 20
    try:
        if not USERNAME.fullmatch(username) or not 1 <= len(password) <= 72:
            return status
        ca = run(["sudo", "-n", "cat", CA])
        ca.check_returncode()
        with tempfile.TemporaryFile() as trust:
            trust.write(ca.stdout)
            trust.flush()
            fd = trust.fileno()
            if probe(fd) != b"401":
                return 21

            secret, lines = read_secret()
            patch = {
                "metadata": {
                    "resourceVersion": secret["metadata"]["resourceVersion"],
                    "annotations": {ANNOTATION: None},
                },
                "data": {"users": update_users(lines, username, password)},
            }
            # Merge only data.users and delete the annotation in the same write.
            # resourceVersion rejects a stale patch after a concurrent update.
            status = 23
            result = run(KUBE + ["patch", "secret", NAME, "--type=merge",
                                 "--patch-file=/dev/stdin", "-o", "name"],
                         json.dumps(patch).encode())
            if result.returncode:
                return 22 if b"(Conflict)" in result.stderr else status

            status = 24
            wrong = b"invalid-" + secrets.token_hex(24).encode("ascii")
            if wrong == password:
                wrong += b"-"
            for attempt in range(6):
                if probe(fd, username, wrong) == b"401" and probe(fd, username, password) == b"200":
                    return 0
                if attempt < 5:
                    time.sleep(2)
    except Exception:
        # Never serialize exceptions that may contain subprocess output or data.
        pass
    return status


def main():
    if sys.argv[1] == "list":
        _, lines = read_secret()
        names = {account_of(line) for line in lines}
        for name in sorted(filter(USERNAME.fullmatch, names)):
            print(name.decode("ascii"))
        return 0

    username, _, password = sys.stdin.buffer.read(202).partition(b"\n")
    return rotate(username, password)


try:
    sys.exit(main())
except Exception:
    sys.exit(20)
PYTHON
)
  quoted=${program//\'/\'\\\'\'}
  ssh -T -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=yes \
    "$cluster_host" "python3 -I -c '$quoted' $operation" 2>/dev/null
}

reset_labops() {
  local dry_run=$1 default_username=admin username names name answer status=0 keychain_status=0
  local generated=0 password confirmation
  if ((dry_run)); then
    printf '%s\n' \
      'Dry run: LabOps on the-bear (default username: admin).' \
      'Would read Traefik BasicAuth usernames, hash the new password with bcrypt cost 12,' \
      'update data.users in labops/labops-auth-secret while preserving other users,' \
      'remove the last-applied annotation, and check HTTPS for HTTP 401 and 200.'
    return
  fi

  names=$(labops_remote list </dev/null) ||
    die 'Could not read LabOps usernames. Check SSH, sudo, K3s, and Python bcrypt on the-bear.'
  if [[ -n "$names" ]]; then
    printf 'Existing LabOps usernames:\n' >&3
    while IFS= read -r name; do
      if valid_username "$name"; then
        printf '  %s\n' "$name" >&3
      fi
    done <<< "$names"
  else
    printf 'No LabOps usernames found.\n' >&3
  fi

  while :; do
    ask "Target username [$default_username]: " username
    username=${username:-$default_username}
    if valid_username "$username"; then
      break
    fi
    printf 'Use 1–128 letters, digits, or any of . _ @ + -\n' >&3
  done

  choose_password
  ask "Proceed with updating $service_name credentials on $cluster_host? [y/N] " answer
  if [[ "$answer" != [yY] ]]; then
    printf 'Cancelled.\n'
    return
  fi

  if ((generated)); then
    printf 'Generated password (save it now): %s\n' "$password" >&3
  fi
  printf '%s\n%s' "$username" "$password" | labops_remote rotate >/dev/null || status=$?
  case "$status" in
    0) printf 'LabOps credentials updated and verified (HTTP 401 and 200).\n' ;;
    20) die 'LabOps reset preparation failed on the-bear.' ;;
    21) die 'LabOps HTTPS preflight failed on the-bear. Expected HTTP 401 over verified TLS.' ;;
    22) die 'The LabOps Secret changed concurrently. Run the reset again.' ;;
    24) printf 'The LabOps Secret was updated, but Traefik authentication verification failed.\n' >&2 ;;
    *) die 'The LabOps update could not be confirmed. Check the current login before retrying.' ;;
  esac

  offer_keychain "$username" "cluster/$cluster_host/labops" || keychain_status=$?
  ((status == 0 && keychain_status == 0))
}

service=''
dry_run=0
while (($#)); do
  case "$1" in
    --service)
      (($# >= 2)) && [[ -n "$2" && "$2" != -* && -z "$service" ]] ||
        die '--service requires one service ID.'
      service=$2
      shift 2
      ;;
    --dry-run) dry_run=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die 'Unknown argument. Use --help for usage.' ;;
  esac
done

selected_row=''
if [[ -z "$service" ]]; then
  open_terminal
  choose_service
else
  for row in "${services[@]}"; do
    if [[ "${row%%|*}" == "$service" ]]; then
      selected_row=$row
      break
    fi
  done
  [[ -n "$selected_row" ]] || die 'Unknown service. Use --help for available services.'
  if ((!dry_run)); then
    open_terminal
  fi
fi

IFS='|' read -r service service_name service_url service_backend service_handler <<< "$selected_row"
[[ -n "$service_handler" ]] || die "$service_name password reset is pending."
"$service_handler" "$dry_run"
