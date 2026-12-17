#!/usr/bin/env bash
# SOVA installer and updater. Run from the unpacked release folder:
#   sudo ./install.sh
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN=/usr/local/bin/sova
ENV_FILE=/etc/sova/sova.env

# Colours only on a terminal: the panel shows this output as a plain log.
if [[ -t 1 ]]; then
  say() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
  die() { printf '\033[1;31mError:\033[0m %s\n' "$*" >&2; exit 1; }
else
  say() { printf '==> %s\n' "$*"; }
  die() { printf 'Error: %s\n' "$*" >&2; exit 1; }
fi

[[ $EUID -eq 0 ]] || die "run as root: sudo $0"
[[ -d /run/systemd/system ]] || die "systemd is required"
[[ -x "$HERE/sova" ]] || die "sova binary not found next to install.sh"

. /etc/os-release
case "${ID:-}:${VERSION_ID:-}" in
  ubuntu:22.04|ubuntu:24.04|debian:12|debian:13) ;;
  *) [[ "${SOVA_FORCE:-}" == 1 ]] || die "unsupported system ${PRETTY_NAME:-${ID:-unknown}}. Supported: Ubuntu 22.04/24.04, Debian 12/13 (SOVA_FORCE=1 to try anyway)" ;;
esac

arch="$(dpkg --print-architecture)"
bin_arch="$("$HERE/sova" version >/dev/null 2>&1 && echo ok || echo bad)"
[[ "$bin_arch" == ok ]] || die "the sova binary does not run on this machine ($arch): wrong release archive?"

upgrade=0
[[ -x "$BIN" ]] && upgrade=1

say "Service user"
if ! id sova >/dev/null 2>&1; then
  useradd --system --user-group --home-dir /var/lib/sova --shell /usr/sbin/nologin sova
fi
install -d -o sova -g sova -m 0750 /var/lib/sova
install -d -o root -g root -m 0755 /etc/sova
if [[ ! -f "$ENV_FILE" ]]; then
  # The panel's port and the next one, for its apps. Another program may have
  # them already; SOVA_PORT chooses.
  busy() { ss -Hltn "sport = :$1 or sport = :$(($1 + 1))" 2>/dev/null | grep -q .; }
  want="${SOVA_PORT:-8888}"
  [[ $want =~ ^[1-9][0-9]{3,4}$ ]] && ((want >= 1024 && want < 65535)) || die "SOVA_PORT must be a number from 1024 to 65534"
  if [[ -n "${SOVA_PORT:-}" ]]; then
    if busy "$want"; then die "port $want or $((want + 1)) is taken by another program"; fi
  else
    while busy "$want"; do
      want=$((want + 11))
      ((want < 9100)) || die "no free port found for the panel: choose one with SOVA_PORT=..."
    done
    [[ $want == 8888 ]] || say "Port 8888 or 8889 is taken: the panel will use $want"
  fi
  grep -q '^SOVA_LISTEN=' "$HERE/sova.env" || die "release sova.env is missing SOVA_LISTEN"
  sed "s/^SOVA_LISTEN=.*/SOVA_LISTEN=:$want/" "$HERE/sova.env" > "$ENV_FILE.new"
  chmod 0600 "$ENV_FILE.new"
  mv "$ENV_FILE.new" "$ENV_FILE"
elif [[ -f "$ENV_FILE" && ! -L "$ENV_FILE" ]]; then
  chmod o-rwx "$ENV_FILE"
fi

