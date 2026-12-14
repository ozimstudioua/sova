package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Copies of an app: its volumes, its folder and its compose file, with the
// exact images it ran on. The app is stopped while the copy is made, so a
// database in it is whole. Copies stay on this server, the newest dockerKeep.

var dockerCopyRe = regexp.MustCompile(`^\d{8}-\d{6}$`)

type dockerCopyMeta struct {
	Why     string            `json:"why"`
	Volumes []string          `json:"volumes"` // full names
	Images  map[string]string `json:"images"`  // service -> name@digest
	Ports   []DockerPort      `json:"ports"`
	Memory  *int              `json:"memory_mb,omitempty"` // nil in copies made before 0.3.52, see measureCopies
}

func dockerCopyDir(name, id string) string { return filepath.Join(DockerBackups, name, id) }

// dockerCopies lists the finished copies, the newest first. One being made has
// another name until it is whole.
func dockerCopies(name string) []DockerCopy {
	out := []DockerCopy{}
	dirs, _ := os.ReadDir(filepath.Join(DockerBackups, name))
	for _, d := range slices.Backward(dirs) {
		if !dockerCopyRe.MatchString(d.Name()) {
			continue
		}
		var m dockerCopyMeta
		if readJSONFile(filepath.Join(dockerCopyDir(name, d.Name()), "copy.json"), &m) != nil {
			continue
		}
		memory := -1
		if m.Memory != nil {
			memory = *m.Memory
		}
		out = append(out, DockerCopy{d.Name(), treeSize(dockerCopyDir(name, d.Name())), m.Why, memory})
	}
	return out
}

// measureCopies writes down for older copies what memory the app in them may
// use: it is in the settings they hold.
func measureCopies(ctx context.Context) {
	files, _ := filepath.Glob(DockerBackups + "/*/*/copy.json")
	for _, f := range files {
		dir := filepath.Dir(f)
		name := filepath.Base(filepath.Dir(dir))
		if !ValidDockerApp(name) || !dockerCopyRe.MatchString(filepath.Base(dir)) {
			continue
		}
		func() {
			defer lockDocker(name)()
			var m dockerCopyMeta
			if readJSONFile(f, &m) != nil || m.Memory != nil {
				return
			}
			tmp, err := os.MkdirTemp(dir, ".app")
			if err != nil {
				return
			}
			defer os.RemoveAll(tmp)
			if _, err := run(ctx, time.Minute, "tar", "--no-same-owner", "-C", tmp, "-xzf", filepath.Join(dir, "app.tar.gz"), "./app.json"); err != nil {
				return
			}
			var app DockerApp
			if readJSONFile(filepath.Join(tmp, "app.json"), &app) != nil {
				return
			}
			memory := DockerMemory(app.Limits)
			m.Memory = &memory
			_ = writeJSONFile(f, m)
		}()
	}
}

func treeSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// dockerVolumes are the app's named volumes: full name -> folder.
func dockerVolumes(ctx context.Context, name string) (map[string]string, error) {
	out, err := dockerRun(ctx, time.Minute, nil, "volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+dockerProject(name))
	if err != nil {
		return nil, err
	}
	res := map[string]string{}
	for _, v := range strings.Fields(string(out)) {
		b, err := dockerRun(ctx, time.Minute, nil, "volume", "inspect", "--format", "{{json .}}", v)
		if err != nil {
			return nil, err
		}
		var x struct {
			Name, Driver, Mountpoint string
			Options                  map[string]string
		}
		if err := json.Unmarshal(b, &x); err != nil {
			return nil, err
		}
		if x.Driver != "local" || len(x.Options) > 0 || !filepath.IsAbs(x.Mountpoint) || !dockerThingRe.MatchString(x.Name) {
			return nil, fmt.Errorf("the volume %s is not a plain one", v)
		}
		res[x.Name] = x.Mountpoint
	}
	return res, nil
}

// dockerDigests names the images the app's containers run on, by content.
func dockerDigests(ctx context.Context, name string) (ids, refs map[string]string, err error) {
	list, err := dockerPS(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	ids, refs = map[string]string{}, map[string]string{}
	for _, c := range list {
		out, err := dockerRun(ctx, time.Minute, nil, "inspect", "--format", "{{.Image}}", c.ID)
		if err != nil {
			return nil, nil, err
		}
		id := strings.TrimSpace(string(out))
		ids[c.Service] = id
		if out, err = dockerRun(ctx, time.Minute, nil, "image", "inspect", "--format", "{{json .RepoDigests}}", id); err != nil {
			return nil, nil, err
		}
		var digests []string
		if json.Unmarshal(out, &digests) == nil && len(digests) > 0 {
			refs[c.Service] = digests[0]
		}
	}
	return ids, refs, nil
}

func tarDir(ctx context.Context, src, dst string) error {
	out, err := run(ctx, 6*time.Hour, "tar", "--numeric-owner", "--xattrs", "--acls", "--sparse", "-C", src, "-I", "gzip -1", "-cf", dst, ".")
	if err != nil {
		return fmt.Errorf("tar: %s", tailText(string(out), 500))
	}
	return nil
}

// copyDocker makes a copy beside the app's others and drops the oldest.
func copyDocker(ctx context.Context, name, why string) (id string, err error) {
	id = time.Now().UTC().Format("20060102-150405")
	dir := dockerCopyDir(name, id)
	if err := copyDockerTo(ctx, name, why, dir); err != nil {
		return "", err
	}
	for i, c := range dockerCopies(name) {
		if i >= dockerKeep {
			_ = os.RemoveAll(dockerCopyDir(name, c.ID))
		}
	}
	return id, nil
}

// dockerCacheLabel on a volume in a compose file keeps it out of copies.
const dockerCacheLabel = "sova.cache=true"

// copyDockerTo makes a copy in dir, which appears when it is whole; the app
// runs again afterwards if it ran before.
func copyDockerTo(ctx context.Context, name, why, dir string) (err error) {
	list, err := dockerPS(ctx, name)
	if err != nil {
		return err
	}
	_, refs, err := dockerDigests(ctx, name)
	if err != nil {
		return err
	}
	vols, err := dockerVolumes(ctx, name)
	if err != nil {
		return err
	}
	// What an app can download again only makes its stop longer.
	caches, err := dockerRun(ctx, time.Minute, nil, "volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+dockerProject(name), "--filter", "label="+dockerCacheLabel)
	if err != nil {
		return err
	}
	for _, v := range strings.Fields(string(caches)) {
		delete(vols, v)
	}
	files := filepath.Join(dockerDir(name), "files")
	need := treeSize(files)
	for _, dir := range vols {
		need += treeSize(dir)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	// Room for the copy as if nothing got smaller, and a little over.
	if free := diskFreeMB(filepath.Dir(dir)); int(need>>20)+200 > free {
		return fmt.Errorf("not enough disk space for a copy: %d MB needed, %d MB free", int(need>>20)+200, free)
	}
	// The mark is for an agent stopped in the middle: it names the containers
	// that ran. The others were stopped on purpose and stay so.
	mark := filepath.Join(dockerDir(name), "copying")
	var ran []string
	_ = readJSONFile(mark, &ran)
	for _, c := range list {
		if (c.State == "running" || c.State == "restarting") && !slices.Contains(ran, c.ID) {
			ran = append(ran, c.ID)
		}
	}
	if len(ran) > 0 {
		if err := writeJSONFile(mark, ran); err != nil {
			return err
		}
		// Started again whatever happens, also when the task is cut short.
		defer func() {
			c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
			defer cancel()
			if serr := startStopped(c, name, ran); serr != nil {
				err = errors.Join(err, fmt.Errorf("start after the copy: %w", serr))
				return // the mark stays: resumeDocker tries again
			}
			_ = os.Remove(mark)
		}()
		if _, err := compose(ctx, 5*time.Minute, name, "now", "stop"); err != nil {
			return err
		}
	}
	tmp := dir + ".part"
	defer os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	memory := DockerMemory(dockerAppInfo(name).Limits)
	meta := dockerCopyMeta{Why: why, Volumes: []string{}, Images: refs, Ports: appPorts(name), Memory: &memory}
	for v, src := range vols {
		meta.Volumes = append(meta.Volumes, v)
		if err := tarDir(ctx, src, filepath.Join(tmp, "volume-"+v+".tar.gz")); err != nil {
			return err
		}
	}
	slices.Sort(meta.Volumes)
	if err := errors.Join(
		tarDir(ctx, files, filepath.Join(tmp, "files.tar.gz")),
		tarDir(ctx, filepath.Join(dockerDir(name), "now"), filepath.Join(tmp, "app.tar.gz")),
		writeJSONFile(filepath.Join(tmp, "copy.json"), meta)); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}

// startStopped starts an app stopped for a copy. When its stop was cut short,
// Docker is still carrying it out, and a start in the meantime does nothing:
// stopping once more waits for the end of that.
func startStopped(ctx context.Context, name string, ran []string) error {
	if _, err := compose(ctx, 5*time.Minute, name, "now", "stop"); err != nil {
		return err
	}
	list, err := dockerPS(ctx, name)
	if err != nil {
		return err
	}
	// Compose starts them in their order; a part of them it does not start
	// without what they depend on, which may be stopped on purpose.
	ran = slices.DeleteFunc(slices.Clone(ran), func(id string) bool {
		return !containerRe.MatchString(id) || !slices.ContainsFunc(list, func(c composePS) bool { return c.ID == id })
	})
	if len(ran) == 0 {
		return nil
	}
	if len(ran) == len(list) {
		_, err = compose(ctx, 10*time.Minute, name, "now", "start")
	} else {
		_, err = dockerRun(ctx, 10*time.Minute, nil, append([]string{"start"}, ran...)...)
	}
	return err
}

// keepDocker looks after apps left down by a copy, when the agent starts and
// every minute: Docker itself may not be up yet, or be too busy to answer.
func keepDocker(ctx context.Context, log *slog.Logger) {
	for _, name := range dockerApps() {
		unlock := lockDocker(name)
		healDocker(name)
		markDocker(name)
		unlock()
	}
	parts, _ := filepath.Glob(DockerBackups + "/*/*.part")
	for _, p := range parts {
		unlock := lockDocker(filepath.Base(filepath.Dir(p)))
		_ = os.RemoveAll(p)
		unlock()
	}
	measureCopies(ctx)
	for {
		resumeDocker(ctx, log)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// markDocker gives an ID to an app installed before there were any.
func markDocker(name string) {
	id := dockerID(name)
	for _, v := range []string{"now", "next", "prev"} {
		file := filepath.Join(dockerDir(name), v, "app.json")
		var app DockerApp
		if readJSONFile(file, &app) == nil && app.ID == "" {
			app.ID = id
			_ = writeJSONFile(file, app)
		}
	}
}

// resumeDocker starts the apps an agent stopped for a copy and then, cut short
// itself, never started again.
func resumeDocker(ctx context.Context, log *slog.Logger) {
	for _, name := range dockerApps() {
		func() {
			if _, err := os.Stat(filepath.Join(dockerDir(name), "copying")); err != nil {
				return
			}
			defer lockDocker(name)()
			mark := filepath.Join(dockerDir(name), "copying")
			var ran []string
			if err := readJSONFile(mark, &ran); err != nil {
				return
			}
			if err := startStopped(ctx, name, ran); err != nil {
				log.Warn("app stopped for a copy", "app", name, "err", err)
				return
			}
			_ = os.Remove(mark)
			log.Info("app started again after a copy was cut short", "app", name)
		}()
	}
}

type DockerCopyParams struct {
	Name string `json:"name"`
	ID   string `json:"id"`
	// Clients, for a restore: ports that sites of clients lead to.
	Clients []int `json:"clients,omitempty"`
}

func handleDockerCopy(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerNameParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) {
		return nil, errors.New("bad app name")
	}
	defer lockDocker(p.Name)()
	id, err := copyDocker(ctx, p.Name, "manual")
	return DockerSteps{[]string{"copy " + id}}, err
}

func handleDockerCopyDrop(_ context.Context, raw json.RawMessage) (any, error) {
	var p DockerCopyParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) || !dockerCopyRe.MatchString(p.ID) {
		return nil, errors.New("bad copy")
	}
	defer lockDocker(p.Name)()
	err := os.RemoveAll(dockerCopyDir(p.Name, p.ID))
	_ = os.Remove(filepath.Join(DockerBackups, p.Name)) // only when it is empty
	return nil, err
}

func handleDockerRestore(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerCopyParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) || !dockerCopyRe.MatchString(p.ID) {
		return nil, errors.New("bad copy")
	}
	defer lockDocker(p.Name)()
	return DockerSteps{[]string{"restored " + p.ID}}, restoreDocker(ctx, p.Name, p.ID, p.Clients)
}

// restoreDocker puts an app back as it was in a copy: the file, the images and
// the data. Everything is checked before anything is replaced.
func restoreDocker(ctx context.Context, name, id string, clients []int) error {
	src := dockerCopyDir(name, id)
	var meta dockerCopyMeta
	if err := readJSONFile(filepath.Join(src, "copy.json"), &meta); err != nil {
		return fmt.Errorf("no such copy: %w", err)
	}
	for _, v := range meta.Volumes {
		if !dockerThingRe.MatchString(v) || !strings.HasPrefix(v, dockerProject(name)+"_") {
			return errors.New("the copy is of another app")
		}
	}
	archives, _ := filepath.Glob(src + "/*.tar.gz")
	if len(archives) != len(meta.Volumes)+2 {
		return errors.New("the copy is not whole")
	}
	for _, f := range archives {
		if out, err := run(ctx, 3*time.Hour, "gzip", "-t", f); err != nil {
			return fmt.Errorf("the copy is damaged: %s", tailText(string(out), 300))
		}
	}
	dir := dockerDir(name)
	untar := func(archive, dst string) error {
		out, err := run(ctx, 6*time.Hour, "tar", "--numeric-owner", "--xattrs", "--acls", "-C", dst, "-xpzf", filepath.Join(src, archive))
		if err != nil {
			return fmt.Errorf("tar: %s", tailText(string(out), 500))
		}
		return nil
	}
	if err := os.MkdirAll(DockerRoot, 0o700); err != nil {
		return err
	}
	next := filepath.Join(dir, "back")
	defer func() { // refused: a removed app leaves no folder under its name
		_ = os.RemoveAll(next)
		if list, _ := os.ReadDir(dir); len(list) == 1 && list[0].Name() == "files" {
			_ = os.Remove(filepath.Join(dir, "files")) // both only when empty
			_ = os.Remove(dir)
		}
	}()
	if err := errors.Join(os.RemoveAll(next), os.MkdirAll(next, 0o700), os.MkdirAll(filepath.Join(dir, "files"), 0o700)); err != nil {
		return err
	}
	if err := untar("app.tar.gz", next); err != nil {
		return err
	}
	// Its images, pinned until the next update.
	text, err := os.ReadFile(filepath.Join(next, "compose.yaml"))
	if err != nil {
		return err
	}
	var app DockerApp
	if err := readJSONFile(filepath.Join(next, "app.json"), &app); err != nil {
		return err
	}
	app.Pins = meta.Images
	if app.ID == "" { // a copy from before there were IDs
		app.ID = dockerID(name)
	}
	tree, err := composeTree(string(text))
	if err != nil {
		return err
	}
	if err := errors.Join(fitTree(tree, app.Limits, app.Pins), writeJSONFile(filepath.Join(next, "run.json"), tree), writeJSONFile(filepath.Join(next, "app.json"), app)); err != nil {
		return err
	}
	ports, err := checkDocker(ctx, name, "back", app.Public)
	if err != nil {
		return err
	}
	if err := clientsPort(ports, appPorts(name), clients); err != nil {
		p := err.(*DockerProblem)
		return fmt.Errorf("a client's site leads to port %s of this app: give that site another port first", p.Value)
	}
	if err := pullDocker(ctx, name, "back"); err != nil {
		return fmt.Errorf("download of the images: %w", err)
	}

	now := filepath.Join(dir, "now")
	if _, err := os.Stat(now); err == nil {
		if _, err := compose(ctx, 5*time.Minute, name, "now", "down", "--remove-orphans"); err != nil {
			return err
		}
	}
	// Settings saved and never started are of the state being left.
	if err := errors.Join(swapDocker(name, "back"), os.RemoveAll(filepath.Join(dir, "next")), os.RemoveAll(filepath.Join(dir, "prev"))); err != nil {
		return err
	}
	if _, err := compose(ctx, 10*time.Minute, name, "now", "up", "--no-start"); err != nil {
		return err
	}
	vols, err := dockerVolumes(ctx, name)
	if err != nil {
		return err
	}
	for _, v := range meta.Volumes {
		dst, ok := vols[v]
		if !ok {
			return fmt.Errorf("no volume %s", v)
		}
		if err := errors.Join(emptyDir(dst), untar("volume-"+v+".tar.gz", dst)); err != nil {
			return err
		}
	}
	files := filepath.Join(dir, "files")
	if err := errors.Join(emptyDir(files), untar("files.tar.gz", files)); err != nil {
		return err
	}
	return startDocker(ctx, name)
}

// emptyDir removes what is in a folder and leaves the folder.
func emptyDir(dir string) error {
	list, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range list {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// unpinned writes the app's version as it is now, but on its tags again.
func unpinned(name, version string) error {
	now, to := filepath.Join(dockerDir(name), "now"), filepath.Join(dockerDir(name), version)
	var app DockerApp
	if err := readJSONFile(filepath.Join(now, "app.json"), &app); err != nil {
		return errors.New("no such app")
	}
	app.Pins = nil
	text, err := os.ReadFile(filepath.Join(now, "compose.yaml"))
	if err != nil {
		return err
	}
	env, err := os.ReadFile(filepath.Join(now, "env.json"))
	if err != nil {
		return err
	}
	tree, err := composeTree(string(text))
	if err != nil {
		return err
	}
	if err := fitTree(tree, app.Limits, nil); err != nil {
		return err
	}
	return errors.Join(os.RemoveAll(to), os.MkdirAll(to, 0o700),
		writeJSONFile(to+"/run.json", tree), writeJSONFile(to+"/app.json", app),
		os.WriteFile(to+"/env.json", env, 0o600), os.WriteFile(to+"/compose.yaml", text, 0o600))
}

// holdImages pins what is in now to the images it runs on: its tags have just
// been given to newer ones.
func holdImages(ctx context.Context, name string) error {
	_, refs, err := dockerDigests(ctx, name)
	if err != nil {
		return err
	}
	now := filepath.Join(dockerDir(name), "now")
	var app DockerApp
	var tree map[string]any
	if err := errors.Join(readJSONFile(now+"/app.json", &app), readJSONFile(now+"/run.json", &tree)); err != nil {
		return err
	}
	app.Pins = refs
	if err := fitTree(tree, nil, refs); err != nil {
		return err
	}
	return errors.Join(writeJSONFile(now+"/run.json", tree), writeJSONFile(now+"/app.json", app))
}

type DockerUpdateParams struct {
	Name string `json:"name"`
	// NoCopy: for an app whose data the server has no room to copy.
	NoCopy bool `json:"no_copy,omitempty"`
}

// handleDockerUpdate takes newer images of the same tags. When there are any,
// the app is copied first, and the copy comes back if it does not start.
func handleDockerUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerUpdateParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) {
		return nil, errors.New("bad app name")
	}
	defer lockDocker(p.Name)()
	if _, err := os.Stat(filepath.Join(dockerDir(p.Name), "next")); err == nil {
		return nil, errors.New("changed settings have not been started yet")
	}
	defer os.RemoveAll(filepath.Join(dockerDir(p.Name), "fresh"))
	if err := unpinned(p.Name, "fresh"); err != nil {
		return nil, err
	}
	if _, err := compose(ctx, 40*time.Minute, p.Name, "fresh", "pull", "--quiet"); err != nil {
		return nil, fmt.Errorf("download of the images: %w", err)
	}
	fresh, err := dockerFresh(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	if len(fresh) == 0 {
		return DockerSteps{[]string{"already the newest"}}, nil
	}
	res := DockerSteps{[]string{"newer images: " + strings.Join(fresh, ", ")}}
	if p.NoCopy {
		// The data stays as the new version leaves it; only the images go back.
		if err := holdImages(ctx, p.Name); err != nil {
			return nil, err
		}
		if err := swapDocker(p.Name, "fresh"); err != nil {
			return nil, err
		}
		if err := startOrBack(ctx, p.Name); err != nil {
			return nil, err
		}
		res.Steps = append(res.Steps, "updated without a copy")
		return res, nil
	}
	id, err := copyDocker(ctx, p.Name, "update")
	if err != nil {
		return nil, fmt.Errorf("nothing was changed, the copy before the update failed: %w", err)
	}
	res.Steps = append(res.Steps, "copy "+id)
	if err := swapDocker(p.Name, "fresh"); err != nil {
		return nil, err
	}
	if err := startDocker(ctx, p.Name); err != nil {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Hour)
		defer cancel()
		if back := restoreDocker(c, p.Name, id, nil); back != nil {
			return nil, fmt.Errorf("%w\nand the copy %s could not be put back: %v", err, id, back)
		}
		return nil, fmt.Errorf("the version from before is back: %w", err)
	}
	res.Steps = append(res.Steps, "updated")
	return res, nil
}

// dockerFresh names the services whose image is newer than what runs.
func dockerFresh(ctx context.Context, name string) ([]string, error) {
	ids, _, err := dockerDigests(ctx, name)
	if err != nil {
		return nil, err
	}
	b, err := compose(ctx, time.Minute, name, "fresh", "config", "--format", "json")
	if err != nil {
		return nil, err
	}
	var m composeModel
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	var out []string
	for svc, s := range m.Services {
		id, err := dockerRun(ctx, time.Minute, nil, "image", "inspect", "--format", "{{.Id}}", s.Image)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(id)) != ids[svc] {
			out = append(out, svc)
		}
	}
	slices.Sort(out)
	return out, nil
}

type DockerRemoveParams struct {
	Name string `json:"name"`
	Copy bool   `json:"copy"` // keep a last copy
}

// handleDockerRemove takes away the app with its data; its copies stay.
func handleDockerRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	var p DockerRemoveParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) {
		return nil, errors.New("bad app name")
	}
	defer lockDocker(p.Name)()
	res := DockerSteps{Steps: []string{}}
	dir := dockerDir(p.Name)
	if _, err := os.Stat(filepath.Join(dir, "now")); err == nil {
		if p.Copy {
			// Stopped first: the copy must not start it again for nothing.
			if _, err := compose(ctx, 5*time.Minute, p.Name, "now", "stop"); err != nil {
				return nil, err
			}
			id, err := copyDocker(ctx, p.Name, "remove")
			if err != nil {
				return nil, fmt.Errorf("the app was stopped, but not removed, the copy failed: %w", err)
			}
			res.Steps = append(res.Steps, "copy "+id)
		}
		if _, err := compose(ctx, 10*time.Minute, p.Name, "now", "down", "-v", "--remove-orphans"); err != nil {
			return nil, err
		}
	}
	res.Steps = append(res.Steps, "removed")
	return res, os.RemoveAll(dir)
}

