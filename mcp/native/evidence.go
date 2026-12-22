package main

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type stamp struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	SHA  string `json:"sha256"`
}
type receiptFile struct {
	Version  int      `json:"version"`
	Source   []stamp  `json:"source"`
	Input    []stamp  `json:"input"`
	Result   stamp    `json:"result"`
	Command  []string `json:"command"`
	Context  string   `json:"context"`
	Cwd      string   `json:"cwd"`
	Started  float64  `json:"started"`
	Finished float64  `json:"finished"`
	Exit     int      `json:"exit"`
}

func fingerprint(name string, roots []string) (stamp, error) {
	var x stamp
	p, e := filepath.Abs(name)
	if e != nil {
		return x, e
	}
	real, e := filepath.EvalSymlinks(p)
	if e != nil || real != p {
		return x, fmt.Errorf("require canonical file %s", name)
	}
	if roots != nil && !slices.ContainsFunc(roots, func(root string) bool { rel, e := filepath.Rel(root, p); return e == nil && filepath.IsLocal(rel) }) {
		return x, fmt.Errorf("outside authorized roots")
	}
	st, e := os.Lstat(p)
	if e != nil || !st.Mode().IsRegular() {
		return x, fmt.Errorf("expected regular file")
	}
	f, e := os.Open(p)
	if e != nil {
		return x, e
	}
	defer f.Close()
	h := sha256.New()
	n, e := io.Copy(h, f)
	after, err := os.Lstat(p)
	if e != nil || err != nil || !os.SameFile(st, after) || !st.ModTime().Equal(after.ModTime()) || n != st.Size() {
		return x, fmt.Errorf("file changed")
	}
	return stamp{p, n, fmt.Sprintf("%x", h.Sum(nil))}, nil
}
func evidence(args []string) error {
	usage := fmt.Errorf("evidence run RECEIPT --source FILE [--input FILE] --result FILE --context TEXT -- COMMAND ... | evidence check RECEIPT --root DIR [--context TEXT] [--expect COMMAND ...]")
	if len(args) < 2 {
		return usage
	}
	path, e := filepath.Abs(args[1])
	if e != nil {
		return e
	}
	var r receiptFile
	var roots, src, inputs []string
	fs := flag.NewFlagSet("evidence", flag.ContinueOnError)
	desc := fs.String("context", "", "")
	rest := args[2:]
	if args[0] == "check" {
		fs.Func("root", "", func(v string) error {
			p, e := filepath.Abs(v)
			if e != nil {
				return e
			}
			p, e = filepath.EvalSymlinks(p)
			if e == nil {
				roots = append(roots, p)
			}
			return e
		})
		var expect []string
		if k := slices.Index(rest, "--expect"); k >= 0 {
			expect = rest[k+1:]
			rest = rest[:k]
			if len(expect) == 0 {
				return usage
			}
		}
		if fs.Parse(rest) != nil || fs.NArg() != 0 || len(roots) == 0 {
			return usage
		}
		if st, e := os.Lstat(path); e != nil || st.Size() > 1<<20 {
			return usage
		}
		if _, e = fingerprint(path, roots); e != nil {
			return e
		}
		data, e := os.ReadFile(path)
		r.Exit = -1
		if e != nil || json.Unmarshal(data, &r) != nil || r.Exit != 0 || r.Version != 1 || len(r.Command) == 0 || len(r.Source) == 0 || *desc != "" && *desc != r.Context || len(expect) > 0 && !slices.Equal(expect, r.Command) {
			return fmt.Errorf("receipt mismatch")
		}
		for _, f := range append(append(r.Source, r.Input...), r.Result) {
			if now, e := fingerprint(f.Path, roots); e != nil || now != f {
				return fmt.Errorf("changed or unauthorized file")
			}
		}
		fmt.Println("声明文件一致，仍须核对环境和覆盖范围", quoted(r.Command), quoted(r.Context), quoted(r.Result.Path))
		return nil
	}
	if args[0] != "run" {
		return usage
	}
	k := slices.Index(rest, "--")
	if k < 0 || k+1 >= len(rest) {
		return usage
	}
	fs.Func("source", "", func(v string) error { src = append(src, v); return nil })
	fs.Func("input", "", func(v string) error { inputs = append(inputs, v); return nil })
	dest := fs.String("result", "", "")
	if fs.Parse(rest[:k]) != nil || fs.NArg() != 0 || len(src) == 0 || *dest == "" || strings.TrimSpace(*desc) == "" {
		return usage
	}
	result, e := filepath.Abs(*dest)
	if e != nil || result == path {
		return usage
	}
	for _, p := range []string{path, result} {
		d, e := filepath.EvalSymlinks(filepath.Dir(p))
		if e != nil || d != filepath.Dir(p) {
			return usage
		}
	}
	if _, e = os.Lstat(path); !os.IsNotExist(e) {
		return fmt.Errorf("use a new receipt")
	}
	before, e := os.Lstat(result)
	if e != nil && !os.IsNotExist(e) || before != nil && !before.Mode().IsRegular() {
		return usage
	}
	r.Input = []stamp{}
	for j, list := range [][]string{src, inputs} {
		for _, p := range list {
			f, e := fingerprint(p, nil)
			if e != nil || f.Path == result {
				return usage
			}
			if j == 0 {
				r.Source = append(r.Source, f)
			} else {
				r.Input = append(r.Input, f)
			}
		}
	}
	r.Version = 1
	r.Command = rest[k+1:]
	r.Context = *desc
	r.Cwd, _ = os.Getwd()
	r.Started = float64(time.Now().UnixMilli()) / 1000
	cmd := exec.Command(r.Command[0], r.Command[1:]...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if e = cmd.Run(); e != nil {
		return e
	}
	r.Finished = float64(time.Now().UnixMilli()) / 1000
	for _, f := range append(r.Source, r.Input...) {
		if now, e := fingerprint(f.Path, nil); e != nil || now != f {
			return fmt.Errorf("source or input changed")
		}
	}
	after, e := os.Lstat(result)
	if e != nil || before != nil && os.SameFile(before, after) && before.ModTime() == after.ModTime() && before.Size() == after.Size() {
		return fmt.Errorf("missing new result")
	}
	r.Result, e = fingerprint(result, nil)
	if e != nil {
		return e
	}
	data, e := json.Marshal(r)
	if e != nil || len(data) > 1<<20 {
		return usage
	}
	out, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	_, e = out.Write(data)
	if err := out.Close(); err != nil {
		return err
	}
	if e == nil {
		fmt.Println("【证据】" + path)
	}
	return e
}
