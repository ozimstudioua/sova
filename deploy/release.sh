#!/usr/bin/env bash
# One command for a release: new version, tests, tag, push, wait for the
# draft the workflow builds, then sign and publish it (publish-release.sh).
#
#   deploy/release.sh            next patch version: 0.3.5 → 0.3.6
#   deploy/release.sh minor      0.3.5 → 0.4.0
#   deploy/release.sh major      0.3.5 → 1.0.0
#   deploy/release.sh 0.4.2      exactly this version
#
# A wrong passphrase is asked for again. If it stops after the push all the
# same, run it again: it offers to finish that release (or `make publish`).
set -euo pipefail
cd "$(dirname "$0")/.."

die() { printf '\033[1;31mError:\033[0m %s\n' "$*" >&2; exit 1; }
say() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }

command -v gh >/dev/null || die "gh is required (sudo apt install gh), then: gh auth login"
gh auth status >/dev/null 2>&1 || die "gh is not logged in: gh auth login"
GO="$(command -v go || echo "$HOME/.local/go/bin/go")"
[[ -x $GO ]] || die "Go not found"

cur="$(tr -d '[:space:]' <VERSION)"
[[ $cur =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]] || die "VERSION holds '$cur'"
ma=${BASH_REMATCH[1]} mi=${BASH_REMATCH[2]} pa=${BASH_REMATCH[3]}
# A release that was built but not signed is finished, not followed by another.
if [[ $(gh release view "v$cur" --json isDraft -q .isDraft 2>/dev/null || true) == true ]]; then
  say "v$cur is built but not published yet."
  read -r -p "Sign and publish it now? [Y/n] " ok </dev/tty
  [[ $ok == [nNнН]* ]] || exec deploy/publish-release.sh "$cur"
fi
case "${1:-patch}" in
  patch) v="$ma.$mi.$((pa + 1))" ;;
  minor) v="$ma.$((mi + 1)).0" ;;
  major) v="$((ma + 1)).0.0" ;;
  *) v="$1" ;;
esac
[[ $v =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "bad version '$v'"
[[ $(printf '%s\n%s\n' "$cur" "$v" | sort -V | tail -1) == "$v" && $v != "$cur" ]] || die "$v is not newer than $cur"
tag="v$v"

# What goes out must be exactly what is committed, on main, up to date.
[[ $(git rev-parse --abbrev-ref HEAD) == main ]] || die "not on main"
[[ -z $(git status --porcelain) ]] || die "uncommitted changes: commit or stash them first"
git rev-parse -q --verify "refs/tags/$tag" >/dev/null && die "tag $tag already exists"
[[ -n $(grep -v '^#' internal/release/keys.txt | awk 'NF') ]] || die "no release key in internal/release/keys.txt"
[[ -f ${SOVA_RELEASE_KEY:-$HOME/.config/sova-release/release.key} ]] || die "the release key file is missing"
say "Fetching origin"
git fetch -q origin main --tags
[[ -z $(git rev-list HEAD..origin/main) ]] || die "origin/main has commits you do not have: git pull first"
git ls-remote --exit-code --tags origin "$tag" >/dev/null 2>&1 && die "tag $tag already exists on GitHub"

echo
say "Release $cur → $v. Commits going out:"
git log --oneline origin/main..HEAD | sed 's/^/    /'
echo
# The list of changes is kept beside the repository, not in it.
changes="${SOVA_NOTES:-../sova-notes}/CHANGES.md"
[[ -f $changes ]] || die "no $changes (SOVA_NOTES=folder to say where)"
next="$(sed -n '/^## Наступна версія$/,/^## [0-9]/p' "$changes" | grep '^- ' || true)"
if [[ -n $next ]]; then
  say "Written in $changes for this release:"
  sed 's/^/    /' <<<"$next"
else
  say "$changes has nothing for this release"
fi
if todo="$(grep '^- [^`].*\[сайт: ТРЕБА' "$changes")"; then
  say "Still to be told on the site:"
  sed 's/^/    /' <<<"$todo"
fi
echo
read -r -p "Continue? [y/N] " ok </dev/tty
[[ $ok == [yYтТ]* ]] || die "stopped"

say "Tests"
"$GO" vet ./...
"$GO" test ./... >/dev/null
(cd web && npm run build >/dev/null) || die "the web build failed"
[[ -z $(git status --porcelain) ]] || die "the build changed committed files: commit them first"

say "Version $v"
echo "$v" >VERSION
# What was gathered for this release gets its number; a new empty list above.
sed -i "s/^## Наступна версія\$/## Наступна версія\n\n## $v — $(date +%F)/" "$changes"
git commit -q -m "Release $v" VERSION
git -C "$(dirname "$changes")" commit -q -m "Release $v" CHANGES.md 2>/dev/null || true
git tag "$tag"
git push -q origin main "$tag"

say "Waiting for the build on GitHub (2–4 minutes)"
sha="$(git rev-parse HEAD)"
run=""
for _ in $(seq 60); do
  run="$(gh run list --workflow release.yml --commit "$sha" --json databaseId -q '.[0].databaseId' 2>/dev/null || true)"
  [[ -n $run ]] && break
  sleep 5
done
[[ -n $run ]] || die "the release workflow did not start; see the Actions tab, then make publish"
gh run watch "$run" --exit-status --interval 10 >/dev/null || die "the build failed: gh run view $run --log-failed"

for _ in $(seq 30); do
  [[ $(gh release view "$tag" --json isDraft -q .isDraft 2>/dev/null) == true ]] && break
  sleep 5
done

exec deploy/publish-release.sh "$v"
