// Package gpu mediates opt-in tests on a site's isolated NVIDIA runner.
package gpu

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const smi = "/usr/bin/nvidia-smi"

func inventory(ctx context.Context) (map[int]int, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	query := func(fields string) (string, error) {
		cmd := exec.CommandContext(ctx, smi, "--query-"+fields, "--format=csv,noheader,nounits")
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		data, err := cmd.Output()
		return string(data), err
	}
	paths, err := filepath.Glob("/proc/driver/nvidia/gpus/*/information")
	if err != nil {
		return nil, err
	}
	minors := map[string]int{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		fields := map[string]string{}
		for line := range strings.SplitSeq(string(data), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok {
				fields[k] = strings.TrimSpace(v)
			}
		}
		n, err := strconv.Atoi(fields["Device Minor"])
		if err == nil && n >= 0 {
			minors[fields["GPU UUID"]] = n
		}
	}
	rows, err := query("gpu=index,uuid,memory.used,utilization.gpu")
	if err != nil {
		return nil, fmt.Errorf("GPU inventory: %w", err)
	}
	apps, err := query("compute-apps=gpu_uuid")
	if err != nil {
		return nil, fmt.Errorf("GPU process inventory: %w", err)
	}
	return idle(rows, apps, minors), nil
}

func idle(rows, apps string, minors map[string]int) map[int]int {
	busy := map[string]bool{}
	for _, id := range strings.Fields(apps) {
		busy[id] = true
	}
	free := map[int]int{}
	for line := range strings.SplitSeq(rows, "\n") {
		fields := strings.Split(line, ",")
		if len(fields) != 4 {
			continue
		}
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		id, errID := strconv.Atoi(fields[0])
		uuid := fields[1]
		mem, errMem := strconv.Atoi(fields[2])
		minor, ok := minors[uuid]
		if ok && minor >= 0 && errID == nil && id >= 0 && errMem == nil && mem >= 0 && mem <= 32 && fields[3] == "0" && !busy[uuid] && strings.HasPrefix(uuid, "GPU-") {
			free[id] = minor
		}
	}
	return free
}
