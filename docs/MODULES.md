# Modules

A module is a separate program that adds something to the panel. The panel works without any.

## Package

`sova-module-NAME-VERSION-linux-ARCH.tar.gz` (`amd64`, `arm64`) holds one folder, `NAME/`:

| File | What |
|---|---|
| `module.json` | `{"name": "ai", "version": "0.1.0", "min_panel": "0.3.32"}` |
| `run` | the program, executable |
| `ui/main.js` | the interface (optional); the program serves it at `/ui/main.js` |

`SHA256SUMS-VERSION` lists the archives and `SHA256SUMS-VERSION.sig` is its signature by the release key
(`internal/release/keys.txt`). The agent installs nothing that the signature does not cover, and never an
older version over a newer one.

## Program

The agent puts the folder in `/usr/local/lib/sova-modules/NAME` and runs `run` as a systemd service with its
own temporary user, without access to `/home`, the panel's database or root. It starts on the first request:
systemd passes the listening unix socket as descriptor 3. `GET /health` must answer 200, otherwise the version that was there
comes back and a first install is taken out again. `$STATE_DIRECTORY` is the only place it can write; it stays when the module is removed.

The panel passes an administrator's `/api/modules/NAME/app/PATH` on as `/PATH`, without cookies or tokens, with
these headers: `X-Sova-User` (id), `X-Sova-Role` (`admin` or `user`), `X-Sova-Since` (when the user was
created: ids are given out again), `X-Sova-Version`, `X-Sova-Panel`, `X-Sova-License`.

Clients get to a module only when its `module.json` has `"clients": true` and their plan, or an administrator,
allows it (AI, WordPress Pro, Analytics, Speed, Replay, Disk Analyzer and Cloudflare by plan or per account). An administrator signed in as a client gets to the same modules except AI. Such a
module keeps what belongs to each account apart, by `X-Sova-User` and `X-Sova-Since` together.

When an account is deleted the panel sends `DELETE /users/ID?since=SINCE` (role `admin`, no license) and repeats it
until the answer is 200, also after a restart. The module must not write anything for that account afterwards, and
must leave alone another one that has got the same id.

## Interface

`ui/main.js` is loaded on every page:

```js
export default function mount({ root, name, api, lang, path, navigate, toast, errorText }) {
  return { update({ lang, path }) {}, destroy() {} };
}
```

The panel adds `?v=VERSION` to `main.js` only. A page keeps the scripts it has once loaded, so the ones `main.js`
imports need addresses that change too (in sova-modules `kit.UI` does it).

`root` is a shadow root; the panel's CSS variables work in it. `api.get/post/patch/put/del` call the panel as the
signed-in administrator; `errorText(err)` turns a failed call into the panel's own words. Requests other than GET need the header `X-Sova: 1`.

## Terms

`terms` of a module in the site's answer: `{"version": "2026-12-13", "text": {"uk": [{"title", "text"}], "en": […]}}`.
The panel shows them before the module is put in and installs only with `{"terms": VERSION}` in
`POST /api/modules/NAME`; who agreed and when is kept in the settings and the action log. New terms are asked again
at the next install or update by hand; automatic updates go on for a module whose terms were agreed to once.

## License

The site signs which modules a panel has and until when (`SOVAL1.…`, the support-code key). The panel asks once a
day and goes on with the last license while the site does not answer, for up to 30 days.

## SOVA WordPress Pro

The free package is built separately from sova-modules/wordpress. It keeps no
client data. The panel checks installation, licence, plan and site ownership
for each request and again when a queued update starts. Enable WP-CLI in
Add-ons, then open Sites → WordPress Pro. Only active, enabled PHP sites
with WordPress at the document root are scanned. Staging sites are excluded.

POST /api/sites/{id}/wordpress/scan returns the current core, plugins and
themes. POST /api/sites/{id}/wordpress/update queues a task. Send a kind of
core, plugins, themes or all, or plugin/theme with the installed package name.
Only available updates are selected. The site must use one linked local MySQL
database with literal DB_HOST and DB_NAME constants. Use standard installations
with files and content inside the site directory. Custom storage, external
databases and multisite networks are outside the supported configuration.

The agent uses the site's PHP and Unix account. Before applying changes the
panel checks the homepage and the agent saves files and the database. The last
three snapshots are shared with staging. A failed update can leave partial
changes. Check site history and restore manually under Test copy → Saved versions
after reviewing writes made since the snapshot. A successful HTTP response
does not guarantee that checkout, forms or page layout still work.

## Free modules and client access

Prices are set on the SOVA website in the service editor. Either price set
explicitly to zero makes the entire active module free. A blank price removes
that purchasing option. Two blanks do not grant access. The service signs the
free grants for the panel's automatically generated identifier alongside paid
grants. No order, account, payment or manual code is needed. The administrator
still accepts the terms. Release signature checks apply to every package.

