# SOVA API

Everything the panel's pages do goes through a JSON API under `/api/`. A
program, such as a hosting company's billing system, uses the same API with
an **API token**.

## Tokens

An administrator makes a token under **Profile → API tokens**. The token is
shown once; the panel keeps only its hash. It can be limited to the
addresses the program calls from.

A token acts as the administrator who made it, with these exceptions:
tokens, the profile (password, second factor, sessions, Telegram), signing
in as another user, branding, panel updates and the Telegram bot settings
need a person and answer `403 token_forbidden`.

```bash
curl -s https://panel.example.com:8888/api/sites \
  -H "Authorization: Bearer sova_…"
```

Bodies are JSON (`Content-Type: application/json`). Errors come as
`{"error": "code", "message": "…"}` with a 4xx or 5xx status. Ten failed
tokens from one address within 15 minutes block that address for a while
(`429`).

Long work (creating a site, issuing a certificate) runs as a task: the
request returns at once, and the object's `status` goes from `pending` to
`active` (or `error`, with `error` saying why).

## A hosting client from a billing system

A **panel user** is the client's sign-in (role `user`): they see only their
own sites, databases, mail and files. Their sites run under a **Linux owner
account**, which isolates them from other clients. A **plan** limits what
the user may create.

### Plans

```
GET /api/plans                      list, with their ids
```

### Create the client

```
POST /api/users
{"login": "client42", "password": "…", "email": "client@example.com",
 "first_name": "Olena", "last_name": "Koval", "phone": "+380 67 123 45 67",
 "role": "user", "plan_id": 2, "ssh": ""}
→ {"user": {"id": 17, …}, "password": ""}
```

Logins: lowercase letters, digits, `_` and `-`, 2–32 characters, starting
with a letter. Passwords: at least 10 characters. The name, phone and email
are optional; e-mails greet the client by the name. `ssh` is what the client
may use: `sftp`, `shell` (SFTP and SSH) or `none`; empty or left out: as in the
plan.

`PATCH /api/users/17` with `{"status": "disabled"}` closes the panel, SFTP, SSH
and FTP to the client; `"active"` opens them again with the same passwords and
keys. `DELETE /api/users/17` closes the access and keeps the sites; see below for
what else it can take.
`GET /api/access/pending` lists the accounts where the server has not carried
such a change out yet; empty is good.

### Give the client a site

```
POST /api/sites
{"domain": "client-shop.com", "owner": "client42", "owner_user_id": 17,
 "mode": "php_fpm", "php_version": "8.3", "dns": true}
→ {"id": 31, "access": {"login": "client42", "password": "…", "mode": "sftp", "port": 22, "ftp": true}}
```

`access` comes only with a new owner: the sign-in for SFTP and FTP, shown this
once. `owner` is the Linux account; a new one is made and given to panel user
`owner_user_id`. `mode`: `php_fpm`, `apache` (PHP with .htaccess),
`static` or `proxy` (with `proxy_port`). `dns: true` also creates the
domain's zone in this server's DNS.

Then a certificate:

```
POST /api/sites/31/ssl/letsencrypt
GET  /api/sites/31                  ssl_status, ssl_not_after, status
```

### Suspend, resume, change the plan, remove

```
PATCH  /api/users/17   {"status": "disabled"}     cannot sign in
PATCH  /api/users/17   {"status": "active"}
PATCH  /api/users/17   {"plan_id": 3}
PATCH  /api/users/17   {"first_name": "Olena", "last_name": "Koval", "phone": "…", "email": "…", "lang": "uk"}
PATCH  /api/users/17   {"password": "…"}          a new password
PATCH  /api/sites/31   {"enabled": false}          the site answers "suspended"
DELETE /api/sites/31?files=1                        with its files
DELETE /api/sites/31?files=1&db=12,15               and these databases of the site
DELETE /api/users/17                                the sites and databases stay
DELETE /api/users/17?sites=1&files=1&db=1           with sites, files and databases
```

What is deleted stops working at once and waits in the trash, for 24 hours
unless the administrator chose otherwise. `purge_at` in the answer says until
when; 0: the trash is off and it is gone. Until then its name stays taken
(`name_in_trash`).

```
GET    /api/trash                   what is there, with id, kind, name, purge_at
POST   /api/trash/5/restore         put back, with what was deleted along
DELETE /api/trash/5                 delete for good now
```

Files whose place is taken answer `file_exists`; `restore?replace=1` puts them
back and moves what is there now to the trash. Things deleted together come
back together or, when the plan has no room for all of them (`plan_limit`),
not at all; `restore?alone=1` takes only the one named.

### What the client uses

```
GET /api/users/17                   the account and its plan
GET /api/sites                      all sites, with owner, status, health
GET /api/system                     load, disks, problems
```

## Other calls

The panel's pages are the full reference: open the browser's developer
tools on the Network tab and do the thing in the panel. Every request it
makes works the same with a token.

## A CMS on a new site

```sh
# An empty PHP site; the panel makes the database and the administrator.
curl -s -H "Authorization: Bearer $T" -H 'Content-Type: application/json' \
  -d '{"cms":"wordpress","title":"My blog","lang":"uk","login":"admin","email":"me@example.com"}' \
  https://panel.example.com:8888/api/sites/12/cms
# → {"task": 31, "login": "admin", "password": "…", "database": "wp_blog_example_com"}
```

