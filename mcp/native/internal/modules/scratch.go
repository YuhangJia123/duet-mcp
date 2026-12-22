package modules

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type stamp struct {
	Device, Inode           uint64
	Size, Modified, Changed int64
	Links                   uint64
	Owner                   bool
}
type label struct {
	UID     string `json:"uid"`
	Owner   string `json:"owner"`
	Purpose string `json:"purpose"`
	Inode   uint64 `json:"inode"`
}

func validHex(s string, lengths ...int) bool {
	_, err := hex.DecodeString(s)
	return err == nil && slices.Contains(lengths, len(s)) && strings.ToLower(s) == s
}
func private(dir string) error {
	if e := os.Mkdir(dir, 0700); e != nil && !os.IsExist(e) {
		return e
	}
	st, e := os.Lstat(dir)
	if e != nil {
		return e
	}
	if !st.IsDir() || !fingerprint(st).Owner || (runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0) {
		return fmt.Errorf("not a private directory %s", dir)
	}
	return nil
}
func area(name string) (string, error) {
	temp := "/tmp"
	if runtime.GOOS == "windows" {
		temp = os.TempDir()
	}
	path, e := filepath.EvalSymlinks(temp)
	if e != nil {
		return "", e
	}
	dir := filepath.Join(path, fmt.Sprintf("duet-%d", os.Getuid()))
	if e = private(dir); e != nil {
		return "", e
	}
	dir = filepath.Join(dir, name)
	return dir, private(dir)
}
func projectDir(cwd string) (string, error) {
	dir, e := filepath.EvalSymlinks(cwd)
	if e != nil {
		return "", e
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("absolute working directory required")
	}
	home, _ := os.UserHomeDir()
	for p := dir; filepath.Dir(p) != p && p != home; p = filepath.Dir(p) {
		if filepath.Base(p) == "benchmarks" {
			return filepath.Dir(p), nil
		}
		if st, e := os.Stat(filepath.Join(p, "benchmarks")); e == nil && st.IsDir() {
			return p, nil
		}
		if _, e := os.Stat(filepath.Join(p, ".git")); e == nil {
			break
		}
	}
	return dir, nil
}
func writeExclusive(path string, v any) error {
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	if e = json.NewEncoder(f).Encode(v); e != nil {
		f.Close()
		return e
	}
	return f.Close()
}
func Create(uid, owner, cwd string) (string, uint64, error) {
	if !validHex(uid, 32) || owner == "" {
		return "", 0, errors.New("invalid scratch identity")
	}
	var base string
	var e error
	if cwd == "" {
		base, e = area("tests")
	} else {
		var project string
		project, e = projectDir(cwd)
		if e == nil {
			base = filepath.Join(project, "benchmarks")
			if e = os.Mkdir(base, 0700); os.IsExist(e) {
				if real, err := filepath.EvalSymlinks(base); err != nil || real != base {
					return "", 0, errors.New("linked benchmark root")
				}
				e = nil
			}
		}
	}
	if e != nil {
		return "", 0, e
	}
	dir := filepath.Join(base, uid)
	if e = os.Mkdir(dir, 0700); e != nil {
		return "", 0, e
	}
	outputs := filepath.Join(dir, "outputs")
	if e = os.Mkdir(outputs, 0700); e != nil {
		return "", 0, e
	}
	st, e := os.Stat(outputs)
	if e != nil {
		return "", 0, e
	}
	inode := fingerprint(st).Inode
	e = writeExclusive(filepath.Join(dir, "label.json"), label{uid, owner, "temporary-tests", inode})
	return outputs, inode, e
}
func verify(uid, owner, outputs string) (*os.Root, error) {
	parent := filepath.Dir(outputs)
	base := filepath.Dir(parent)
	if !validHex(uid, 32) || !filepath.IsAbs(outputs) || filepath.Base(parent) != uid || filepath.Base(outputs) != "outputs" {
		return nil, errors.New("invalid output path")
	}
	if filepath.Base(base) != "benchmarks" && !(filepath.Base(base) == "duet-tmp" && filepath.Base(filepath.Dir(base)) == "benchmarks") {
		if temp, e := area("tests"); e != nil || temp != base {
			return nil, errors.New("unexpected scratch root")
		}
	}
	if real, e := filepath.EvalSymlinks(outputs); e != nil || real != outputs {
		return nil, errors.New("moved scratch directory")
	}
	root, e := os.OpenRoot(parent)
	if e != nil {
		return nil, e
	}
	fail := func() (*os.Root, error) { root.Close(); return nil, errors.New("scratch owner mismatch") }
	if st, e := root.Lstat("label.json"); e != nil || !st.Mode().IsRegular() {
		return fail()
	}
	st, e := root.Lstat("outputs")
	if e != nil || !st.IsDir() || !fingerprint(st).Owner {
		return fail()
	}
	var tag label
	data, e := root.ReadFile("label.json")
	if e != nil || json.Unmarshal(data, &tag) != nil || tag != (label{uid, owner, "temporary-tests", fingerprint(st).Inode}) {
		return fail()
	}
	return root, nil
}