For wordpress, analytics and speed, a plan field is a boolean and an account
field is an override (empty to inherit, on or off). These permissions are
independent of AI. Administrators can manage all sites. Clients can only use
the module on sites belonging to their linked system accounts, and so
can an administrator signed in as the client.

## SOVA Analytics and Speed

The panel verifies each site and sends the latest 4 MiB or 40,000 lines,
whichever is smaller, from the current Nginx frontend access log to a local
module over its Unix socket. Only summaries return to the browser. The chart
shows 24 hourly buckets including the current hour. Rotation, truncation and
nonstandard formats can reduce coverage. Visitor counts are per-site estimates
based on address and user agent. No cross-site identity is maintained.

Speed supports static, PHP-FPM and Apache sites. The browser can request gzip
and cache lifetimes of 1, 7 or 30 days for static files. Zero restores the
site template's default (7 days for Apache assets). The usual site.apply task
validates the configuration and reloads Nginx. Previously applied settings
persist after module removal. Reset settings before removal if needed.
The homepage probe measures local response headers, not browser render time.

The visitor counter is turned on per site with PUT /api/sites/{id}/analytics
`{"enabled": true, "insert": true}`. With `insert` (the default) Nginx puts the
script tag before `</head>` of every HTML page with sub_filter, so the site's
files do not change; for that the site is asked for uncompressed pages and Nginx
compresses them itself. `"insert": false` keeps a tag added by hand. The script is
internal/agent/templates/counter.js. It works for static, PHP and proxied sites.

GET /api/sites/{id}/speed/test?page=1 also returns `page`: counts of scripts,
styles and images in the homepage's HTML. The HTML itself is not returned.
Page cache: `"ttl"` (0, 30, 60 or 300 seconds) and `"all"` in PUT
/api/sites/{id}/speed. Without `all` only the homepage is kept. Only a guest's
GET without a query string is cached, and only a 200 HTML answer that sets no
cookie, is not marked no-store, no-cache or private and does not ask to be kept
longer than five minutes. Carts, accounts, logins and admin pages
(internal/agent/pagecache.go) are never kept. Requests whose cookies come only from browser analytics
(_ga, _gid, _fbp, _clck and the like) are served from the cache too.

Countries come from /usr/share/GeoIP/GeoLite2-Country.mmdb when the administrator
put it there, otherwise from /usr/local/lib/sova-geo/country.mmdb: DB-IP Country
Lite (CC BY 4.0, named under the map). While Analytics is installed the agent
downloads it from download.db-ip.com once a month; no visitor data is sent.

Long periods: GET /api/sites/{id}/analytics?days=7|30|91|364 adds up finished
days. Once a day per site the panel reads that day from the log (up to 10 MiB
or 100,000 records, the newest first), has the module count it and keeps the
sums in analytics_days: no address or browser is stored. Days are kept for two
years and go with the site. Visitors of a long period are the sum of daily
visitors. The first run goes back through whatever logs the server still has.

Attendance curve: GET /api/sites/{id}/analytics?curve=2026-12-08&days=7&hours=1&meter=0
gives a list of days from that date, null for a day that was not counted: visitors
and views, and with `hours=1` (up to 14 days) both by the hour on the server's
clock. The page asks twice to draw one period over another. Days counted before
module 0.1.3 have views by hour but not visitors; the hourly round counts them once
more while the logs still have them (`analytics_days.hours`).

`?live=1` answers for the last half an hour by the minute, from the newest 4 MiB
of the log; `Now` lists the pages of those active in the last five minutes.

