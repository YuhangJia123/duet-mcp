package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"
)

// Research inspects existing Conda environments without executing their interpreters.
func Research(conda string, args []string, out io.Writer) error {
	if !slices.Equal(args, []string{"envs"}) {
		return errors.New("usage: duet research envs")
	}
	if !filepath.IsAbs(conda) {
		return errors.New("configure an absolute conda path in host.json")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, conda, "env", "list", "--json").Output()
	if err != nil {
		return fmt.Errorf("conda env list: %w", err)
	}
	return listEnvs(data, out)
}

func listEnvs(data []byte, out io.Writer) error {
	var result struct{ Envs []string }
	if err := json.Unmarshal(data, &result); err != nil {
		return err
	}
	if result.Envs == nil {
		return errors.New("missing envs array from conda")
	}
	for _, prefix := range result.Envs {
		python := filepath.Join(prefix, "bin", "python")
		if runtime.GOOS == "windows" {
			python = filepath.Join(prefix, "python.exe")
		}
		if st, err := os.Stat(python); err != nil || !st.Mode().IsRegular() {
			python = "(no Python)"
		}
		if _, err := fmt.Fprintf(out, "%s\t%s\n", prefix, python); err != nil {
			return err
		}
	}
	return nil
}

// CCSwitch reports presence only. The provider is resolved by the local CLI.
func CCSwitch(out io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	status := "not found"
	if st, err := os.Stat(filepath.Join(home, ".cc-switch")); err == nil && st.IsDir() {
		status = "present"
	}
	_, err = fmt.Fprintf(out, "CC Switch directory: %s\nWorker provider: local Codex CLI. No credentials imported.\n", status)
	return err
}
