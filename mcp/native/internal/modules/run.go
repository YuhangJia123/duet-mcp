package modules

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

func read(path string, v any) error {
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}

func Run(args []string, home string) error {
	if len(args) == 0 {
		return errors.New("missing module name")
	}
	cwd, e := os.Getwd()
	if e != nil {
		return e
	}
	var info struct{ Modules []string }
	if e = read(filepath.Join(home, "modules.json"), &info); e != nil && !os.IsNotExist(e) {
		return e
	}
	if e == nil && args[0] != "scratch" && !slices.Contains(info.Modules, args[0]) {
		return fmt.Errorf("optional module disabled: %s", args[0])
	}
	switch args[0] {
	case "research":
		var host struct{ Conda string }
		if e = read(filepath.Join(home, "host.json"), &host); e != nil {
			return e
		}
		return Research(host.Conda, args[1:], os.Stdout)
	case "cc-switch":
		if len(args) != 1 {
			return errors.New("usage: duet cc-switch")
		}
		return CCSwitch(os.Stdout)
	case "workspace":
		var policy struct{ Direct struct{ Limit int } }
		policy.Direct.Limit = 4
		if e = read(filepath.Join(home, "policies.json"), &policy); e != nil && !os.IsNotExist(e) {
			return e
		}
		return Workspace(cwd, policy.Direct.Limit, args[1:], os.Stdout)
	case "scratch":
		return Scratch(cwd, args[1:], os.Stdout)
	case "handoff":
		return handoff(home, cwd, args[1:], os.Stdin, os.Stdout)
	}
	return fmt.Errorf("unknown module: %s", args[0])
}
