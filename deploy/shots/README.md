# Screenshots for sovacp.pp.ua

`shots.mjs` signs in to the demo server, opens the pages in headless Chrome and writes
`site/img/<name>.webp`: dark theme, Ukrainian, 1440×900. It needs Node 22+, Chrome, `cwebp` or
Python with Pillow, and nothing else. The demo server's clients and domains are made up; its inner
addresses are replaced with 203.0.113.25. Never take screenshots from a server with real clients.

```bash
# The demo server is a VirtualBox snapshot. Keep the machine's present state first if it matters.
VBoxManage snapshot zerg-dev restore demo-for-screenshots
VBoxManage startvm zerg-dev --type headless
make deploy-vm                # the version to show

make shots                    # every picture
make shots S="plans users"    # only these
make shots S=plans OUT=/tmp/x # somewhere else, to look first
LANG_UI=en make shots         # English, to site/img/en for landing_en.php
                              # (turns the demo data English: restore before Ukrainian ones)

VBoxManage controlvm zerg-dev acpipowerbutton
```

`ai` (the SOVA AI window) is taken only by name and needs the module installed there.

A new page: add a line to `shots.mjs`, a `<figure>` or section to `landing.php` and a row to the map
in `docs/CHANGES.md`. `setup` is taken with the tour on, so that its button is in the menu.
