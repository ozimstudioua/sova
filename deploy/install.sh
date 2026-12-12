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
[[ -f "$ENV_FILE" ]] || install -m 0644 "$HERE/sova.env" "$ENV_FILE"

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
systemctl restart sova-panel

port="$(sed -n 's/^SOVA_LISTEN=.*:\([0-9]*\)$/\1/p' "$ENV_FILE" | head -1)"
port="${port:-8888}"

# Wait until the panel answers.
for _ in $(seq 1 30); do
  if curl -ks --max-time 2 "https://127.0.0.1:$port/api/health" >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
done
systemctl is-active --quiet sova-panel || { journalctl -u sova-panel -n 30 --no-pager; die "the panel did not start"; }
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
  printf 'SOVA panel\nlogin: admin\npassword: %s\n' "$pw" > /root/sova-admin.txt
  creds="login: admin   password: $pw   (also saved in /root/sova-admin.txt)"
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
