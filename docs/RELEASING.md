# Releasing SOVA

Every release is signed with the project's Ed25519 key. Servers (`sova update`, automatic
night updates) and the installer accept only a `SHA256SUMS` whose `SHA256SUMS.sig`
verifies against a key listed in `internal/release/keys.txt`.

## Once: the release key

```bash
go run ./cmd/sova-release keygen
```

asks for a passphrase (12 characters or more), writes the private key, encrypted, to
`~/.config/sova-release/release.key` and adds the public key to
`internal/release/keys.txt`. Commit `keys.txt`. The first release made after that
carries the key; servers verify every later update with it.

Keep a copy of `release.key` and the passphrase offline (a USB stick, a password manager).
Lose both and no server will accept a new release until each one is updated by hand
with a build carrying a new key.

## Each release

On the computer with the key, with everything committed on `main`:

```bash
make ship            # next patch version, 0.3.5 → 0.3.6
make ship V=minor    # 0.3.5 → 0.4.0
make ship V=0.4.2    # exactly this version
```

`deploy/release.sh` checks the tree is clean and up to date with `origin`, shows the
commits going out and asks to continue, runs the tests and the web build, commits the
new `VERSION`, tags and pushes, waits for the workflow, then runs `make publish` (it
asks for the key's passphrase). If it stops after the push, fix the cause and finish
with `make publish`.

What each version brings, and whether the product site says so, is in
[CHANGES.md](CHANGES.md): the script shows the list for this release and puts the
number and date over it.

The same steps by hand:

1. Bump `VERSION`, commit, tag and push: `git tag vX.Y.Z && git push origin main vX.Y.Z`.
2. Wait for the workflow: it tests, builds and creates the release as a **draft**. Servers
   cannot see a draft.
3. On the computer with the key (needs [gh](https://cli.github.com), logged in with
   `gh auth login`):

   ```bash
   make publish
   ```

   It downloads the draft, checks the archives against `SHA256SUMS`, that `install.sh`
   carries the keys from `keys.txt` and that `latest` names the version, shows
   `SHA256SUMS`, asks for the key's passphrase, signs, uploads `SHA256SUMS.sig` and
   publishes the release as the latest. Servers see it within an hour.

## A new key

To replace a key (lost passphrase, a leak, a new maintainer): add the new public key to
`keys.txt` next to the old one, release a version signed with the **old** key, then remove
the old key from `keys.txt` and sign the following releases with the new one. If the old
key leaked, do this at once; anyone holding it can sign releases until servers run a
version that no longer trusts it.

## What the signature does not cover

The very first install starts with `curl … install.sh | bash -`, and that script comes
from GitHub unsigned: whoever controls the repository can change it for new installs.
Installed servers are not affected: they update only to releases signed with the key.