`cms` is one of `wordpress`, `joomla`, `opencart`, `drupal` (finished in the
browser). The password is returned only here.
Follow the install with `GET /api/tasks?site_id=12`.

## Importing an SQL dump

```sh
# A file that is on the server already, in the owner's data/ folder.
curl … -d '{"owner":"client42","path":"dump.sql.gz","empty":true}' \
  https://panel.example.com:8888/api/databases/15/import
# → {"task_id": 40}

curl … https://panel.example.com:8888/api/databases/15/import            # status, phase, done, total
curl … -X DELETE https://panel.example.com:8888/api/databases/15/import  # cancel, the database is put back
```

`empty` clears the database first. `status` is `queued`, `running`, `done` or `failed` (with `error` and, for
known reasons, `code`). To send a file: `POST …/import/upload` with `{"size": BYTES}` answers `token` and
`chunk`; send pieces of up to `chunk` bytes in order with `PUT …/import/upload/TOKEN?offset=N&size=BYTES`
(`GET` on the same path says how much has arrived), then
`POST …/import` with `{"token":"TOKEN","size":BYTES,"name":"dump.sql","empty":false}`.

`GET /api/databases/15/export` answers with the database as a gzipped SQL dump.

`PUT /api/databases/remote` with `{"engine":"mysql","on":true}` (administrators; `pgsql` too) lets the server
listen to other computers; `POST /api/databases/15/remote` with `{"source":"203.0.113.7","comment":"office"}`
lets an address use one database, and `DELETE /api/databases/15/remote/ID` closes it again.
When the panel cannot confirm a switch, the PUT returns an error. If the settings in
`GET /api/databases` include `remote.mysql_pending` or `remote.pgsql_pending` set to true,
the corresponding boolean is the requested state. Retry the PUT with that same value.

`GET /api/sites/7/traffic` gives what a site sent and received: the last 31 days and 13 months.

## Shared access to a site

`GET /api/sites/7/access` lists the people let in. `POST /api/sites/7/access` with
`{"note":"developer","files":true,"databases":false}` answers with a `token`: the link to send is
`https://PANEL/#invite=TOKEN`. `PATCH /api/sites/7/access/ID` changes the rights, `DELETE` takes the access back.

## SOVA Disk Analyzer

`GET /api/diskanalyzer` returns `admin` and, for administrators only, the
accounts with their file owners and quota measurements for mail, databases,
local backups and Docker. Owners without an active account have an empty login.
The quota worker refreshes measurements about every 30 minutes.

`GET /api/diskanalyzer/server?path=/var` is an administrator-only, read-only
size scan starting at a server directory. It excludes /proc, /dev, /sys and
/run. It returns metadata only, with the same usage fields as owner scans.

`GET /api/files/{owner}/usage?path=www` requires the installed, licensed
`diskanalyzer` module and file access. It returns `hours` of trash retention
and `usage` with `size` in bytes, `files`, immediate child `count`, `skipped`
and `entries` (the largest 20,000 children). Each entry has a name, type,
size, file count and skipped count. Totals include all readable regular
files by path, including hidden files. The scan excludes the owner's trash
and does not follow symbolic links. Hard links count once per path.

Use `POST /api/files/{owner}/op` with
`{"op":"move_to_trash","paths":["www/old.zip"]}` for a recoverable move.
If retention is disabled the response is 409 (`trash_disabled`).
Administrators can move individual rotated site logs from managed owners
to the trash. For a live `logs/*.log`, the agent copies the contents to the
trash and truncates the file in place. If the original name is occupied on
restore, the saved log gets a `.restored-<id>` suffix.

## Virus check

`GET /api/virus` lists owners, the last check of each and what was found. `POST /api/virus/scan` with
`{"owner":"shop"}` (empty for all) starts a check, `POST /api/virus/cancel` stops it. `PUT /api/virus/hits/ID`
with `{"state":"ignored"}` marks a false alarm (`open` takes it back, `gone` removes a deleted file).
`PUT /api/virus/settings` with `{"schedule":"daily"}` (or `weekly`, or empty) is for administrators.

## Test copies

```sh
# Make test.example.com: a copy of site 12, closed with a password.
curl … -d '{"label":"test"}' https://panel.example.com:8888/api/sites/12/staging
# → {"id": 13, "domain": "test.example.com", "user": "test", "password": "…", "task": 32}

curl … https://panel.example.com:8888/api/sites/12/staging            # state, saved versions
curl … -d '{"push":true,"files":true,"db":false}' …/api/sites/12/staging/sync   # copy → live
curl … -d '{"push":false,"files":true,"db":true}' …/api/sites/12/staging/sync   # live → copy
curl … -d '{"name":"20261211-143005"}' …/api/sites/12/staging/restore  # put live back
curl … -X DELETE …/api/sites/12/staging                                # remove the copy
```

The live site is saved in the owner's `data/sova-snapshots/<domain>/` before
each push; the last three are kept. A password on any site:
`PUT /api/sites/{id}/auth` with `{"user":"…","password":"…"}` or `{"off":true}`.
