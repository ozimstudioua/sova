package agent

import (
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

// preparePanelWebDir makes the folder of the panel's socket for nginx:
// owned by the panel user, group nginx's, setgid so the socket the panel
// makes there gets that group too. Other users (sites' PHP) cannot enter.
func preparePanelWebDir(panelUser string, log *slog.Logger) {
	u, err := user.Lookup(panelUser)
	if err != nil {
		return
	}
	var g *user.Group
	for _, name := range []string{"www-data", "nginx"} {
		if g, err = user.LookupGroup(name); err == nil {
			break
		}
	}
	if g == nil {
		return
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(g.Gid)
	dir := filepath.Dir(PanelWebSocket)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		log.Warn("panel web folder", "err", err)
		return
	}
	_ = os.Chown(dir, uid, gid)
	_ = os.Chmod(dir, 0o750|os.ModeSetgid)
}