var dataExt = strings.Fields(".log .tmp .dat .npy .npz .bin .h5 .hdf5 .csv .tsv .out .prof .trace .jsonl")

func scan(root *os.Root) (map[string]stamp, []string, error) {
	st, e := root.Stat("outputs")
	if e != nil {
		return nil, nil, e
	}
	device := fingerprint(st).Device
	files := map[string]stamp{}
	var all []string
	e = fs.WalkDir(root.FS(), "outputs", func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.Name() == ".git" {
			return errors.New("repository in scratch, retained")
		}
		st, e := d.Info()
		if e != nil {
			return e
		}
		fp := fingerprint(st)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || fp.Device != device {
				all = append(all, path)
				return fs.SkipDir
			}
			return nil
		}
		all = append(all, path)
		if !st.Mode().IsRegular() || fp.Links != 1 || !fp.Owner || fp.Device != device || st.Mode()&0111 != 0 || strings.HasPrefix(d.Name(), ".") || !slices.Contains(dataExt, strings.ToLower(filepath.Ext(path))) {
			return nil
		}
		f, e := root.Open(path)
		if e != nil {
			return e
		}
		defer f.Close()
		actual, e := f.Stat()
		if e != nil || !os.SameFile(st, actual) {
			return errors.New("scratch changed during scan")
		}
		b, e := io.ReadAll(io.LimitReader(f, 4))
		if e != nil {
			return e
		}
		if !bytes.HasPrefix(b, []byte("#!")) && !bytes.HasPrefix(b, []byte("\x7fELF")) {
			files[path] = fp
		}
		return nil
	})
	return files, all, e
}
func Seal(uid, owner, outputs string) (int, error) {
	root, e := verify(uid, owner, outputs)
	if e != nil {
		return 0, e
	}
	defer root.Close()
	files, _, e := scan(root)
	if e != nil {
		return 0, e
	}
	f, e := root.OpenFile("manifest-go.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return 0, e
	}
	if e = json.NewEncoder(f).Encode(files); e != nil {
		f.Close()
		return 0, e
	}
	return len(files), f.Close()
}
func Scan(uid, owner, outputs string) ([]string, error) {
	root, e := verify(uid, owner, outputs)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	files, _, e := scan(root)
	paths := []string{}
	for path := range files {
		paths = append(paths, strings.TrimPrefix(path, "outputs/"))
	}
	slices.Sort(paths)
	return paths, e
}
func Clean(uid, owner, outputs string) (map[string]any, error) {
	root, e := verify(uid, owner, outputs)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	if st, e := root.Lstat("manifest-go.json"); e != nil || !st.Mode().IsRegular() {
		return nil, errors.New("missing or invalid manifest")
	}
	var saved map[string]stamp
	data, e := root.ReadFile("manifest-go.json")
	if e != nil || json.Unmarshal(data, &saved) != nil {
		return nil, errors.New("invalid manifest")
	}
	current, all, e := scan(root)
	if e != nil {
		return nil, e
	}
	removed, retained := []string{}, []string{}
	for _, p := range all {
		rel := strings.TrimPrefix(p, "outputs/")
		if fp, ok := current[p]; ok && saved[p] == fp {
			if st, e := root.Lstat(p); e == nil && fingerprint(st) == fp && st.Mode().IsRegular() {
				if e = root.Remove(p); e != nil {
					return nil, e
				}
				removed = append(removed, rel)
				continue
			}
		}
		retained = append(retained, rel)
	}
	return map[string]any{"directory": outputs, "removed": removed, "retained": retained}, nil
}
func Scratch(cwd string, args []string, out io.Writer) error {
	if slices.Equal(args, []string{"new"}) {
		var id [16]byte
		if _, e := rand.Read(id[:]); e != nil {
			return e
		}
		path, _, e := Create(hex.EncodeToString(id[:]), "main", cwd)
		if e != nil {
			return e
		}
		_, e = fmt.Fprintln(out, path)
		return e
	}
	if len(args) != 2 || !validHex(args[1], 32) {
		return errors.New("usage: duet scratch new | seal UID | accept UID")
	}
	uid := args[1]
	project, e := projectDir(cwd)
	if e != nil {
		return e
	}
	temp, e := area("tests")
	if e != nil {
		return e
	}
	var outputs string
	for _, base := range []string{filepath.Join(project, "benchmarks"), filepath.Join(project, "benchmarks", "duet-tmp"), temp} {
		path := filepath.Join(base, uid, "outputs")
		if _, e = os.Stat(path); e == nil {
			if outputs != "" {
				return errors.New("ambiguous task directory")
			}
			outputs = path
		}
	}
	switch args[0] {
	case "seal":
		n, e := Seal(uid, "main", outputs)
		if e != nil {
			return e
		}
		_, e = fmt.Fprintln(out, n)
		return e
	case "accept":
		result, e := Clean(uid, "main", outputs)
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(result)
	}
	return errors.New("unknown scratch action")
}
