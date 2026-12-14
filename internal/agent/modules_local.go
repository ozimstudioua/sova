package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"sova/internal/buildinfo"
	"sova/internal/update"
)

// A local module is the server owner's own: root puts it in from the console,
// from a folder on this server. It needs no license and is open to
// administrators only. The panel cannot install one, only remove it, and the
// prefix keeps its name apart from every module of the product site.

const localPrefix = "x-"

// LocalModule reports whether the name is a local module's.
func LocalModule(name string) bool { return strings.HasPrefix(name, localPrefix) }

// moduleService is the module's unit. access loosens it by name and only for
// reading: every module stays without root and without a place to write but its own.
func moduleService(name string, access []string) (string, error) {
	proc, more := "invisible", ""
	for _, a := range access {
		switch a {
		case "processes":
			proc = "default"
		case "journal":
			more += "SupplementaryGroups=systemd-journal\n"
		default:
			return "", fmt.Errorf("unknown access %q in module.json", a)
		}
	}
	return fmt.Sprintf(moduleServiceUnit, name, proc, more), nil
}

// checkLocal reads the module in a folder and says what is wrong with it.
func checkLocal(src string) (ModuleInfo, error) {
	m, err := ReadModule(src)
	if err != nil {
		return m, err
	}
	if !update.ValidModule(m.Name) || !LocalModule(m.Name) {
		return m, fmt.Errorf("module.json: the name of a local module begins with %q", localPrefix)
	}
	if !update.ValidVersion(m.Version) {
		return m, errors.New("module.json: the version must be X.Y.Z")
	}
	if m.Clients {
		return m, errors.New("module.json: a local module is for administrators only, without clients")
	}
	if update.ValidVersion(buildinfo.Version) && update.Newer(m.MinPanel, buildinfo.Version) {
		return m, fmt.Errorf("this module needs SOVA %s or newer: update the panel first", m.MinPanel)
	}
	if _, err := moduleService(m.Name, m.Access); err != nil {
		return m, err
	}
	if st, err := os.Lstat(filepath.Join(src, "run")); err != nil || !st.Mode().IsRegular() {
		return m, errors.New("the folder has no program named run")
	}
	return m, nil
}

// copyPlain copies folders and regular files, nothing else: a link would
// bring in, or later show, a file from elsewhere.
func copyPlain(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, 0o644)
	})
}

// InstallLocalModule puts in or replaces the module in the folder src. Root's
// console calls it, never the panel.
func InstallLocalModule(ctx context.Context, src string) (ModuleInfo, error) {
	m, err := checkLocal(src)
	if err != nil {
		return m, err
	}
	if err := os.MkdirAll(ModulesDir, 0o755); err != nil {
		return m, err
	}
	tmp, err := os.MkdirTemp(ModulesDir, ".new-")
	if err != nil {
		return m, err
	}
	defer os.RemoveAll(tmp)
	fresh := filepath.Join(tmp, m.Name)
	if err := copyPlain(src, fresh); err != nil {
		return m, err
	}
	// What was copied counts, the folder may have changed meanwhile.
	if again, err := checkLocal(fresh); err != nil || again.Name != m.Name {
		return m, errors.Join(errors.New("the folder changed while it was copied"), err)
	}
	if err := openModes(fresh); err != nil {
		return m, err
	}
	dir := filepath.Join(ModulesDir, m.Name)
	was, _ := ReadModule(dir)
	return m, putModule(ctx, dir, fresh, was.Version, func(ctx context.Context) error { return startModule(ctx, m.Name) }, func(ctx context.Context) error { return removeModule(ctx, m.Name) })
}

// RemoveLocalModule takes a local module out; its settings stay.
func RemoveLocalModule(ctx context.Context, name string) error {
	if !update.ValidModule(name) || !LocalModule(name) {
		return errors.New("this is not a local module")
	}
	if _, err := os.Stat(filepath.Join(ModulesDir, name)); err != nil {
		return errors.New("no such module")
	}
	return removeModule(ctx, name)
}

// handleModuleOwn: the console has put in a local module, which is not news for
// the system watch. The agent keeps that record, so it is asked to write it.
func handleModuleOwn(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Name string `json:"name"`
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !update.ValidModule(p.Name) || !LocalModule(p.Name) {
		return nil, errors.New("bad module name")
	}
	ownModule(p.Name)
	return nil, nil
}
