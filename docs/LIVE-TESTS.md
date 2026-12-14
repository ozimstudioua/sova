# Checks that need a real server

Everything here was built and tested on the local VirtualBox VM, but these
points depend on a public IP, real DNS or real CAs. Run them on a VPS before
the first release. Tick them off and note the date and OS.

## Before you start

- A VPS with a public IPv4 (and IPv6 if possible), clean Ubuntu 24.04.
- Two test domains (or subdomains) whose A/AAAA records point at the VPS,
  and one more that does NOT point at it yet.
- Start with the Let's Encrypt **staging** CA, so failures do not count
  against real rate limits: put
  `SOVA_ACME_DIRECTORY=https://acme-staging-v02.api.letsencrypt.org/directory`
  into `/etc/sova/sova.env` and `systemctl restart sova-panel`.
  Remove the line for the final production check. Staging and production
  accounts are separate: the panel keeps one account key per CA.

## Installer (stage 2)

- [x] One-line install from GitHub releases (2026-12-10, Debian 13).
- [ ] Same on Debian 12, Ubuntu 22.04 and on an arm64 VPS.
- [ ] Ubuntu 22.04 ships nginx 1.18: no `ssl_reject_handshake`, the panel uses
      a self-signed fallback certificate for unknown names. Check `nginx -t`,
      and that an unknown name over HTTPS gets that certificate, not a site's.
- [ ] Ports 80/443/8888 are reachable from outside (provider firewall too).

## Compatibility with other panels' layout (stage 2)

- [ ] On a server of another panel with the same layout, compare the log file names with ours:
      `/var/www/<owner>/data/logs/<domain>-frontend.access.log`,
      `-frontend.error.log`, `-backend.access.log`, `-backend.error.log`.
- [ ] Compare owner names (`example_com_usr`), the `data/www/<domain>` and
      `data/tmp` layout, and where PHP sessions are kept.
- [ ] Try moving a site's files from such a server into the same paths here.

## SSL (stage 3)

Tested on the VM with Pebble (Let's Encrypt's test CA): HTTP-01 for two names,
wildcard via manual DNS-01, automatic renewal, custom certificates, HTTPS
redirect, HSTS. Still to check against the real CA:

- [ ] HTTP-01 for `domain` + `www.domain` (staging, then production).
- [ ] The pre-check: request a certificate for the domain that does not point
      at the VPS and check the message names it and its current IP.
- [ ] Pre-check through NAT: on some providers a server cannot reach its own
      public IP (no hairpin). If the pre-check fails while the domain is right,
      the pre-check needs a fallback (compare DNS answers with local IPs).
