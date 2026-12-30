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

type duetSettings struct {
	Modules   []string `json:"modules"`
	Conda     string   `json:"conda"`
	Providers map[string]struct {
		MaxConcurrency int `json:"max_concurrency"`
		Channels       []struct {
			MaxConcurrency int  `json:"max_concurrency"`
			Disabled       bool `json:"disabled"`
		} `json:"channels"`
	} `json:"providers"`
}

func Run(args []string, home string) error {
	if len(args) == 0 {
		return errors.New("missing module name")
	}
	cwd, e := os.Getwd()
	if e != nil {
		return e
	}
	var cfg duetSettings
	if e = read(filepath.Join(home, "duet.json"), &cfg); e != nil && !os.IsNotExist(e) {
		return e
	}
	if cfg.Modules != nil && args[0] != "scratch" && !slices.Contains(cfg.Modules, args[0]) {
		return fmt.Errorf("optional module disabled: %s", args[0])
	}
	switch args[0] {
	case "research":
		return Research(cfg.Conda, args[1:], os.Stdout)
	case "cc-switch":
		if len(args) != 1 {
			return errors.New("usage: duet cc-switch")
		}
		return CCSwitch(os.Stdout)
	case "workspace":
		limit := 0
		for _, p := range cfg.Providers {
			cap := p.MaxConcurrency
			if len(p.Channels) > 0 {
				cap = 0
				for _, ch := range p.Channels {
					if !ch.Disabled {
						n := ch.MaxConcurrency
						if n <= 0 {
							n = p.MaxConcurrency
						}
						if n <= 0 {
							n = 4
						}
						cap += n
					}
				}
			}
			if cap > limit {
				limit = cap
			}
		}
		if limit <= 0 {
			limit = 4
		}
		return Workspace(cwd, limit, args[1:], os.Stdout)
	case "scratch":
		return Scratch(cwd, args[1:], os.Stdout)
	case "handoff":
		return handoff(home, cwd, args[1:], os.Stdin, os.Stdout)
	}
	return fmt.Errorf("unknown module: %s", args[0])
}