Monthly report: GET /api/sites/{id}/analytics/report/2026-11?lang=uk&meter=0 is a
PDF. The panel sends the module's `/pdf` the counted days of the month and of the
one before, with the name, colour and logo from Branding; no file is kept.
GET /api/sites/{id}/analytics/report lists the months, and PUT `{"to": ""}`,
`"owner"` (the client's e-mail) or an address (administrators only) says who gets
it by mail on the 1st. The counter is the source when it worked the whole month,
otherwise the log.

WebP: `"webp"` in PUT /api/sites/{id}/speed, for static, PHP-FPM and Apache
sites. cwebp (the `webp` add-on) runs as the site's owner and writes copies to
data/webp/<site id>/ with the same paths; a copy that is not at least a tenth
smaller is not kept. Nginx picks the copy by the Accept header and sends
`Vary: Accept`. The round runs hourly, after a change and on
POST /api/sites/{id}/speed/webp. Turning it off or removing the site deletes
the copies. A CDN in front of the site must respect `Vary: Accept`.

## SOVA Replay

From panel 0.3.74. Records visits of a site, plays them back and asks the
person's own model why a goal was not reached. The recordings, the settings of
each site and the keys are the module's; the panel checks whose site it is
(`/api/sites/{id}/replay…`, internal/panel/replay.go). Guests of a shared site
do not get to it. A site is named to the module `ID-CREATED`, since ids are
given out again; hourly the panel posts the names there are to `/keep`, and
the module removes the rest and what is past its days.

`PUT /api/sites/{id}/replay` turns it on. Nginx then puts
`/.well-known/sova-replay.js` into the pages and passes it and
`/.well-known/sova-replay` to the panel's socket with `X-Sova-Site: replay`:
nginx cannot reach a module's socket. These two answer anybody, so there are
limits in Nginx (5 requests a second from an address), in the panel (1 MB, 32
at once) and in the module (30 minutes and 10 MB a visit, new visits by the
hour and by address, the site's days and megabytes).

The recorder is rrweb with every input masked and the values of hidden fields
taken out, plus a list of actions in words. Only that list goes to the model.
The player is a page of its own under a content policy that lets the recorded
site's pictures, styles and fonts in and no script but the module's.

`GET /api/modules/replay/app/…` passes only `ui/`, `config` and `models`. The
key of SOVA AI (0.2.19) is copied by `POST /api/modules/replay/borrow`: the
panel reads `/export-key` from that module with `X-Sova-Internal`, a header it
never passes on from a browser.

## SOVA Docker

For administrators only, from panel 0.3.51. The module holds the page and the
catalogue of apps; the panel checks role and license (`/api/docker…`,
internal/panel/docker.go), and the agent works with Docker
(internal/agent/docker.go). The module itself never gets to Docker's socket.

An app is a Compose project `sova-NAME` with its files in /var/lib/sova-docker/NAME.
Whoever controls Docker freely is root, and the panel is not. So the agent takes
a compose file only when its keys are on a list and the values after `docker
compose config` keep the container inside (internal/agent/dockercheck.go): no
privileged, host network or namespaces, devices, extra capabilities, folders of
the server, build, include, extends, env_file, secrets or configs, external
volumes or networks. `./name` may be mounted, one level under the app's own
folder. A new key goes on the list only when it cannot be used to get out.

Ports are to be on 127.0.0.1: what Docker publishes to the world goes past the
panel's firewall (it filters input, Docker forwards). `"public": true` allows it.
`${SOVA_PORT}` is a free port between 20000 and 20999, `${SOVA_URL}` and
`${SOVA_DOMAIN}` the app's address; a site in proxy mode leads to the port. A
client's site cannot be put on a port of a container.

POST /api/docker/apps `{"name", "compose", "env", "port": true, "limits": {"service": {"memory_mb", "cpus"}}}`
saves a new app and queues docker.deploy; PUT /api/docker/apps/{name} changes
one. A refusal is `docker_invalid` with `code|service|value`. POST
/api/docker/apps/{name}/{start|stop|restart|deploy|update|copy|restore} queue a
task each, in a lane of their own. Variables never get into a task's parameters.

Copies are in /var/backups/sova-docker/NAME, the newest five: volumes, the app's
folder, its settings and the digests of its images. The app is stopped while it
is copied. An update downloads first, copies only when an image is newer, and
puts the copy back when the new version does not stay up. Volumes without a name
are not copied. Removing the module leaves Docker and the apps running.

A volume labelled `sova.cache=true` in the compose file (models, thumbnails) is left
out of copies and stays as it is on a restore.

Copies in the panel's backup plans are `docker-NAME.tar` items (agent action
backup.docker): the same copy, packed for the storage the plan names. Restoring
one needs the checksum the panel wrote down when it was made.

Clients (module 0.2.0, `"clients": true`) get in by the plan: `docker_apps`, 0
for none, and `docker_memory_mb` for all their apps. They send a name, a
catalogue id, the app's open settings and a domain; the compose file, limits and
secrets come from the module's `POST /apps` on its socket and are put together
in internal/panel/docker_clients.go. The app is called `uID-name` and is theirs
by a row in docker_apps, never by its name. Images, volumes, networks, the
console, registries and compose files stay the administrators'.

POST /api/docker/containers/{id}/exec `{"dir", "command"}` runs one command in a
container of an app of the panel; there is no terminal, so programs that draw on
the screen do not work. GET and PUT /api/docker/logins are the sign-ins to
registries, kept in /etc/sova/docker apart from root's own. Once a day the agent
asks the registries for the digest of each app's tags (docker.newer), without
downloading anything. docker.sick names the apps that do not hold.

## SOVA Cloudflare

Install cloudflare 0.1.1 or later on SOVA 0.3.61 or later for client access. The server
licence costs €1 per month or €59 for permanent access. Enable the service
in the website editor only after the signed release is available.

In Plans, enable SOVA Cloudflare for selected plans. In Users, select
inherit, on or off for an individual client. Access defaults to off.
Each client connects their own tokens and can use the Cloudflare zones
allowed by those tokens. Automatic sync is limited to their own local
zones. Disabling access pauses sync and preserves connections. Deleting
the user queues removal of their tokens and bindings.

All panel administrators share administrator connections. When signed in as
a client, an administrator can manage that client's connections and zones
under the client's permissions. Stored tokens stay hidden.
Add one API token per connection.
Limit it to the required zones with Zone Read. Grant DNS Edit, Zone Settings
Edit, Cache Purge, Zone WAF Edit and Analytics Read only for features you use.
The module keeps tokens in accounts.json (0600) in its private systemd state
directory. Disconnect before uninstalling and revoke the token at Cloudflare.
Removing the package preserves state.

DNS sync is opt-in per zone. Only enable it for trusted zone owners. On
activation and every five minutes the panel sends applied A, AAAA, CNAME,
MX and TXT records from the matching active zone, excluding ACME challenges.
New records start DNS-only and may expose origin IPs. The module marks its
records in the Cloudflare comment, preserves proxy status, skips conflicting
records and never propagates deletions. Remove obsolete records manually
after renames or deletions. Edit synchronised content in SOVA. Removing
the marker stops updates to that record. A changed zone or owner requires
checking the binding and enabling sync again. Disable sync before transferring
a zone. Check the last run and skipped count below the DNS table.

The WAF tab manages zone custom rules. The Cloudflare plan and token determine
which actions are available. New rules start disabled. Traffic uses daily
UTC data including today. Cache purges and configuration changes apply
directly to Cloudflare.

## Billing Pro

The private package `billingpro` 0.2.0 requires SOVA 0.3.66. The panel
stores the data and checks the license, installation and account on each
management request. The package serves the management interface. Default
billing needs no package. The catalog entry starts inactive with no prices.
Set a positive monthly or lifetime price and leave unused prices blank
before activating the signed release.

1. Enable Billing and incoming orders. Configure currency, email and the panel URL.
   Each reseller configures LiqPay, monopay, PayPal and bank transfer instructions
   under Billing Pro → Payment methods. Attempts retain the merchant ID used
   when opened. Older attempts use the original panel merchant.
2. Optionally make reseller plans in Billing Pro. They are kept apart from
   client plans: per-client limits, SSH, PHP, CPU, memory, traffic, Docker,
   modules and a default client limit. Then assign the reseller role in Users
   or in Billing Pro, with a plan or without one. Without a plan the reseller
   sets any counts and disk; their plans get SFTP only, no modules, no Docker.
   Limits and permissions are copied when each retail plan is created. Later
   changes to the reseller plan do not rewrite existing ones. A plan in use
   by a reseller cannot be deleted. A client plan assigned as a limit before
   SOVA 0.3.66 keeps working.
3. The reseller chooses prices and quotas, publishes plans, pages and news,
   and sets the site name, colour and introduction. Each shop has its own
   catalogue. Hiding a plan keeps existing subscriptions.
4. Whenever ready, the reseller points a domain to the server and creates
   the site in Billing Pro. It uses one ordinary site slot. The same transaction
   queues site setup followed by a Let's Encrypt HTTP challenge. If DNS is
   still propagating, retry issuance in SSL. Only one site can be linked per
   reseller. A site in Trash keeps its slot until restored or purged.
5. Visitors choose a panel-wide unique login and a password when ordering.
   Approval creates the panel account and first invoice together. The account
   is active on approval. Payment records the paid period. The reseller can
   block panel login, issue renewal invoices and view invoice status. Resellers can also create clients in Users and confirm manual
   payments for their shop under Invoices. A promo use is spent on a submitted
   application, including one later rejected. It discounts the first month only.

Disabling a grant closes management and the shop portal. Existing clients
retain their main panel accounts and invoice history. License expiry also
hides the reseller catalogue. A purged reseller's shop cannot be inherited
by a new user with the same numeric user ID.


Under Reseller domains, the administrator can assign one full name to a
shop or reserve a base for one-label subdomains. Point a wildcard DNS
record such as `*.besthost.con.ua` at the server before using the latter.
Deleting a site can leave independently managed DNS and mail resources.
If only its exact DNS zone remains, an administrator can confirm taking
over zone management while preserving records. Check the records before use.

Transfer the shop before deleting a reseller with customers or pending orders.
The new owner receives the storefront, clients, catalogue, content, promo
codes, orders, invoices and payment settings. Verify the payout destination.
The domain registrar and external DNS remain separate.
