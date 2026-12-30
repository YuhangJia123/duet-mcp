// Package session connects stateless stdio clients to one detached job owner.
// Each connection gets its own MCP handshake and request ID namespace.
package session

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A second launch with a different root or sandbox policy must not
// accidentally delegate work under a previous client's settings.
func policyFingerprint() string {
	var values []string
	for _, kv := range os.Environ() {
		// The host assigns fresh transport identifiers on every connection.
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "CODEX_MCP_PARENT_PID", "CODEX_MCP_PARENT_BINDING", "CODEX_MCP_NODE_PATH":
			continue
		}
		if strings.HasPrefix(kv, "CODEX_MCP_") || strings.HasPrefix(kv, "CODEX_BIN=") || strings.HasPrefix(kv, "CODEX_HOME=") {
			values = append(values, kv)
		}
	}
	slices.Sort(values)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(values, "\x00"))))
}

func endpoint(dir string) (string, error) {
	base, err := socketDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("expected absolute state directory")
	}
	digest := sha256.Sum256([]byte(filepath.Clean(dir)))
	return filepath.Join(base, fmt.Sprintf("%x", digest[:16])), nil
}

func Serve(ctx context.Context, dir string, handle func(context.Context, net.Conn)) error {
	return serve(ctx, dir, handle, false)
}

// ServeEphemeral serves a one-shot per-job endpoint and removes its lock file
// after closing the lock descriptor on shutdown so temporary IPC dirs do not
// accumulate empty lock files.
func ServeEphemeral(ctx context.Context, dir string, handle func(context.Context, net.Conn)) error {
	return serve(ctx, dir, handle, true)
}

func serve(ctx context.Context, dir string, handle func(context.Context, net.Conn), removeLock bool) error {
	path, err := endpoint(dir)
	if err != nil {
		return err
	}
	gate, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if removeLock {
		defer os.Remove(path + ".lock")
	}
	defer gate.Close()
	if err = lock(gate); err != nil {
		return fmt.Errorf("resident lock: %w", err)
	}
	// Only the sole lock owner may remove a socket left by a crashed resident.
	if st, e := os.Lstat(path); e == nil && st.Mode()&os.ModeSocket != 0 {
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	if err = os.WriteFile(path+".scope", []byte(policyFingerprint()), 0600); err != nil {
		return err
	}
	defer os.Remove(path + ".scope")
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer l.Close()
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func() {
			defer c.Close()
			stop := context.AfterFunc(ctx, func() { c.Close() })
			defer stop()
			handle(ctx, c)
		}()
	}
}

func Dial(dir string) (net.Conn, error) {
	p, err := endpoint(dir)
	if err != nil {
		return nil, err
	}
	return net.DialTimeout("unix", p, time.Second)
}

func Connect(dir string, args []string) (net.Conn, error) {
	checkScope := func(c net.Conn) (net.Conn, error) {
		p, err := endpoint(dir)
		if err != nil {
			c.Close()
			return nil, err
		}
		saved, err := os.ReadFile(p + ".scope")
		if err != nil || string(saved) != policyFingerprint() {
			c.Close()
			return nil, fmt.Errorf("resident uses different Codex settings, use a separate DUET_HOME or restart it after active jobs finish")
		}
		return c, nil
	}
	if c, e := Dial(dir); e == nil {
		return checkScope(c)
	}
	if _, e := endpoint(dir); e != nil {
		return nil, e
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	logPath := filepath.Join(dir, "resident.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.Command(exe, args...)
	cmd.Stderr = log
	detach(cmd)
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	go cmd.Wait()
	// Retry only the connection. An in-flight request must never be replayed.
	until := time.Now().Add(8 * time.Second)
	for time.Now().Before(until) {
		time.Sleep(40 * time.Millisecond)
		var c net.Conn
		c, err = Dial(dir)
		if err == nil {
			return checkScope(c)
		}
	}
	return nil, fmt.Errorf("resident unavailable (see %s): %w", logPath, err)
}

// Attach only to a live parent. Never start an orphan service.
func Child(dir string) error {
	var c net.Conn
	var err error
	for i := 0; i < 40; i++ {
		c, err = Dial(dir)
		if err == nil {
			defer c.Close()
			return bridge(c, os.Stdin, os.Stdout)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

func Proxy(dir string, args []string) error {
	return ProxyContext(context.Background(), dir, args)
}

func ProxyContext(ctx context.Context, dir string, args []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := Connect(dir, args)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	return bridge(c, os.Stdin, os.Stdout)
}

func bridge(c net.Conn, in io.Reader, out io.Writer) error {
	up := make(chan error, 1)
	go func() {
		_, err := io.Copy(c, in)
		if h, ok := c.(interface{ CloseWrite() error }); ok {
			h.CloseWrite()
		}
		up <- err
	}()
	down := make(chan error, 1)
	go func() { _, err := io.Copy(out, c); down <- err }()
	select {
	case err := <-down:
		return err
	case err := <-up:
		if err != nil {
			return err
		}
		select {
		case err := <-down:
			return err
		case <-time.After(time.Second):
			return nil
		}
	}
}

// TryLock holds a nonblocking exclusive lock until the descriptor closes.
func TryLock(f *os.File) error { return lock(f) }

// CleanStaleLocks removes unreferenced, unlocked empty *.lock files older than
// maxAge from the IPC socket directory. Active residents and live child sockets
// are never touched.
func CleanStaleLocks(maxAge time.Duration) int {
	base, err := socketDir()
	if err != nil {
		return 0
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".lock") || e.IsDir() {
			continue
		}
		p := filepath.Join(base, name)
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() != 0 || st.ModTime().After(cutoff) {
			continue
		}
		stem := strings.TrimSuffix(p, ".lock")
		if _, err := os.Lstat(stem); err == nil {
			continue
		}
		if _, err := os.Lstat(stem + ".scope"); err == nil {
			continue
		}
		f, err := os.OpenFile(p, os.O_RDWR, 0600)
		if err != nil {
			continue
		}
		if err := lock(f); err != nil {
			f.Close()
			continue
		}
		f.Close()
		if os.Remove(p) == nil {
			removed++
		}
	}
	return removed
}
