package panel

import (
	"encoding/json"
	"net/http"
	"regexp"
)

// Each user arranges the side menu: the order of its blocks, the pages left
// out of it and a block of favourites. Only the look is kept here: a hidden
// page still opens, and a page listed here gives no right to it.

var menuKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type menuPrefs struct {
	Order  []string `json:"order"`
	Hidden []string `json:"hidden"` // hidden, not shown: a new page appears by itself
	Fav    []string `json:"fav"`
}

func (m *menuPrefs) clean() bool {
	for _, list := range []*[]string{&m.Order, &m.Hidden, &m.Fav} {
		if *list == nil {
			*list = []string{}
		}
		if len(*list) > 100 {
			return false
		}
		seen := map[string]bool{}
		for _, k := range *list {
			if !menuKeyRe.MatchString(k) || seen[k] {
				return false
			}
			seen[k] = true
		}
	}
	return true
}

// menuOf is u's menu, nil while it is as the panel made it.
func (s *Server) menuOf(id int64) *menuPrefs {
	var raw string
	_ = s.db.QueryRow(`SELECT menu FROM users WHERE id = ?`, id).Scan(&raw)
	var m menuPrefs
	if raw == "" || json.Unmarshal([]byte(raw), &m) != nil || !m.clean() {
		return nil
	}
	return &m
}

func (s *Server) handleMenuSave(w http.ResponseWriter, r *http.Request) {
	var in menuPrefs
	if !readJSON(w, r, &in) {
		return
	}
	if !in.clean() {
		apiError(w, 400, "bad_request")
		return
	}
	raw := ""
	if len(in.Order)+len(in.Hidden)+len(in.Fav) > 0 {
		b, _ := json.Marshal(in)
		raw = string(b)
	}
	if _, err := s.db.Exec(`UPDATE users SET menu = ? WHERE id = ?`, raw, userFrom(r).ID); err != nil {
		apiError(w, 500, "internal")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
