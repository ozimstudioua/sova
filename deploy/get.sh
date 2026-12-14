#!/usr/bin/env bash
# SOVA bootstrap installer. On a clean server, as root:
#   curl -fsSL @REPO@/releases/latest/download/install.sh | bash -
#   wget -qO- @REPO@/releases/latest/download/install.sh | bash -
# Releases are GitHub releases of @REPO@ (tag vX.Y.Z).
# Options (environment): SOVA_VERSION=x.y.z  SOVA_FORCE=1 (skip the clean-system check)
# SOVA_PORT=8888 (the panel's port; the next one is for its apps)
#
# Everything runs from main() at the very end, so a download cut short
# executes nothing.

REPO_DEFAULT="@REPO@"
# Ed25519 keys trusted to sign releases (base64, space separated); filled
# in from internal/release/keys.txt when the release is built.
RELEASE_KEYS="@RELEASE_KEYS@"

say() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mWarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[1;31mError:\033[0m %s\n' "$*" >&2; exit 1; }

fetch() { # fetch URL FILE
  if command -v curl >/dev/null; then
    curl -fsSL --retry 3 -o "$2" "$1"
  elif command -v wget >/dev/null; then
    wget -q --tries=3 -O "$2" "$1"
  else
    die "curl or wget is required"
  fi
}

# verify_sig FILE SIG: true when SIG (base64 Ed25519) over FILE was made by
# one of RELEASE_KEYS. OpenSSL 3 is on every supported system.
verify_sig() {
  local file="$1" sig="$2" k dir
  dir="$(dirname "$sig")"
  base64 -d <"$sig" >"$dir/sig.bin" 2>/dev/null || return 1
  [[ $(stat -c %s "$dir/sig.bin") == 64 ]] || return 1
  for k in $RELEASE_KEYS; do
    # SubjectPublicKeyInfo for Ed25519: a fixed 12-byte header, then the key.
    { printf '\x30\x2a\x30\x05\x06\x03\x2b\x65\x70\x03\x21\x00'; printf '%s' "$k" | base64 -d; } >"$dir/key.der" 2>/dev/null || continue
    openssl pkey -pubin -inform DER -in "$dir/key.der" -out "$dir/key.pem" 2>/dev/null || continue
    if openssl pkeyutl -verify -pubin -inkey "$dir/key.pem" -rawin -in "$file" -sigfile "$dir/sig.bin" >/dev/null 2>&1; then
      return 0
    fi
  done
  return 1
}

# Signs of another control panel or of a server already in use. SOVA takes
# over nginx, Apache and PHP-FPM, so it belongs on a clean system.
check_clean() {
  local found=()
  local p
  for p in /usr/local/fastpanel2 /usr/local/fastpanel /usr/local/mgr5 /usr/local/cpanel /usr/local/vesta \
    /usr/local/hestia /usr/local/directadmin /usr/local/ispconfig /www/server/panel /usr/local/CyberCP \
    /opt/psa /usr/local/psa; do
    [[ -e $p ]] && found+=("$p")
  done
  if [[ -d /etc/nginx/sites-enabled ]]; then
    for p in /etc/nginx/sites-enabled/* /etc/nginx/conf.d/*.conf; do
      [[ -e $p && $(basename "$p") != default && $(basename "$p") != sova.conf ]] && found+=("$p")
    done
  fi
  if [[ -d /etc/apache2/sites-enabled ]]; then
    for p in /etc/apache2/sites-enabled/*; do
      [[ -e $p && $(basename "$p") != 000-default.conf ]] && found+=("$p")
    done
  fi
  for p in /var/www/*; do
    [[ -e $p && $(basename "$p") != html ]] && found+=("$p")
  done
  if ((${#found[@]})); then
    warn "this server does not look clean. Found:"
    printf '    %s\n' "${found[@]}" >&2
    if [[ -e /usr/local/fastpanel2/app/db/fastpanel2.db ]]; then
      warn "SOVA can stand beside the panel found here and take its sites over in place (experimental, take a snapshot of the server first): install with SOVA_FORCE=1, then run: sova adopt plan"
    fi
    die "install SOVA on a freshly installed system, or set SOVA_FORCE=1 to continue anyway"
  fi
}

main() {
  set -euo pipefail
  [[ $EUID -eq 0 ]] || die "run as root (sudo -i first)"
  [[ $(uname -s) == Linux ]] || die "Linux is required"
  [[ -d /run/systemd/system ]] || die "systemd is required"
  command -v sha256sum >/dev/null || die "sha256sum is required"
  command -v openssl >/dev/null || die "openssl is required (apt-get install openssl)"
  [[ $RELEASE_KEYS != @* && -n ${RELEASE_KEYS// /} ]] || die "this installer has no release key"

  local repo="${SOVA_REPO:-$REPO_DEFAULT}"
  repo="${repo%/}"
  [[ $repo == https://* ]] || die "no download address: set SOVA_REPO"

  local arch
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) die "unsupported processor $(uname -m): amd64 and arm64 are supported" ;;
  esac

  . /etc/os-release
  case "${ID:-}:${VERSION_ID:-}" in
    ubuntu:22.04 | ubuntu:24.04 | debian:12 | debian:13) ;;
    *) [[ ${SOVA_FORCE:-} == 1 ]] || die "unsupported system ${PRETTY_NAME:-${ID:-unknown}}. Supported: Ubuntu 22.04/24.04, Debian 12/13" ;;
  esac

  if [[ -x /usr/local/bin/sova ]]; then
    say "SOVA is installed ($(/usr/local/bin/sova version)): updating"
  elif [[ ${SOVA_FORCE:-} != 1 ]]; then
    check_clean
  fi

  if ! command -v curl >/dev/null; then
    say "Installing curl"
    DEBIAN_FRONTEND=noninteractive apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl ca-certificates >/dev/null
  fi

  SOVA_TMP="$(mktemp -d)"
  trap 'rm -rf "$SOVA_TMP"' EXIT
  local tmp="$SOVA_TMP"

  local version="${SOVA_VERSION:-}"
  if [[ -z $version ]]; then
    fetch "$repo/releases/latest/download/latest" "$tmp/latest" || die "cannot reach $repo"
    version="$(tr -d '[:space:]' <"$tmp/latest")"
  fi
  [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "bad version '$version'"

  local name="sova-$version-linux-$arch"
  say "Downloading SOVA $version ($arch)"
  local base="$repo/releases/download/v$version"
  fetch "$base/$name.tar.gz" "$tmp/$name.tar.gz" || die "download failed: $base/$name.tar.gz"
  fetch "$base/SHA256SUMS" "$tmp/SHA256SUMS" || die "download failed: SHA256SUMS"
  fetch "$base/SHA256SUMS.sig" "$tmp/SHA256SUMS.sig" || die "the release $version has no signature: refusing to install it"
  verify_sig "$tmp/SHA256SUMS" "$tmp/SHA256SUMS.sig" || die "the release $version is not signed with the project's key: refusing to install it"
  (cd "$tmp" && grep " $name.tar.gz\$" SHA256SUMS | sha256sum -c --quiet -) || die "checksum mismatch: the download is damaged or was tampered with"

  tar -xzf "$tmp/$name.tar.gz" --no-same-owner -C "$tmp"
  "$tmp/$name/install.sh"
}

main "$@"
