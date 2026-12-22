package gpu

import (
	"context"
	"errors"
	"fmt"
	"github.com/buerka/codex-mcp/internal/modules"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func rootDir() string { return fmt.Sprintf("/tmp/duet-%d", os.Getuid()) }

func acquire(ctx context.Context, ids []int, count int) ([]int, []string, func(), error) {
	free, err := inventory(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	var locked []*os.File
	release := func() {
		for _, f := range locked {
			f.Close()
		}
	}
	var cards []int
	var minors []string
	for _, id := range ids {
		if _, ok := free[id]; !ok {
			continue
		}
		f, err := os.OpenFile(filepath.Join(rootDir(), fmt.Sprintf("gpu-%d.lock", id)), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			release()
			return nil, nil, nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				continue
			}
			release()
			return nil, nil, nil, err
		}
		locked = append(locked, f)
		cards = append(cards, id)
		if len(cards) == count {
			break
		}
	}
	if len(cards) == count {
		latest, err := inventory(ctx)
		if err != nil {
			release()
			return nil, nil, nil, err
		}
		for _, id := range cards {
			if minor, ok := latest[id]; ok && minor == free[id] {
				minors = append(minors, strconv.Itoa(minor))
			}
		}
		if len(minors) == count {
			return cards, minors, release, nil
		}
	}
	release()
	return nil, nil, nil, errors.New("GPU_BUSY: no idle authorized set")
}

func run(ctx context.Context, c Config, g GrantContext, in Input) (string, error) {
	if err := validate(c, g.Cwd, in.IDs, &g); err != nil {
		return "", err
	}
	uid := fmt.Sprintf("%x", randBytes())
	p, ino, err := modules.Create(uid, "main", "")
	if err != nil {
		return "", err
	}
	cards, minors, release, err := acquire(ctx, in.IDs, *in.Count)
	if err != nil {
		return "", err
	}
	defer release()
	projectName, err := project(c.Projects, g.Cwd)
	if err != nil {
		return "", err
	}
	out := filepath.Join(p, fmt.Sprintf("gpu-%x", randBytes()))
	args := []string{"gpu:" + strings.Join(minors, ","), "--worker-readonly", out, strconv.FormatUint(ino, 10)}
	cmd := exec.CommandContext(ctx, c.Runner, append(args, in.Args...)...)
	cmd.Dir = g.Cwd
	cmd.Env = []string{"PATH=/usr/bin:/bin", "DUET_PROJECT_PYTHON=" + c.Python[projectName], "DUET_PYTHON_LAUNCHER=" + c.launcher()}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 3 * time.Second
	var tail outputTail
	cmd.Stdout, cmd.Stderr = &tail, &tail
	started := time.Now()
	err = cmd.Run()
	status := "OK"
	if err != nil {
		status = "FAILED"
		if ctx.Err() != nil {
			status = ctx.Err().Error()
		}
	}
	return fmt.Sprintf("GPU %v %s elapsed=%.2fs\noutputs=%s scratch_uid=%s\n%s", cards, status, time.Since(started).Seconds(), out, uid, tail.String()), err
}