# Retain the previous panel, units and a consistent SQLite snapshot.
# Once the new panel starts it can accept writes. Never rewind those silently.
rollback=""
restore_previous() {
  local rc=$?
  trap - EXIT
  if [[ $rc != 0 && -n "$rollback" ]]; then
    echo "Upgrade stopped. Recovery files: $rollback" >&2
    if [[ $started == 0 ]]; then
      if [[ $saved == 1 ]]; then
        install -m 0755 "$rollback/sova" "$BIN.previous"
        mv -f "$BIN.previous" "$BIN"
        for unit in sova-panel.service sova-agent.service; do
          if [[ -f "$rollback/$unit" ]]; then
            install -m 0644 "$rollback/$unit" "/etc/systemd/system/$unit"
          fi
        done
        systemctl daemon-reload
        systemctl restart sova-agent
      fi
      if [[ $was_active == 1 ]]; then systemctl start sova-panel; fi
    fi
  fi
  exit "$rc"
}
if [[ $upgrade == 1 ]]; then
  data_dir="$(. "$ENV_FILE"; printf '%s' "${SOVA_DATA_DIR:-/var/lib/sova}")"
  mkdir -p /var/backups
  rollback="$(mktemp -d /var/backups/sova-upgrade-XXXXXXXX)"
  say "Recovery directory: $rollback"
  started=0
  saved=0
  was_active=0
  if systemctl is-active --quiet sova-panel; then was_active=1; fi
  trap restore_previous EXIT
  cp -p "$BIN" "$rollback/sova"
  cp -p "$ENV_FILE" "$rollback/sova.env"
  for unit in sova-panel.service sova-agent.service; do
    if [[ -f "/etc/systemd/system/$unit" ]]; then cp -p "/etc/systemd/system/$unit" "$rollback/"; fi
  done
  if [[ $was_active == 1 ]]; then systemctl stop sova-panel; fi
  for file in panel.db panel.db-wal panel.db-journal; do
    if [[ -f "$data_dir/$file" ]]; then cp -p "$data_dir/$file" "$rollback/"; fi
  done
  saved=1
fi

say "Binary"
install -m 0755 "$HERE/sova" "$BIN.new"
mv -f "$BIN.new" "$BIN"

say "Web stack"
"$BIN" setup-stack

say "Panel services"
install -m 0644 "$HERE/systemd/sova-agent.service" /etc/systemd/system/sova-agent.service
install -m 0644 "$HERE/systemd/sova-panel.service" /etc/systemd/system/sova-panel.service
systemctl daemon-reload
systemctl enable --quiet sova-agent sova-panel
systemctl restart sova-agent
started=1
systemctl restart sova-panel

port="$(sed -n 's/^SOVA_LISTEN=.*:\([0-9]*\)$/\1/p' "$ENV_FILE" | head -1)"
port="${port:-8888}"

# Readiness requires the expected panel version, its database and the agent.
expected="$("$BIN" version)"
expected="${expected##* }"
ready=0
for _ in $(seq 1 30); do
  if actual="$(curl -kfsS --max-time 2 "https://127.0.0.1:$port/api/ready" 2>/dev/null)" && [[ -n "$actual" && "$actual" == "$expected" ]]; then
    ready=1
    break
  fi
  sleep 0.5
done
if [[ $ready != 1 ]] || ! systemctl is-active --quiet sova-panel || ! systemctl is-active --quiet sova-agent; then
  journalctl -u sova-panel -u sova-agent -n 30 --no-pager || true
  exit 1
fi
trap - EXIT
# phpMyAdmin and webmail have their own port, the next one by default.
apps="$(sed -n 's/^SOVA_APPS_LISTEN=.*:\([0-9]*\)$/\1/p' "$ENV_FILE" | head -1)"
apps="${apps:-$((port + 1))}"

if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q "Status: active"; then
  say "Opening ports 80, 443, $port and $apps in ufw"
  for p in 80 443 "$port" "$apps"; do ufw allow "$p/tcp" >/dev/null; done
fi

creds=""
admins="$(set -a; . "$ENV_FILE"; "$BIN" admin list)" || die "cannot read the panel's users (sova admin list failed)"
if [[ "$(printf '%s\n' "$admins" | wc -l)" -le 1 ]]; then
  say "First administrator"
  pw="$(set -a; . "$ENV_FILE"; "$BIN" admin create admin | sed -n 's/^password: //p')"
  umask 077
  install -m 0600 /dev/null /root/sova-admin.txt
  printf 'SOVA panel\nlogin: admin\npassword: %s\n' "$pw" > /root/sova-admin.txt
  if [[ $upgrade == 0 ]]; then
    creds="login: admin   password: $pw   (also saved in /root/sova-admin.txt)"
  else
    creds="First administrator credentials saved in /root/sova-admin.txt"
  fi
fi

ips="$(hostname -I 2>/dev/null | tr ' ' '\n' | grep -v ':' | grep -v '^$' || true)"
echo
if [[ $upgrade == 1 ]]; then
  say "Updated: $("$BIN" version)"
else
  say "Installed: $("$BIN" version)"
fi
for ip in $ips; do echo "    https://$ip:$port/"; done
[[ -n "$creds" ]] && echo "    $creds"
echo "    The certificate is self-signed for now: your browser will warn once."
