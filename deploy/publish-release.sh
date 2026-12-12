#!/usr/bin/env bash
# Sign and publish the draft release vVERSION that the release workflow made.
# Runs on the maintainer's computer, where the release key is; needs gh
# (logged in) and Go. Usage: deploy/publish-release.sh [VERSION]
set -euo pipefail
cd "$(dirname "$0")/.."

die() { printf '\033[1;31mError:\033[0m %s\n' "$*" >&2; exit 1; }
say() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }

v="${1:-$(cat VERSION)}"
[[ $v =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "bad version '$v'"
tag="v$v"
command -v gh >/dev/null || die "gh is required (https://cli.github.com), then: gh auth login"
GO="$(command -v go || echo "$HOME/.local/go/bin/go")"

[[ $(gh release view "$tag" --json isDraft -q .isDraft) == true ]] || die "$tag is not a draft release (already published, or the workflow has not finished)"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
say "Downloading the draft $tag"
gh release download "$tag" -D "$tmp" -p SHA256SUMS -p latest -p install.sh -p "sova-$v-linux-*.tar.gz"

say "Checking the files"
(cd "$tmp" && sha256sum -c SHA256SUMS) || die "the archives do not match SHA256SUMS"
[[ $(tr -d '[:space:]' <"$tmp/latest") == "$v" ]] || die "latest does not say $v"
[[ $(awk '{print $2}' "$tmp/SHA256SUMS" | sort | tr '\n' ' ') == "sova-$v-linux-amd64.tar.gz sova-$v-linux-arm64.tar.gz " ]] ||
  die "SHA256SUMS lists unexpected files"
keys="$(grep -v '^#' internal/release/keys.txt | awk 'NF {print $1}' | tr '\n' ' ' | sed 's/ $//')"
grep -qxF "RELEASE_KEYS=\"$keys\"" "$tmp/install.sh" || die "install.sh in the draft does not carry the keys from internal/release/keys.txt"
for a in amd64 arm64; do
  tar -xzOf "$tmp/sova-$v-linux-$a.tar.gz" "sova-$v-linux-$a/sova" >/dev/null || die "cannot read the $a archive"
done

echo
cat "$tmp/SHA256SUMS"
echo
say "Signing SHA256SUMS"
"$GO" run ./cmd/sova-release sign "$tmp/SHA256SUMS"
"$GO" run ./cmd/sova-release verify "$tmp/SHA256SUMS" >/dev/null

say "Publishing $tag"
gh release upload "$tag" "$tmp/SHA256SUMS.sig" --clobber
gh release edit "$tag" --draft=false --latest
say "Done: servers will see $v within the hour"
