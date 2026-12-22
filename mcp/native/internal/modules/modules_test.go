package modules

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, root, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestScratch(t *testing.T) {
	root := t.TempDir()
	var b bytes.Buffer
	if err := Scratch(root, []string{"new"}, &b); err != nil {
		t.Fatal(err)
	}
	dir := strings.TrimSpace(b.String())
	uid := filepath.Base(filepath.Dir(dir))
	write(t, dir, "keep.py", "code")
	write(t, dir, "update.log", "before")
	write(t, dir, "remove.log", "gone")
	write(t, dir, "keep.bin", "#!/bin/sh")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(dir, "keep.py"), filepath.Join(dir, "link.tmp")); err != nil {
			t.Fatal(err)
		}
	}
	if _, e := Seal(uid, "wrong", dir); e == nil {
		t.Fatal("wrong owner sealed")
	}
	if err := Scratch(root, []string{"seal", uid}, io.Discard); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "update.log", "after")
	write(t, dir, "new.log", "added")
	if _, e := Seal(uid, "main", dir); e == nil {
		t.Fatal("duplicate seal")
	}
	b.Reset()
	if err := Scratch(root, []string{"accept", uid}, &b); err != nil {
		t.Fatal(err)
	}
	var result struct{ Removed, Retained []string }
	if e := json.Unmarshal(b.Bytes(), &result); e != nil {
		t.Fatal(e)
	}
	if runtime.GOOS != "windows" && !slices.Equal(result.Removed, []string{"remove.log"}) {
		t.Fatal(b.String())
	}
	for _, name := range []string{"new.log", "keep.py", "keep.bin", "update.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil || !slices.Contains(result.Retained, name) {
			t.Fatal(name, b.String())
		}
	}
}
func TestResearch(t *testing.T) {
	var b bytes.Buffer
	if err := listEnvs([]byte(`{"envs":["missing python"]}`), &b); err != nil || b.String() != "missing python\t(no Python)\n" {
		t.Fatal(err, b.String())
	}
	if listEnvs([]byte("{}"), &b) == nil || Research("", []string{"envs"}, &b) == nil {
		t.Fatal("invalid conda config accepted")
	}
	if err := CCSwitch(&b); err != nil || !strings.Contains(b.String(), "No credentials imported.") {
		t.Fatal(err)
	}
}
func TestWorkspace(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := gitRepo{dir: dir}
	cmd := func(args ...string) string {
		t.Helper()
		val, err := g.line(args...)
		if err != nil {
			t.Fatal(err)
		}
		return val
	}
	cmd("init")
	write(t, dir, "a", "base\n")
	write(t, dir, "b", "base\n")
	cmd("add", "a", "b")
	cmd("commit", "-m", "first")
	write(t, dir, "a", "staged\n")
	cmd("add", "a")
	write(t, dir, "a", "dirty\n")
	write(t, dir, "c", "extra\n")
	initial := cmd("status", "--porcelain")
	run := func(args ...string) string {
		t.Helper()
		var b bytes.Buffer
		if e := Workspace(dir, 4, args, &b); e != nil {
			t.Fatal(args, e, b.String())
		}
		return strings.TrimSpace(b.String())
	}
	batch := run("prepare", "2", "c")
	t.Cleanup(func() {
		if strings.HasPrefix(filepath.Base(batch), "workers-") {
			os.RemoveAll(batch)
		}
	})
	w1, w2 := filepath.Join(batch, "w1"), filepath.Join(batch, "w2")
	for _, file := range []string{"a", "b", "c"} {
		data, e := os.ReadFile(filepath.Join(w1, file))
		original, _ := os.ReadFile(filepath.Join(dir, file))
		if e != nil || !bytes.Equal(data, original) {
			t.Fatal(file, e)
		}
	}
	write(t, w1, "a", "worker one\n")
	write(t, w2, "b", "worker two\n")
	write(t, w1, "include me", "new\n")
	write(t, w1, "excluded", "skip\n")
	result := run("merge", batch, "w1", "w2", "--include", "w1", "include me")
	review := strings.TrimPrefix(strings.Split(result, "\n")[0], "review ")
	run("check", review)
	if initial != cmd("status", "--porcelain") || cmd("show", ":a") != "staged" {
		t.Fatal("mutated source")
	}
	diff, e := os.ReadFile(filepath.Join(review, "combined.patch"))
	if e != nil || !bytes.Contains(diff, []byte("include me")) || bytes.Contains(diff, []byte("excluded")) || !bytes.Contains(diff, []byte("worker two")) {
		t.Fatal(e, string(diff))
	}
	write(t, dir, "a", "changed again")
	if Workspace(dir, 4, []string{"check", review}, io.Discard) == nil {
		t.Fatal("stale patch accepted")
	}
	write(t, w2, "a", "conflict\n")
	if Workspace(dir, 4, []string{"merge", batch, "w1", "w2"}, io.Discard) == nil {
		t.Fatal("conflicting patch accepted")
	}
	if e := os.Remove(filepath.Join(w2, "a")); e != nil {
		t.Fatal(e)
	}
	if Workspace(dir, 4, []string{"merge", batch, "w2"}, io.Discard) == nil {
		t.Fatal("deletion allowed")
	}
	lease, e := Lease(w1, false)
	if e != nil || lease == nil {
		t.Fatal(e)
	}
	if Workspace(dir, 4, []string{"finish", batch}, io.Discard) == nil {
		t.Fatal("batch in use")
	}
	lease.Close()
	result = run("finish", batch)
	if !strings.Contains(result, fmt.Sprint("retained changes ", w1)) {
		t.Fatal(result)
	}
}

func TestCheckpoint(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	g := gitRepo{dir: dir}
	write(t, dir, "base", "before")
	for _, cmd := range [][]string{{"init"}, {"add", "base"}, {"commit", "-m", "baseline"}} {
		if _, err := g.run(nil, cmd...); err != nil {
			t.Fatal(err)
		}
	}
	ticket := "direct.cx-1." + strings.Repeat("b", 32)
	child := "00000000-0000-0000-0000-000000000001"
	input := `{"done":[],"remaining":["run tests"],"checks":[],"updates":[],"files":["new"]}`
	write(t, dir, "new", "text")
	var out bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		return handoff(home, dir, args, strings.NewReader(input), &out)
	}
	if run("checkpoint", ticket, child) == nil {
		t.Fatal("missing pause allowed")
	}
	if err := run("checkpoint", ticket, child, "--paused"); err != nil {
		t.Fatal(err)
	}
	if run("checkpoint", ticket, child, "--paused") == nil {
		t.Fatal("overwrote existing progress")
	}
	if err := run("verify", ticket); err != nil || !strings.Contains(out.String(), "host_confirmation_required") {
		t.Fatal(err, out.String())
	}
	write(t, dir, "new", "changed")
	if run("verify", ticket) == nil {
		t.Fatal("ignored changed extra file")
	}
	if run("finish", ticket, "other") == nil {
		t.Fatal("closed wrong ticket")
	}
	if err := run("finish", ticket, child); err != nil || !strings.Contains(out.String(), "closed") {
		t.Fatal(err)
	}
}

func TestDisabledModules(t *testing.T) {
	home := t.TempDir()
	write(t, home, "modules.json", `{"modules":[]}`)
	if Run([]string{"cc-switch"}, home) == nil {
		t.Fatal("disabled module ran")
	}
}