// ---- in the panel's backup plans ----

type BackupDockerParams struct {
	Run  string `json:"run"`
	Name string `json:"name"`
}

func handleBackupDocker(ctx context.Context, raw json.RawMessage) (any, error) {
	var p BackupDockerParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) {
		return nil, errors.New("bad app name")
	}
	dir, err := ensureRunDir(p.Run)
	if err != nil {
		return nil, err
	}
	defer lockDocker(p.Name)()
	tmp := filepath.Join(dir, ".docker-"+p.Name)
	defer os.RemoveAll(tmp)
	_ = os.RemoveAll(tmp)
	if err := copyDockerTo(ctx, p.Name, "plan", tmp); err != nil {
		return nil, err
	}
	out := filepath.Join(dir, "docker-"+p.Name+".tar")
	if b, err := run(ctx, 6*time.Hour, "tar", "--remove-files", "-C", tmp, "-cf", out, "."); err != nil {
		_ = os.Remove(out)
		return nil, fmt.Errorf("tar: %s", tailText(string(b), 500))
	}
	it, err := finishItem(out)
	if err == nil {
		it.AppID = dockerAppInfo(p.Name).ID
	}
	return it, err
}

type BackupRestoreDockerParams struct {
	BackupFileParams
	Name    string `json:"name"`
	AppID   string `json:"app_id"`            // the installation the archive was made of
	Clients []int  `json:"clients,omitempty"` // see DockerCopyParams
}

