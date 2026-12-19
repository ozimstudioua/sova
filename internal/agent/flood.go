package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A limit on the requests one address sends to the sites. Fail2Ban bans by
// what a log says afterwards; a bot that asks for real pages quickly gives it
// nothing to go by and takes every PHP process of the site.

// FloodConf: Rate requests a second with Burst more at once, and no more than
// Conns being answered at the same time. Pictures, styles and scripts do not
// count.
type FloodConf struct {
	Enabled bool `json:"enabled"`
	Rate    int  `json:"rate"`
	Burst   int  `json:"burst"`
	Conns   int  `json:"conns"`
}

func defaultFlood() FloodConf { return FloodConf{Enabled: true, Rate: 5, Burst: 50, Conns: 20} }

const (
	floodZones   = "/etc/nginx/conf.d/sova-limits.conf"
	floodSnippet = "/etc/nginx/sova-snippets/limit-flood.conf" // the site template includes it
)

// floodFiles are the zones (for all of nginx) and the lines a site includes.
// An address with an empty key is not counted.
func floodFiles(f FloodConf, ignore []string) (zones, snippet string) {
	var spare strings.Builder
	for _, x := range append([]string{"127.0.0.0/8", "::1"}, ignore...) {
		fmt.Fprintf(&spare, "    %s 1;\n", x)
	}
	zones = fmt.Sprintf(`# Written by SOVA from %s; change it in the panel.
geo $sova_flood_spared {
    default 0;
%s}
map $uri $sova_flood_static {
    default 0;
    "~*\.(?:css|js|mjs|map|png|jpe?g|gif|ico|svg|webp|avif|woff2?|ttf|otf|eot|mp4|webm|mp3|ogg)$" 1;
}
map "$sova_flood_spared$sova_flood_static" $sova_flood_key {
    default "";
    "00" $binary_remote_addr;
}
limit_req_zone $sova_flood_key zone=sova_flood:10m rate=%dr/s;
limit_conn_zone $sova_flood_key zone=sova_flood_conn:10m;
`, f2bConfigFile, spare.String(), f.Rate)
	snippet = fmt.Sprintf(`# Written by SOVA.
limit_req zone=sova_flood burst=%d nodelay;
limit_req_status 429;
limit_req_log_level warn;
limit_conn sova_flood_conn %d;
limit_conn_status 429;
limit_conn_log_level warn;
`, f.Burst, f.Conns)
	return zones, snippet
}

// applyFlood writes the limit, or takes it away, and reloads nginx. The files
// that were there come back if nginx does not accept the new ones.
func applyFlood(ctx context.Context, c F2BConfig) error {
	if _, err := os.Stat(filepath.Dir(floodSnippet)); err != nil {
		return nil // no web server of the panel's here
	}
	want := map[string][]byte{floodZones: nil, floodSnippet: nil}
	if c.Flood != nil && c.Flood.Enabled {
		zones, snippet := floodFiles(*c.Flood, c.Ignore)
		want[floodZones], want[floodSnippet] = []byte(zones), []byte(snippet)
	}
	old := map[string][]byte{}
	changed := false
	put := func(path string, data []byte) error {
		if data == nil {
			err := os.Remove(path)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			changed = changed || err == nil
			return err
		}
		ch, err := writeIfChanged(path, data, 0o644)
		changed = changed || ch
		return err
	}
	restore := func() {
		for path, data := range old {
			_ = put(path, data)
		}
	}
	for path, data := range want {
		old[path], _ = os.ReadFile(path)
		if err := put(path, data); err != nil {
			restore()
			return err
		}
	}
	if !changed {
		return nil
	}
	if out, err := run(ctx, time.Minute, "nginx", "-t", "-q"); err != nil {
		restore()
		return fmt.Errorf("request limit: %s", strings.TrimSpace(string(out)))
	}
	if out, err := run(ctx, time.Minute, "systemctl", "try-reload-or-restart", "nginx"); err != nil {
		return fmt.Errorf("reload nginx: %s", strings.TrimSpace(string(out)))
	}
	return nil
}
