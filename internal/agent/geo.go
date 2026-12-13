package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// GeoDB tells SOVA Analytics which country an address is in. It is DB-IP's
// free country list (CC BY 4.0, the module names the source), new each month.
// Nothing about visitors is sent: the whole list comes here.
const GeoDB = "/usr/local/lib/sova-geo/country.mmdb"

const geoMax = 64 << 20

var (
	geoURL  = "https://download.db-ip.com/free/dbip-country-lite-%s.mmdb.gz"
	geoHTTP = &http.Client{Timeout: 5 * time.Minute}
)

func handleGeoUpdate(ctx context.Context, _ json.RawMessage) (any, error) {
	return nil, updateGeo(ctx, GeoDB, time.Now().UTC())
}

// updateGeo gets this month's list, or the last one's while this month's is
// not out yet. A list that is already from this month stays.
func updateGeo(ctx context.Context, file string, now time.Time) error {
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	st, err := os.Stat(file)
	if err == nil && !st.ModTime().Before(month) {
		return nil
	}
	for _, m := range []time.Time{month, month.AddDate(0, -1, 0)} {
		if st != nil && !st.ModTime().Before(m) {
			return nil
		}
		var b []byte
		if b, err = fetchGeo(ctx, fmt.Sprintf(geoURL, m.Format("2006-01"))); err == nil {
			return putGeo(file, b, m)
		}
	}
	return err
}

func fetchGeo(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "sova-agent")
	resp, err := geoHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("country list: HTTP %d", resp.StatusCode)
	}
	gz, err := gzip.NewReader(io.LimitReader(resp.Body, geoMax))
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(gz, geoMax+1))
	if err != nil {
		return nil, err
	}
	if len(b) > geoMax || !bytes.Contains(b, []byte("\xab\xcd\xefMaxMind.com")) {
		return nil, errors.New("country list: not a database")
	}
	return b, nil
}

// putGeo replaces the file at once and dates it by its month.
func putGeo(file string, b []byte, month time.Time) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Chmod(0o644), f.Close(), os.Chtimes(f.Name(), month, month)); err != nil {
		return err
	}
	if err := errors.Join(os.Chmod(dir, 0o755), os.Rename(f.Name(), file)); err != nil {
		return err
	}
	markOwn(file)
	return nil
}