var dockerCopyFileRe = regexp.MustCompile(`^(copy\.json|app\.tar\.gz|files\.tar\.gz|volume-[a-zA-Z0-9][a-zA-Z0-9_.-]*\.tar\.gz)$`)

// sameDocker: nothing is under the name, or the very app a copy was made of.
func sameDocker(name, id string) error {
	if x := dockerAppInfo(name); !x.Removed && (id == "" || x.ID != id) {
		return fmt.Errorf("another app has the name %s now, and its data would be lost: delete that app first, then restore", name)
	}
	return nil
}

func handleRestoreDocker(ctx context.Context, raw json.RawMessage) (any, error) {
	var p BackupRestoreDockerParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !ValidDockerApp(p.Name) || plainName(p.File) != "docker-"+p.Name+".tar" {
		return nil, errors.New("this archive belongs to another app")
	}
	if p.SHA256 == "" {
		return nil, errors.New("the archive's checksum is not known: not restored")
	}
	if err := sameDocker(p.Name, p.AppID); err != nil { // before a long download
		return nil, err
	}
	archive, done, err := openBackup(ctx, p.BackupFileParams)
	if err != nil {
		return nil, err
	}
	defer done()
	defer lockDocker(p.Name)()
	if err := sameDocker(p.Name, p.AppID); err != nil {
		return nil, err
	}
	id := time.Now().UTC().Format("20060102-150405")
	dir := dockerCopyDir(p.Name, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	defer func() {
		_ = os.RemoveAll(dir)
		_ = os.Remove(filepath.Dir(dir)) // only when there are no other copies
	}()
	if st, err := os.Stat(archive); err != nil {
		return nil, err
	} else if free := diskFreeMB(dir); int(st.Size()>>19)+200 > free { // itself, and what is in it
		return nil, fmt.Errorf("not enough disk space: %d MB needed, %d MB free", int(st.Size()>>19)+200, free)
	}
	if out, err := run(ctx, 6*time.Hour, "tar", "--no-same-owner", "-C", dir, "-xf", archive); err != nil {
		return nil, fmt.Errorf("tar: %s", tailText(string(out), 500))
	}
	list, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range list {
		if !e.Type().IsRegular() || !dockerCopyFileRe.MatchString(e.Name()) {
			return nil, fmt.Errorf("the archive has something foreign in it: %s", e.Name())
		}
	}
	return nil, restoreDocker(ctx, p.Name, id, p.Clients)
}
