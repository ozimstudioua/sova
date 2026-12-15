package fsop

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"sort"
	"unicode/utf8"
)

type usageEntry struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Size    int64  `json:"size"`
	Files   int    `json:"files"`
	Skipped int    `json:"skipped"`
}

type usageReport struct {
	Entries []usageEntry `json:"entries"`
	Size    int64        `json:"size"`
	Files   int          `json:"files"`
	Skipped int          `json:"skipped"`
	Count   int          `json:"count"`
}

// Like du in Run, measure logical file sizes. Never descend through a link.
// Read in batches and retain only the largest MaxList immediate children.
func usage(root *os.Root, p string, enc *json.Encoder) error {
	if InTrash(p) {
		return errors.New("invalid path")
	}
	for dir := p; dir != "."; dir = path.Dir(dir) {
		st, err := root.Lstat(dir)
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return errors.New("not a directory")
		}
	}
	report := usageReport{Entries: []usageEntry{}}
	trim := func() {
		rows := report.Entries
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Size == rows[j].Size {
				return rows[i].Name < rows[j].Name
			}
			return rows[i].Size > rows[j].Size
		})
		report.Entries = rows[:min(len(rows), MaxList)]
	}
	var walk func(string, *usageEntry) error
	walk = func(dir string, parent *usageEntry) error {
		f, err := root.Open(dir)
		if err != nil {
			return err
		}
		defer f.Close()
		for {
			names, readErr := f.Readdirnames(256)
			for _, name := range names {
				child := path.Join(dir, name)
				if child == TrashDir {
					continue
				}
				st, err := root.Lstat(child)
				if err != nil || !utf8.ValidString(name) {
					report.Skipped++
					if parent != nil {
						parent.Skipped++
					}
					continue
				}
				row := parent
				if row == nil {
					row = &usageEntry{Name: name, Type: typeOf(st.Mode())}
				}
				switch {
				case st.IsDir():
					if err := walk(child, row); err != nil {
						row.Skipped++
						report.Skipped++
					}
				case st.Mode().IsRegular():
					row.Files++
					row.Size += st.Size()
				}
				if parent == nil {
					report.Count++
					report.Size += row.Size
					report.Files += row.Files
					report.Entries = append(report.Entries, *row)
					if len(report.Entries) >= 2*MaxList {
						trim()
					}
				}
			}
			if readErr == io.EOF {
				return nil
			}
			if readErr != nil {
				return readErr
			}
		}
	}
	if err := walk(p, nil); err != nil {
		return err
	}
	trim()
	return enc.Encode(report)
}
