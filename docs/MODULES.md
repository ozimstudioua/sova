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
allows it (now only SOVA AI). An administrator signed in as a client does not get to the client's module. Such a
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
