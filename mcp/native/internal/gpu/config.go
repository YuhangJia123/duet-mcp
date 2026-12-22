package gpu

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type Config struct {
	Projects string            `json:"projects"`
	Runner   string            `json:"runner"`
	Allow    map[string][]int  `json:"allow"`
	Python   map[string]string `json:"python"`
	Launcher string            `json:"launcher,omitempty"`
}

type GrantContext struct {
	IDs []int  `json:"ids"`
	Cwd string `json:"cwd"`
	UID string `json:"uid"`
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return filepath.IsAbs(path) && err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

func (c Config) launcher() string {
	if c.Launcher != "" {
		return c.Launcher
	}
	if home := os.Getenv("DUET_HOME"); filepath.IsAbs(home) {
		return filepath.Join(home, "project-python")
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), "project-python")
}

func Available(c Config) bool {
	info, err := os.Stat(c.Projects)
	return runtime.GOOS == "linux" && filepath.IsAbs(c.Projects) && err == nil && info.IsDir() && executable(smi) && executable(c.Runner) && executable(c.launcher()) && len(c.Allow) > 0 && len(c.Python) > 0
}

func project(root, cwd string) (string, error) {
	if !filepath.IsAbs(root) || !filepath.IsAbs(cwd) {
		return "", errors.New("GPU tests require absolute project paths")
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return "", errors.New("GPU cwd must be a directory")
	}
	rel, err := filepath.Rel(root, cwd)
	if err != nil || !filepath.IsLocal(rel) || strings.HasPrefix(rel, ".") {
		return "", errors.New("GPU tests require a project subdirectory")
	}
	name, _, _ := strings.Cut(rel, string(filepath.Separator))
	return name, nil
}

func allowed(ids, allow []int) bool {
	for n, id := range ids {
		if id < 0 || !slices.Contains(allow, id) || slices.Contains(ids[:n], id) {
			return false
		}
	}
	return true
}

func Grant(c Config, cwd string, ids []int, parent *GrantContext) error {
	if len(ids) == 0 {
		return nil
	}
	if !Available(c) {
		return errors.New("no authorized Linux NVIDIA runner configured")
	}
	return validate(c, cwd, ids, parent)
}

func validate(c Config, cwd string, ids []int, parent *GrantContext) error {
	name, err := project(c.Projects, cwd)
	if err != nil {
		return err
	}
	if !allowed(ids, c.Allow[name]) || !executable(c.Python[name]) {
		return errors.New("GPU grant or interpreter unavailable for this project")
	}
	if parent != nil {
		parentName, err := project(c.Projects, parent.Cwd)
		if err != nil || parentName != name || !allowed(ids, parent.IDs) {
			return errors.New("GPU grant exceeds parent scope")
		}
	}
	return nil
}
