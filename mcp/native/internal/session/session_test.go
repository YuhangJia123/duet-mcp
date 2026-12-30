package session

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReattach(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var jobs atomic.Int32
	finish := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, dir, func(ctx context.Context, c net.Conn) {
			r := bufio.NewScanner(c)
			for r.Scan() {
				switch r.Text() {
				case "run":
					jobs.Add(1)
					go func() {
						select {
						case <-finish:
							jobs.Add(-1)
						case <-ctx.Done():
						}
					}()
					fmt.Fprintln(c, "started")
				case "count":
					fmt.Fprintln(c, jobs.Load())
				}
			}
		})
	}()
	dial := func() net.Conn {
		deadline := time.Now().Add(3 * time.Second)
		for {
			c, e := Dial(dir)
			if e == nil {
				c.SetDeadline(time.Now().Add(5 * time.Second))
				return c
			}
			select {
			case err := <-done:
				t.Fatal(err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal(e)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	ask := func(c net.Conn, cmd, want string) {
		t.Helper()
		if _, e := fmt.Fprintln(c, cmd); e != nil {
			t.Fatal(e)
		}
		s, e := bufio.NewReader(c).ReadString('\n')
		if e != nil || strings.TrimSpace(s) != want {
			t.Fatalf("%s got %q: %v", cmd, s, e)
		}
	}
	c := dial()
	ask(c, "run", "started")
	c.Close()
	a, b := dial(), dial()
	defer a.Close()
	defer b.Close()
	ask(a, "count", "1")
	ask(b, "count", "1")
	contender, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if err := Serve(contender, dir, nil); err == nil || !strings.Contains(err.Error(), "resident lock") {
		t.Fatalf("second resident should be rejected: %v", err)
	}
	ask(a, "count", "1")
	close(finish)
	deadline := time.Now().Add(time.Second)
	for jobs.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	ask(b, "count", "0")
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("resident failed to stop")
	}
}

func TestAutoStart(t *testing.T) {
	if dir := os.Getenv("DUET_TEST_SESSION_HELPER"); dir != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := Serve(ctx, dir, func(_ context.Context, c net.Conn) {
			s := bufio.NewScanner(c)
			for s.Scan() {
				if s.Text() == "quit" {
					cancel()
					return
				}
				fmt.Fprintln(c, os.Getpid())
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	t.Setenv("DUET_TEST_SESSION_HELPER", dir)
	connect := func() net.Conn {
		c, err := Connect(dir, []string{"-test.run=^TestAutoStart$"})
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(2 * time.Second))
		return c
	}
	query := func(c net.Conn) string {
		fmt.Fprintln(c, "pid")
		line, e := bufio.NewReader(c).ReadString('\n')
		if e != nil {
			t.Fatal(e)
		}
		return line
	}
	// Terminate the real stdio proxy, leaving its detached service alive.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	proxy := exec.CommandContext(t.Context(), exe, "-test.run=^TestProxyChild$")
	in, err := proxy.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := proxy.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	proxy.Stderr = os.Stderr
	if err = proxy.Start(); err != nil {
		t.Fatal(err)
	}
	defer proxy.Process.Kill()
	if _, err = fmt.Fprintln(in, "pid"); err != nil {
		t.Fatal(err)
	}
	line := make(chan string, 1)
	go func() { s, _ := bufio.NewReader(out).ReadString('\n'); line <- s }()
	var pid string
	select {
	case pid = <-line:
		if pid == "" {
			t.Fatal("empty response")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("proxy did not connect")
	}
	if err = proxy.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	proxy.Wait()
	t.Setenv("CODEX_MCP_PARENT_PID", "changed")
	b := connect()
	defer b.Close()
	if query(b) != pid {
		t.Fatal("resident changed")
	}
	t.Setenv("CODEX_MCP_ROOT", filepath.Join(dir, "other"))
	if c, err := Connect(dir, nil); err == nil {
		c.Close()
		t.Fatal("unexpectedly reattached under a different project policy")
	}
	fmt.Fprintln(b, "quit")
	io.Copy(io.Discard, b)
}

func TestProxyChild(t *testing.T) {
	dir := os.Getenv("DUET_TEST_SESSION_HELPER")
	if dir == "" {
		t.Skip("proxy subprocess only")
	}
	if err := Proxy(dir, []string{"-test.run=^TestAutoStart$"}); err != nil {
		t.Fatal(err)
	}
}
