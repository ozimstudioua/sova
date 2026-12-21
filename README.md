# SOVA — server control panel

Working name; the product name lives in `internal/buildinfo` and `web/src` (wordmark).

SOVA is free, with no limits on servers, sites or users, no licence keys and no
account to create. It does not depend on any site of ours: a panel keeps
working whatever happens to this project's servers.

SOVA безкоштовна: без обмежень на сервери, сайти й користувачів, без ключів
активації й реєстрації. Панель не залежить від жодного нашого сайту.

Those who pay for support get a code that removes the small "runs on SOVA" link from
a rebranded panel. It is checked on the server itself and unlocks nothing else.

## Support the project · Підтримати проєкт

SOVA is free and open source. If it saves you time, you can help it grow:

- **Monobank jar · Банка Monobank:** [send.monobank.ua/jar/AFPy7sJZvx](https://send.monobank.ua/jar/AFPy7sJZvx),
  card · картка банки `4874 1000 2353 5357`
- **USDT (TRON, TRC-20):** `TTYP7UeqtrLKqQHgNddJuasa54S3XzdgPY`
  (USDT only, on the TRON network; other coins or networks are lost)

Якщо SOVA вам допомагає, підтримайте розробку: банка Monobank (будь-якою карткою
за посиланням) або USDT у мережі TRON (TRC-20) на адресу вище, лише USDT і лише
в мережі TRON.

Help, setting a server up, moving sites from another panel or host, and looking
after servers are available on request: [write in Telegram](https://t.me/sovaping_bot).

Допомога, встановлення сервера «під ключ», перенесення сайтів з іншої панелі чи
хостингу й обслуговування серверів — за домовленістю, [пишіть у Telegram](https://t.me/sovaping_bot).

## Contact · Зв'язок

- **Telegram:** [@sovaping_bot](https://t.me/sovaping_bot): questions, services, partnership
- **Bugs and ideas:** [GitHub Issues](https://github.com/ozimstudioua/sova/issues)
- **Security problems:** please write privately to [@sovaping_bot](https://t.me/sovaping_bot), not in a public issue

## License · Ліцензія

SOVA is free software under the [GNU Affero General Public License v3.0](LICENSE):
use it, study it, change it and share it. If you run a changed SOVA for others
(for example as a hosting service), you must offer them your changed source under
the same licence. For other terms (a white-label panel for a hosting company,
a closed fork), [write in Telegram](https://t.me/sovaping_bot).

SOVA — вільне програмне забезпечення за ліцензією AGPL-3.0: користуйтеся,
вивчайте, змінюйте й поширюйте. Хто надає змінену SOVA іншим як послугу (наприклад,
хостинг), мусить відкрити свої зміни під тією ж ліцензією. Інші умови (панель під
брендом хостингу, закрита версія) — за домовленістю в [Telegram](https://t.me/sovaping_bot).

## Architecture

```
browser ──HTTPS──> sova serve (user "sova", systemd sandbox, SQLite in /var/lib/sova)
                       │  JSON over /run/sova/agent.sock (root:sova 0660, SO_PEERCRED check)
                       ▼
                   sova agent (root): a fixed set of typed actions, no shell, no raw paths
```

One static Go binary (`CGO_ENABLED=0`, amd64 + arm64) with the Svelte UI embedded.

## Develop

```bash
make test                      # go vet + unit tests
cd web && npm run dev          # UI with hot reload, proxies /api to 127.0.0.1:28471
SOVA_INSECURE_HTTP=1 SOVA_LISTEN=127.0.0.1:28471 SOVA_DATA_DIR=/tmp/sova \
  SOVA_AGENT_SOCKET=/tmp/sova/agent.sock go run ./cmd/sova serve
```

## Release and install

```bash
make dist                      # dist/sova-VERSION-linux-{amd64,arm64}.tar.gz
make deploy-vm                 # build and install on the local test VM (ssh :2222)
```

Releases are built by GitHub Actions (`.github/workflows/release.yml`): bump `VERSION`,
commit, then push a tag `vVERSION` (`git tag v0.1.1 && git push origin main v0.1.1`).
The workflow tests, builds both architectures and creates a **draft** release with the
archives, `SHA256SUMS`, `install.sh` and `latest`. The maintainer then runs `make publish`,
which checks the draft, signs `SHA256SUMS` with the release key and publishes it.

Releases are signed. `SHA256SUMS.sig` is an Ed25519 signature made with a key that never
leaves the maintainer's computer; the public keys are in `internal/release/keys.txt`,
compiled into `sova` and written into `install.sh`. Updates and the installer refuse a
release whose signature does not verify, so a release swapped on GitHub, or published from
a taken-over account, does not install. Releases before 0.3.5 are not signed and can no
longer be installed by the installer.

On a clean server, as root (running it again updates):

```bash
curl -fsSL https://github.com/ozimstudioua/sova/releases/latest/download/install.sh | bash -
```

The bootstrap script checks the system is clean (no other panel, no existing sites;
`SOVA_FORCE=1` overrides), downloads the archive for the CPU, verifies the signature of
`SHA256SUMS` (with OpenSSL) and the archive against it, and runs `install.sh` from it. `SOVA_VERSION=x.y.z` pins a version.
An unpacked archive can also be installed directly with `sudo ./install.sh`.
Supported: Ubuntu 22.04/24.04, Debian 12/13. Panel: `https://SERVER:8888/`.

### Updates

The panel checks the latest release hourly; administrators see "available" in the footer
and update from **Server → Updates** (optionally automatically, 03:00–06:00 server time,
when no task is running). The agent starts `sova update VERSION` as a transient unit
`sova-update` (log in `/var/log/sova-update.log`), since install.sh restarts the agent and
the panel. From the shell: `sova update` (latest), `sova update --check`, `sova update 0.1.2`.
`SOVA_REPO` in `/etc/sova/sova.env` points a server at another repository (fork, mirror); its
releases must be signed with a key the server's build trusts, so a fork builds with its own `keys.txt`.

## SSL

Let's Encrypt via ACME (`golang.org/x/crypto/acme`): HTTP-01 (automatic, renews 30 days
before expiry), DNS-01 with TXT records the owner adds (needed for wildcards), or an
uploaded certificate. The agent creates the private key and keeps it root-only in
`/etc/sova/ssl/site-<id>/`; the panel never stores it. Before asking the CA, the panel
checks that every name really reaches this server, so DNS mistakes do not use up
Let's Encrypt's failed-validation limit. The HTTP-01 precheck connects to public addresses
on ports 80 and 443. Redirects must preserve the challenge path and have no query string.
Use DNS-01 for private sites.

| Variable (in `/etc/sova/sova.env`) | Default |
|---|---|
| `SOVA_ACME_DIRECTORY` | Let's Encrypt production; staging is `https://acme-staging-v02.api.letsencrypt.org/directory` |
| `SOVA_ACME_CA_FILE` | none; a test CA's root (Pebble) |
| `SOVA_DNS_RESOLVERS` | `1.1.1.1:53,8.8.8.8:53`, used to check DNS-01 records |
| `SOVA_MODULES_URL` | `https://sova.biz.ua`; where paid modules are bought and downloaded |

## DNS

Optional authoritative DNS on BIND 9 (installed from the DNS page): zones and records live
in the panel's database, the agent writes each zone file whole, checks it with
`named-checkzone`/`named-checkconf`, rolls back on failure and reloads with `rndc`.
Recursion is off, the version is hidden, transfers go only to configured secondaries.
New zones get NS (default `ns1`/`ns2` inside the zone, with glue addresses), A/AAAA and `www`.
A new site can publish itself in DNS. When a domain's zone is served here, DNS-01
certificates (wildcards included) are issued and renewed without manual TXT records.

Zone files: `/etc/bind/sova/zones/<zone>.db`, stanzas in `<zone>.conf`, index `zones.conf`.

**Import** (zone page → Import): paste a zone file in BIND format, take a zone transfer (AXFR) from the old
server, or let the panel ask the domain's current name servers about common names (www, mail, DKIM selectors,
SRV, wildcard). The preview lists what will be added and what was skipped; records can be added to the zone or
replace its own (this server's NS stay). New zones can start with "copy from current DNS".

**DNSSEC** (zone page): BIND signs the zone itself (`dnssec-policy default`: one ECDSA P-256 key, inline
signing); the page shows the DS record and DNSKEY to give the registrar. Signed zones live in
`/var/lib/bind/sova/<zone>.db` (BIND writes the signed copy beside it), keys in `/var/lib/bind/sova/keys`.
Turning it off first switches to `dnssec-policy insecure`, so a DS still at the registrar does not break the
domain; "finish" stops signing. Server moves carry the keys, so the DS stays valid.

## Databases

MariaDB (MySQL-compatible) and PostgreSQL from the distribution, installed from the
Databases page. The agent manages them as the superuser over the local socket
(`mariadb` as root, `psql` as postgres) with SQL on stdin, so passwords never appear in
process lists; the panel generates a password when none is given, shows it once and does
not store it. Names already present on the server are refused, so the panel never takes
over accounts it did not create. PostgreSQL databases are closed to other roles
(`REVOKE CONNECT FROM PUBLIC`).

A server that already runs Oracle's MySQL 8 keeps it: the panel works with that server
(`mysql`, signed in through the socket, `/root/.my.cnf` or `/etc/mysql/debian.cnf`) and
does not install MariaDB, which would remove it. More generally, the agent simulates every
package change first and stops if it would take a MySQL, MariaDB or PostgreSQL server away.

**Importing SQL** (the upload button of a database): a dump from the user's computer, sent in 8 MB pieces
that go on after a broken connection, or a file of a site owner on the server; plain, gzip, bzip2, zip, and
`pg_dump -Fc` for PostgreSQL. The dump streams through the agent, so its size costs no memory. It is foreign,
so it is never loaded by the superuser: a throw-away account with rights on this one database does it, in the
client's sandbox (`--sandbox`, `\restrict`) and under a uid that owns nothing. On the way the agent leaves out
what belongs to the old server: `CREATE DATABASE`/`USE`, definers, owners and grants, GTID lines, collations
this server does not know. Either the whole dump gets in or the database stays as it was: PostgreSQL loads in
one transaction, MySQL is dumped first (`/var/lib/sova-agent/imports`) and put back after a failure, a cancel
or a restart of the agent. Uploads nobody imported are removed after 24 hours.

**Exporting** sends a gzipped SQL dump to the browser while it is made; nothing is written to the disk. A dump
that fails half way breaks the connection, so a part is never saved as a whole file.

**Access from other computers** is off until an administrator turns it on for a database server, which restarts
to listen on every address. Each database then has its own list of addresses (single ones, or IPv4 networks up
to /24). Three things hold the door: an nftables table `inet sova_db` drops everybody else whether the panel's
firewall is on or not; MySQL gets an account `user@address` with the same password (PostgreSQL: `hostssl` lines
in `pg_hba.conf`); and TLS is required. Databases in the trash and those of switched off users lose the access.
A server that listened to the world before the panel came keeps doing so, and accounts made by hand are never
touched. Turning it off puts the server back on localhost.

**Shared access to a site**: its owner makes a one-time link (valid 7 days) on the Access tab. Whoever opens it
gets a login of their own, or uses the one they have. State, traffic, logs and history are always seen; files
(with Git deploys) and the site's databases (export and import) are allowed separately. An account made by an
invitation can call only the routes listed in `internal/panel/share.go`, so anything new is closed to guests until
it is opened there. File operations run confined to the site's folder; links do not lead out of it. One thing
this cannot separate: PHP of all sites of one owner runs as one account, so whoever may edit the code of one
site can reach its neighbours. The panel warns about it; a separate owner solves it.

**Virus check** (New files page) runs ClamAV, an add-on, over one owner's files at a time, by hand or at night.
`clamscan` runs as that owner with the lowest priority, follows no links, and is the first to go when memory
runs out; it is not started with less than 1.4 GB free. Findings are never deleted without a person.

phpMyAdmin (distribution package) runs in its own PHP-FPM pool as `sova-pma`, behind nginx
on `127.0.0.1:8890`, and is reachable only through the panel at `/phpmyadmin/` after
signing in; the panel's session cookie is not passed to it.

phpMyAdmin and webmail (Roundcube) are served on the panel's **apps port**, the panel's port + 1
(8889; `SOVA_APPS_LISTEN` to change it), which has no API. A browser treats it as another origin, so a
script that gets into either of them (a malicious mail exploiting a Roundcube bug, say) cannot use the
signed-in administrator's session against the panel. `/phpmyadmin/` and `/webmail/` on the panel's port
redirect there; the firewall's SOVA rule opens both ports.

When the panel runs on a custom domain managed by SOVA, the apps port uses
that site's certificate and picks up renewals automatically. Set up HTTPS
for the panel site under **Sites → SSL**. An explicit `SOVA_TLS_CERT`
configuration takes precedence.

## Optional diagnostics

Both modules require panel 0.3.97 or later. Install them under **Modules**.
Administrators have access after activation. Enable each module independently
in a hosting plan or a user's settings. Guest invitations do not grant access.

**SOVA DB Doctor** opens inside **Databases**. Select the stethoscope beside a
database or use **DB Doctor** and select a database in the report. Refresh to
take a new read-only sample. The report checks lock waits, active connections,
the 100 largest tables and up to 500 indexes. Review index suggestions against
real query plans before making changes. When available, the 12 slowest statement
groups by mean duration are identified by digest or query ID. MySQL and MariaDB
need Performance Schema with statement digests, PostgreSQL needs pg_stat_statements
in the public schema. Administrators can see active queries grouped by linked site
on the selected engine. This is a point-in-time count.

**SOVA Site Audit** opens from Hosting or a site's overview. Choose a public
starting path and up to 10, 30 or 60 pages. The crawler checks local HTML,
indexing directives, robots.txt, sitemap XML, forms, internal links and up to
30 assets. It uses the server's own web listener and excludes external sites.
The report marks incomplete samples. The crawler has 35 seconds and reads up
to 1 MiB per response.

Browser checks require a sandbox-capable system Chromium or Google Chrome.
The agent starts an isolated, temporary systemd service with a private network.
It replays the starting page and up to 4 MiB of captured resources at 390 and
1366 pixels. A CSS selector can specify a button to click and another selector
the element expected to become visible. External assets, API calls and submissions
cannot reach a live server during replay. Dynamic pages may therefore look or
behave differently. Use the screenshots to compare successive runs with the
same starting path and selectors. The panel stores the latest report and the
previous pair of screenshots per account and site. Weekly checks are opt-in
and use the account's site notification preferences.

For optional AI advice, select **Connect AI**. Enter an OpenAI or Anthropic
API key, list the models and save your choice. Accounts with access to a
configured SOVA AI (0.2.19+) can instead copy its key and model once. Site
Audit keeps its own copy on the server. Remove or replace it separately.
Only **Analyze** or **Analyze again** sends a request billed by the provider.
Weekly checks never do. The model receives finding codes, numeric measurements
and page references. The panel restores local paths after the answer arrives.
The next successful scan replaces the report and its advice.

## Files, SFTP and cron

The file manager works on `/var/www/<owner>/data`. Every operation runs in a short-lived
`sova fsop` process started by the agent with the owner's uid/gid, and every path is opened
through an `os.Root`, so neither `../` nor symlinks can reach outside the folder. Uploads and
downloads stream through the agent socket without size limits in memory.

SSH access per owner: off, SFTP only (chrooted to `/var/www/<owner>`, starting in
`data/www`, managed by `/etc/ssh/sshd_config.d/90-sova.conf`), or a shell (admins only).
Keys live in root-owned `/etc/sova/ssh-keys/<owner>`; passwords are set with `chpasswd`
and never stored by the panel.

Cron jobs are kept in the panel and written as each owner's whole crontab (`MAILTO=""`);
"Run now" executes a job as the owner with a one-minute limit and shows its output.

Administrators can sign in as a regular user from the Users page; a banner leads back,
and the audit log records actions as `admin → user`.

## Deploys from Git

A site's **Git** tab ties a folder under `www/` to a branch of a repository (SSH with a per-site deploy key
the panel makes, or HTTPS, with a token if private). A deploy fetches the branch and resets the folder to
it (`git reset --hard`: tracked files are replaced, untracked ones such as uploads and `.env` stay), then
runs the commands given (composer, npm, migrations) with `bash -eo pipefail`. Everything runs as the
site's owner through `systemd-run` in the owner's slice, under its CPU and memory limits; `HOME` is
`data/.home`, keys are in `data/.ssh`. A deploy starts from the button or from a push webhook at
`/hooks/git/<site>/<secret>` (GitHub, GitLab, Gitea; other branches are ignored). The output is in the
site's history; Telegram tells the owner how it went.

## Site logs

The **Logs** tab follows a log live (new lines every two seconds), searches it and shows errors only;
4xx/5xx requests and PHP and server errors are highlighted.

## File watch

Every five minutes the agent lists files in owners' `data/` born or changed since the last scan (birth
and change times from `statx`, which owners cannot set) that can run code: PHP, scripts, ELF programs,
`.htaccess`, `.user.ini`, and PHP code inside images. Extensions and folders can be excluded server-wide
and by each user for their own sites. The owner and administrators get a Telegram message and mark
files as theirs there or on the **New files** page. What a Git deploy brings into its folder is recorded
as reviewed. WordPress, its plugins, themes and translations update themselves: each such file is compared
with what wordpress.org published for that version (for this the agent asks wordpress.org by plugin or theme
name), and an identical one is recorded as reviewed.

Administrators choose whose files are watched, and whether the server's own files are: what starts by
itself (cron, systemd units, init scripts), sudoers, sshd, PAM, `authorized_keys` of root and `/home`
users, `ld.so.preload`, shell start-up files, programs in `/usr/local`, and programs, scripts and PHP in
`/tmp`, `/var/tmp` and `/dev/shm`; also new accounts that can sign in, new uid-0 accounts and new
members of sudo, wheel and root. Files a package owns, written while dpkg was working, are left out, and
so are files the agent wrote itself (it records them in `/etc/sova/agent-own.json`). Smarty's compiled
templates (`templates_c`) are excluded by default.

## Telegram

An administrator gives the panel a bot token from @BotFather (Profile → Telegram). The panel polls
Telegram, so no public address is needed for it. Each user links their chat with a one-time link from
their profile and picks which notifications they get: sign-ins from new addresses, new files, deploys,
server issues appearing and clearing (failed services, disk, memory), backups, failed SSL renewals and
releases. The bot shows status, sites, SSL, new files, and for administrators backups, services and
each owner's PHP load; it changes nothing on the server except marking new files as reviewed.

## Quick search

Ctrl+K (or `/`) finds sites and their tabs, databases, DNS zones, mail domains and mailboxes, FTP
accounts, cron jobs, owners, and for administrators users, plans, backup plans and services.

## FTP

Pure-FTPd with virtual accounts, installed from the FTP page. Each account works as a site owner's Linux
user and is locked (chroot) into a folder of that owner's `data`; logins with Linux or PAM passwords are
off. Explicit TLS (FTPS) with a self-signed certificate, passive ports 30000–30999; the firewall opens
21 and the passive range. Accounts move with their owner when a server is moved.

## Add-ons

Server → Add-ons installs and removes common software with one click: Git, Composer, WP-CLI (download
checked against its SHA-512), Node.js from the distribution or NodeSource 20/22/24 (one at a time),
Redis, Memcached, ImageMagick, FFmpeg, image optimisers, ClamAV, Supervisor, Python pip/venv and small
tools. Removing is refused when apt would also take away a package installed on purpose, and Redis is
kept while the mail server uses it.

## Hosting plans

An administrator makes plans (sites, databases, FTP accounts, mail domains, mailboxes, DNS zones, cron
jobs, disk) and gives one to each user; empty means no limit, administrators are never limited. The
panel refuses a new item past a limit. Disk use (files, mail, databases) is measured every 30 minutes; past the
disk limit new sites, databases and file-manager writes are refused. The file manager reserves
space against the owner's plan for uploads, edits, copies and archives, including writes by
invited users. Replacing a file counts the entire new file until the next disk measurement.
The file manager also checks for 512 MiB of free space beyond the data being written.
When the filesystem with
`/var/www` has user quotas on (`usrquota`), each owner also gets a hard filesystem quota, so the limit
holds for FTP, SFTP and PHP too.

A plan can name the traffic of a month as well. Nginx writes a second log for each site, a time and two sizes
a request and nothing about the visitor, into `/var/log/sova-traffic`, where owners cannot reach it. The panel
adds it up every ten minutes and keeps the sums by day for two years. At 80% and 100% of the plan the client is
told, at 100% the administrators too; the sites are not switched off.

A plan also caps the PHP of each site: memory per process, PHP processes, seconds per request and upload
size (empty: 512 MB, 10, 300 s and 256 MB). Users cannot raise their sites' settings
(`memory_limit`, `pm.max_children`, `max_execution_time`, `upload_max_filesize`, `post_max_size`,
`max_input_time`, nginx's body size) past them; administrators can. Memory × processes is the most RAM a
site's PHP can take.

A plan can also limit CPU (100% = one core) and memory. Each site owner runs its own PHP-FPM master per
PHP version (`sova-php<version>-<owner>.service`, pools in `/etc/sova/php/<owner>/`), in its own
slice `sova-<owner>.slice` that carries the limits: all of the owner's sites share them. The owner's
logins (SSH, SFTP, and cron, which then registers its jobs with logind) get the same limits in
`user-<uid>.slice`, as a separate budget. Past the memory limit the kernel stops the heaviest process.

A user who is not an administrator can take a domain (site, alias, DNS zone, mail domain) only when no
one else holds it, a domain above it or one under it, and never a public suffix (`com.ua`, `pp.ua`):
subdomains of another user's or an administrator's domain are for an administrator to create.

## Backups

Page **Backups**: plans (daily / weekly / manual, server time, keep N copies) back up site files (`tar.gz` of
`www/<domain>`) and databases (`mariadb-dump --single-transaction` gzipped, `pg_dump -Fc`). Runs are made in
`/var/backups/sova/<run>/` (root, 0700) and then pushed to the plan's storage:

- **Local disk** — kept in `/var/backups/sova`.
- **SFTP** — password and/or private key; the server's host key is shown once for confirmation and pinned.
- **S3-compatible** — AWS, Backblaze B2, Wasabi, R2, MinIO (path-style option). Own SigV4 signer; archives over 256 MB are uploaded in parts (multipart), no size limit.
- **Google Drive, Dropbox** — each user signs in to their own account; uploads go in pieces and resume after a
  failure. The panel needs no domain or redirect address: Google shows a page where the user enters a code from
  the panel (device flow), Dropbox shows a code to paste (PKCE). The administrator registers one app at each
  service once (the Backups page has the steps). The apps see only the files SOVA made: the `drive.file` scope,
  a Dropbox app folder. A Google app left in "Testing" loses access every 7 days: publish it.

**Clients** have the page too. They see in the administrators' runs the archives that were theirs when the run
was made (each item remembers its owner), and nothing else of the run; they can download them, and restore them
while the site, database or mail domain is still theirs. They make their own copies into storages of their own
or, as far as the administrator allows, onto the server's disk, where the copies count towards their plan.
Their tasks have a queue of their own. Storages set by clients may be on the internet only: private
addresses and this server are refused when connecting. Every archive's SHA-256 is kept, and a restore takes
only the very file the server made. PostgreSQL databases are restored by administrators.

**Password** (per plan, optional): every archive is encrypted with [age](https://age-encryption.org)
(scrypt passphrase, ChaCha20-Poly1305) right after it is made, before it leaves the server; files get `.age`.
Each run keeps the password it was made with, so changing the plan's password does not break older restores.
The panel restores and downloads them decrypted (or as `.age`). Without the panel:
`sova backup-decrypt FILE.age` (asks for the password, or `SOVA_BACKUP_PASSWORD`) or `age -d -o out FILE.age`.

Storages are tested (write + delete a file) before saving. Restore of a site extracts as the site owner next to
the site folder and swaps folders only after success; a database restore needs the database to exist.
Backup tasks run in their own queue so long archives never block site work.

### Pulling from another server

**Source servers** (Backups page) are other machines reached over SSH (password, own key, or a key the
panel makes; the host key is pinned on first connection; `sudo -n` for users other than root). A plan
with a source backs up that server instead of this one: chosen folders as tar archives (with tar
exclusion patterns), and all or chosen MySQL/MariaDB and PostgreSQL databases as dumps, made over there
and streamed into a run here, then kept in any storage with the plan's schedule, retention and password.
The other server needs only SSH, tar, gzip and the dump tools. Such copies are downloaded, not restored
by the panel.

## Mail certificate

Mail has one certificate, for the mail server's name (mail.example.com), which every mail client
connects to. In Mail settings an administrator can choose the main domain's certificate: when it is a
Let's Encrypt certificate of the parent domain (example.com), the panel adds the mail server's name to
it and reissues it; mail keeps its self-signed certificate until the new one is installed, and follows
every renewal. An uploaded certificate reloads mail too, and removing it moves mail back to the
self-signed one first.

## Outgoing mail

Many providers block outgoing port 25; the Mail page says so when other mail servers cannot be reached
from this one. Mail settings can then send all outgoing mail through a relay, with TLS required and the sign-in kept in
a root-only file. SendPulse, Brevo, SMTP2GO, Mailgun (US, EU), SendGrid, Postmark and Amazon SES are
built in: choosing one fills in its server and port (2525; SES 2587, open where 25, 587 and 465 are
blocked) and shows where its dashboard keeps the SMTP login and which DNS records verify the domain.
Any other SMTP server can be entered by hand.

## Firewall

Admin page **Firewall**: one nftables table `inet sova` (input chain) that lives beside fail2ban/Docker tables.
Policy "block all but allowed" or "allow all but blocked"; ordered rules (allow/block, TCP/UDP/both/ICMP/any,
ports and ranges, source IP/CIDR v4/v6) with hit counters. Turning it on seeds SSH (port from `sshd -T`), the
panel port, 80/443, UDP 443, ping and DNS (if installed).

Safety: the panel refuses rules that would cut the admin's current address off the panel port (and asks before
cutting SSH); every change is rolled back by the agent after 90 s unless the browser confirms it. Rules are saved
in `/etc/sova/firewall.nft` and loaded by `sova-firewall.service` before the network comes up. Refuses to turn on
while ufw or firewalld is active.

Fail2Ban (one click): sshd jail (5 failures / 10 min → 1 h) and recidive (→ 1 week), nftables actions; the
admin's address at install time goes into `ignoreip`. Banned addresses are listed with an unblock button.

## Moving a server

Admin page **Move server**. On the old server: "Create key" gives a one-day key
(`sova1.` + base64 of the panel URL, a random token and the SHA-256 of the panel's TLS certificate).
On the new server: paste the key (optionally another address for the old one) → the panel fetches the
inventory, shows what exists and what conflicts, and moves the chosen sites, databases and DNS zones:

- sites with their settings, aliases, files (`www/<domain>`), SSL certificate (Let's Encrypt keeps renewing here),
  owner account with the same Linux password hash, SFTP/SSH mode and keys, cron jobs, and the linked panel account
  (same password hash and 2FA);
- databases with the same user names and password hashes (MariaDB `IDENTIFIED VIA … USING`, PostgreSQL SCRAM),
  MariaDB/PostgreSQL installed first when missing;
- DNS zones (BIND installed when missing), the old server's IP replaced with the new one's.

The new server pins the old one's certificate, so the key works only against that server. Endpoints on the old
server (`/api/migrate/source/*`) take the token only, are read-only, and 20 wrong tokens revoke the key.
Items already moved are skipped when a move is run again. Only `www/<domain>` of each site moves, not other
files in the owner's home.

## Sites and paths

| What | Where |
|---|---|
| Owner's home | `/var/www/<owner>` (owner: `example_com_usr` by default) |
| Site files | `/var/www/<owner>/data/www/<domain>` |
| Logs | `/var/www/<owner>/data/logs/<domain>-{frontend,backend}.{access,error}.log`, `<domain>-php.error.log` |
| Temp and sessions | `/var/www/<owner>/data/tmp` |
| nginx / Apache configs | `/etc/nginx/sova-sites/<owner>/<domain>.conf`, `/etc/apache2/sova-sites/…` |
| PHP-FPM pool | `/etc/php/<version>/fpm/pool.d/sova-site-<id>.conf` |

Site modes: PHP-FPM (nginx → PHP-FPM), Apache (nginx → Apache on 127.0.0.1:81 → PHP-FPM, for
`.htaccess`), static, reverse proxy to a local port. Each site has its own PHP-FPM pool running
as its owner with `open_basedir`; every change is tested (`nginx -t`, `apache2ctl -t`,
`php-fpm -t`) and rolled back if a test fails.

Replacing another panel on the same server (experimental; take a snapshot of the server first): install SOVA beside it
with `SOVA_FORCE=1` (a free port is chosen, or set `SOVA_PORT`), then as root `sova adopt plan`
(changes nothing), `sova adopt run [--check URL]...` and, if needed, `sova adopt back`. Sites, certificates and
owners are taken over in place; files, permissions, sign-in, cron, mail, the database server and other programs stay
as they are. Give `--check` the addresses that matter beside the front pages, such as a protected folder.

Recovery from the console: `sudo sova admin passwd admin`, `sudo sova admin reset-2fa admin`.