- [ ] IPv6: a domain with only an AAAA record, and one whose AAAA points
      elsewhere (Let's Encrypt prefers IPv6 and fails if it is wrong).
- [ ] Wildcard via DNS-01 with a real DNS provider; the panel checks TXT
      records through 1.1.1.1 and 8.8.8.8 (`SOVA_DNS_RESOLVERS`).
- [ ] Finalize against Boulder: the code survives a finalize response without
      a Location header (Pebble does that); confirm the normal path works too.
- [ ] Renewal over real time: set `not_after` 10 days ahead in
      `/var/lib/sova/panel.db` (as user sova) and restart the panel; within a
      minute a `ssl.renew` task runs and the served serial number changes.
- [ ] SSL Labs test (https://www.ssllabs.com/ssltest/) on a site: expect A,
      TLS 1.2/1.3 only.
- [ ] HTTP/2 is negotiated (`curl -I --http2 https://domain`).
- [ ] A PHP site behind Apache sees `$_SERVER['HTTPS'] == 'on'` over HTTPS
      (WordPress must not loop on redirects).

## DNS (stage 4)

Tested on the VM: BIND install, zones from template, every record type,
validation, site → zone records, user permissions, zone removal, and a
wildcard certificate issued and renewed fully automatically through DNS-01
in this server's own zone (Pebble resolving through our BIND).

- [ ] Delegate a real test domain to the VPS: set `ns1/ns2.<domain>` with glue
      at the registrar (or two NS names from DNS settings) and check
      `dig +trace <domain>` reaches the VPS.
- [ ] Port 53 TCP and UDP reachable from outside (provider firewall; ufw is
      opened by the installer of the DNS server).
- [ ] Open-resolver check: from outside, `dig @VPS google.com` must be REFUSED;
      `dig @VPS version.bind chaos txt` gives nothing; AXFR is refused.
- [ ] Ubuntu: `systemd-resolved` keeps 127.0.0.53 and BIND starts anyway
      (the VM was fine; check on the provider's image).
- [ ] Secondary DNS: add a real secondary (for example a free one, or a second
      VPS with BIND) in DNS settings and check the zone transfers and NOTIFY.
- [ ] Wildcard certificate from real Let's Encrypt with automatic DNS-01; check
      it waits correctly for 1.1.1.1/8.8.8.8 to see the TXT records (the VM
      looked them up on our own BIND).
- [ ] A server behind NAT: set the public IPv4 in DNS settings and check new
      zones use it.

### Zone import and DNSSEC

Tested on the VM (Ubuntu 24.04, BIND 9.18): AXFR from zonetransfer.me (40 records,
unsupported types listed as skipped), lookup of common names for debian.org (55 records,
answered by its own name server), import into a zone, DNSSEC on (CSK alg 13, DS shown,
new records signed), off through the "insecure" policy and back to unsigned. A TTL over one
day is cut to 86400 in signed zones (the policy refuses longer ones).

- [ ] BIND 9.20 (Debian 13): turn DNSSEC on, check `dig +dnssec` shows RRSIG and the DS.
- [ ] A real domain with DNSSEC: add the DS at the registrar, check
      https://dnsviz.net/ and `delv @1.1.1.1 <domain>` say "fully validated".
- [ ] Turn it off: remove the DS, wait, "finish"; the domain keeps resolving throughout.
- [ ] Move a signed zone to another server: the DS at the registrar stays valid (keys move too).
- [ ] Import from a Cloudflare export (paste) and from a registrar's zone file.

## Databases (stage 5)

Tested on the VM: MariaDB 10.11 and PostgreSQL 16 install, database + user
creation, generated passwords, validation, refusing to take over existing
server accounts, PostgreSQL isolation (no CONNECT to other databases), extra
users with rights on future tables, password reset, user/database removal,
phpMyAdmin through the panel only.

- [ ] Ubuntu 22.04 / Debian 12: MariaDB and PostgreSQL versions from the
      distribution install and `pg_lsclusters` reports the version.
- [ ] Neither MariaDB (3306) nor PostgreSQL (5432) is reachable from outside:
      `ss -ltnp` shows 127.0.0.1 only, and an outside connection fails.
- [ ] phpMyAdmin through the real panel certificate: sign in, import a 100 MB
      dump (upload limit 256M), export, session timeout.
- [ ] `http(s)://VPS/phpmyadmin` on the sites' ports gives nothing (it exists
      only behind the panel on 127.0.0.1:8890).
- [ ] WordPress install on a site with a database created in the panel.
- [ ] Memory on a 1 GB VPS with MariaDB + PostgreSQL + PHP: consider tuning
      `innodb_buffer_pool_size` and `shared_buffers`.

## Files, SFTP, cron (stage 6) and "sign in as"

Tested on the VM: file manager (list, upload/download 30 MB byte-identical,
editor, new file/folder, copy/cut/paste, rename, delete, chmod incl.
recursive, zip/tar.gz extract with zip-slip protection, compress); escapes
via ../ and symlinks to /etc/shadow refused; logs/ read-only; SFTP chrooted
to /var/www/<owner> starting in data/www, by key and by password, no shell;
shell mode; access off locks the account; cron jobs written per owner and
fired on schedule; "run now" with a one-minute limit; admin sign-in as a
user and back, audited as "admin → user".

- [ ] Upload a 2 GB file through the panel over the real internet (deadlines
      are lifted to 3 h for transfers; check nginx in front is not involved —
      the panel is reached directly on :8888).
- [ ] FileZilla and WinSCP against the VPS with SFTP-only access: upload,
      rename, chmod; new files get 0644 (internal-sftp -u 0022).
- [ ] Provider images that set `PasswordAuthentication no` in
      sshd_config.d: our Match block still allows passwords for owners only;
      root and other accounts keep key-only login (`sshd -T -C user=root,...`).
- [ ] fail2ban / provider brute-force protection on port 22 (stage 8).
- [ ] Cron: a WordPress `wp-cron.php` job with PHP CLI; output of failing
      jobs is not mailed anywhere (MAILTO=""): decide if a log file is wanted.
- [ ] Debian 12: `ssh` vs `sshd` unit name for reload.

## Stage 7: backups

Checked on the VM: local plan run (4 sites, 4 MariaDB + 1 PostgreSQL), site restore (changed and new files reverted,
site serves), MariaDB and PostgreSQL restore after DROP TABLE, download, path traversal in `file` → 404,
SFTP storage with key auth + host-key confirm, wrong pinned key refused, retention (keep 2 of 3), restore from SFTP.

Still to check on a live server:
- [ ] **S3**: not tested at all (MinIO setup on the VM was not done). Test with MinIO (path-style) and one real provider
      (Backblaze B2 or Wasabi, virtual-host style): save storage, run, restore, delete, retention.
- [ ] S3 multipart (archives over 256 MB go in 64 MB+ parts, each retried 3 times, the upload aborted on
      failure): tested only against a fake S3 in unit tests. Upload a site over 300 MB to AWS/B2/Wasabi/R2 and
      MinIO; check the object size, restore it, and that a cancelled run leaves no unfinished uploads
      (`aws s3api list-multipart-uploads`).
- [ ] SFTP to a real remote server with password auth; a remote that is down during a scheduled run → status "failed".
- [ ] Scheduler: a daily plan really fires at the set hour (server time), weekly on the right day, only once.
- [ ] A big site (several GB): time, disk space in /var/backups/sova during the run, panel stays usable.
- [ ] Restore a site while it is being served (WordPress) — brief window between folder swap.
- [ ] Storage secrets are plain text in the panel SQLite (masked in UI); decide whether to encrypt.

## Stage 8: firewall

Checked on the VM: enable seeds rules; nft table matches; lockout guard (panel port, own IP block, SSH asks);
invalid rules refused; unconfirmed change rolls back after 90 s and the page shows "not applied"; table loads at
boot before the network; Fail2Ban install, ban → listed → unblock removes the nft entry; admin IP ignored.

Lesson from the VM: restarting fail2ban while it was banning left an orphaned nft ban (SSH locked out until reboot).
The installer now writes the jail before the package and uses `fail2ban-client reload`, never restart.

Still to check on a live server:
- [ ] Real public IP + IPv6: rules with v6 sources, ICMPv6/ND keeps IPv6 working with policy drop.
- [ ] SOVA Docker: an app with a real domain gets its certificate; a port open to everyone is reachable past the firewall, as the page says.
- [ ] Docker host: our input chain does not break published container ports (they go through forward).
- [ ] Server with ufw active: panel refuses to enable; after `ufw disable` it works.
- [ ] Admin behind NAT/changing IP: lockout guard uses the address the panel sees.
- [ ] Fail2Ban on Debian 12 (journal backend, sshd vs sshd-session process names on newer OpenSSH).

## Moving a server (stage 8+)

Checked between two VMs (zerg-dev → zerg-dev2 over an internal network): key, wrong address refused by the
certificate pin, bad key refused, preview with conflicts/installs, full move of 4 sites (2 with SSL),
4 MariaDB + 1 PostgreSQL databases (engines installed on the fly), one zone, cron, SFTP password and keys.

Still to check on live servers:
- [ ] Two real VPS with public IPs: DNS IP replacement (VMs share the NAT address, so it could not be seen).
- [ ] A big site (GBs) and a big database: time, disk usage in /var/backups/sova on both sides, panel stays usable.
- [ ] Let's Encrypt certificate renewing on the new server after DNS is switched.
- [ ] Old server with panel on a Let's Encrypt certificate (pin = current leaf; renewal during the day breaks the key).
- [ ] Panel users with 2FA log in on the new server with the same codes.
- [ ] Moving between different Ubuntu/Debian versions (PHP version missing → default; MariaDB/PostgreSQL major versions).

## FTP and hosting plans

Checked on zerg-dev: Pure-FTPd installed from the panel, firewall rule 21 + 30000–30999 added; account
chrooted to www/anna.test (no way up), upload owned by the site owner, FTPS and plain FTP, wrong
password, disabled account and Linux users refused; bad and missing folders refused. Plan "Start":
second site and second FTP account refused, past the disk limit a new database and an upload refused;
a user sees only their own FTP accounts.

Still to check on a live server:
- [ ] FTP clients (FileZilla, WinSCP) from outside: passive mode through NAT (may need ForcePassiveIP).
- [ ] Filesystem quotas: partition with usrquota, quota set from the plan, FTP upload past the limit fails.
- [ ] Moving a server with FTP accounts (installed on the new one, same passwords).

## Add-ons

Checked on zerg-dev: Composer, WP-CLI, NodeSource 22 then switch to 20 (npm works), optipng install and
remove, Redis removal refused while mail is installed. On this VM the nodejs unpack takes 10+ minutes
(slow virtual disk); on a real server expect seconds.

Still to check on a live server:
- [ ] Debian 12/13: package names (ffmpeg, clamav, webp), NodeSource on Debian.

## Move between live servers (sova → sova2), 0.3.0

Debian 13 → Ubuntu 24.04 over public IPs: 7 sites (PHP 8.4 → 8.3, two with Let's Encrypt), 4 MariaDB
databases, 2 DNS zones (IPs replaced), one mail domain with 4 boxes and DKIM, 4 FTP accounts, cron and
3 panel users; MariaDB, BIND and mail installed on the way. Checked after: sites answer on the new IP
with a valid certificate, old database password works, FTP and mailbox hashes identical, zone answers
with the new IP. Found: hosting plans did not move — fixed (a plan is made by name on the new server).

## A dedicated server (not a VPS)

- [ ] Install on a provider's stock Ubuntu 24.04 / Debian 12–13 image with
      software RAID (mdadm) and LVM: the installer finishes, the Disks
      widget lists the real mounts (`/`, `/boot`, a separate `/var` or
      `/home` if the image has one).
- [ ] `/var/www` on its own partition: Plans → disk quotas say which mount
      they use and turn on there.
- [ ] Several network interfaces / an extra IP block: the overview lists
      all public IPv4 and IPv6, and sites answer on each of them.
- [ ] SSH on a non-standard port: turning the firewall on keeps it open
      (read from `sshd -T`) and the panel port too.
- [ ] A reboot: `sova-agent`, `sova-panel`, nginx, PHP-FPM, MariaDB and the
      firewall come back on their own; the monitor shows the sites as up.

## Billing (0.3.9)

- [ ] Reminder e-mail from this server's mail reaches Gmail and ukr.net
      inboxes (not spam) once SPF/DKIM are set for the sender domain.
- [ ] Reminder in Telegram for a client who linked the bot.
- [ ] A client past due + "switch sites off after N days": sites answer 503,
      the client cannot switch them back on, a payment brings them back.

## The panel on its own domain (site mode "Panel address")

- [ ] Create a site (e.g. `my.example.com`, its DNS pointed here) in mode
      "Panel address", get a Let's Encrypt certificate, force HTTPS.
- [ ] `https://my.example.com/` opens the panel with a valid certificate;
      sign-in works, 2FA works, the session list shows your real address
      (not 127.0.0.1); a client sees the Payment page there.
- [ ] Over plain HTTP without forced HTTPS the page says "HTTPS only".
- [ ] Failed sign-ins through the domain are throttled per real address.
- [ ] A site owner's PHP cannot connect to /run/sova-web/panel.sock.
- [ ] Uploads in Files and a large backup download work through nginx.

## The billing site, invoices and plan changes (site mode "Billing")

Checked on the dev VM through the panel socket (order → account → invoice →
"I have paid" once → admin confirms → paid until +1 month; plan up bills the
difference, plan down waits for the next period). On a live server:

- [ ] Billing on, "Take orders" on, a site in mode "Billing" with a
      certificate: the domain shows the priced plans marked "on the site".
- [ ] An order arrives in Telegram and by mail; "Create the account" makes
      the user and invoice and the client gets the mail (not in spam).
- [ ] The client signs in on the billing domain (2FA too), sees the
      invoice, presses "I have paid" once; the button is gone afterwards.
- [ ] Only the billing calls answer there: `/api/users` gives 404.
- [ ] Billing off: the domain says the page is not available; the panel
      hides Payment.
- [ ] Renew invoice appears `remind days` before the end, reminder once.
- [ ] Site monitor: a client's site down → the client gets it (Telegram or
      mail), with no channel the Sites page warns.

## Online payments (LiqPay, monopay, PayPal)

- [ ] Billing → "Ways to pay": a wrong key is refused, a right one turns the
      method on; the switch turns it off and on again without asking for keys.
- [ ] With sandbox keys: an invoice is paid from the Payment page and from the
      billing site; the client comes back to the page they left and sees
      "Payment received"; the invoice is paid once, the admin is notified.
- [ ] The browser closed right after paying: the invoice is paid within a few
      minutes all the same.
- [ ] An invoice confirmed by hand while a payment page is open, then paid
      there: the Billing page shows the money as not recorded.
- [ ] A method that is off has no button, and its API call gives 409.

## Trash

- [ ] Delete a site with HTTPS, a password and a database, files ticked: the
      domain stops answering as that site, the database refuses its user, the
      files are still on the disk. Put back: the site works over HTTPS with the
      same certificate and the same database password.
- [ ] Delete a user with sites, files and databases; SFTP, FTP and cron of the
      account stop. Put all back: they work with the old passwords.
- [ ] The same, then "Delete for good": the account, its home, the databases
      and their users are gone; another client's are untouched.
- [ ] Delete a folder in the file manager and put it back, for an owner made by
      the panel and for one from before it; `data/.trash` belongs to the owner.
- [ ] Delete the whole folder of a site, then change a setting of the site: it
      answers 403, no placeholder; "Put back" works without a question.
- [ ] The same, with a new file uploaded into the folder: the panel asks, and
      the new folder is in the trash afterwards.
- [ ] Nothing about `.trash` or the files put back from the file watch.
