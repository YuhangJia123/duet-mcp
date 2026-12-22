package modules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Keep Git's working index and hooks entirely separate from the caller.
type gitRepo struct{ dir, index string }

func (g gitRepo) run(input []byte, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.autocrlf=false", "-C", g.dir}, args...)...)
	cmd.Stdin = bytes.NewReader(input)
	for _, env := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(env), "GIT_") {
			cmd.Env = append(cmd.Env, env)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME=Snapshot", "GIT_COMMITTER_NAME=Snapshot", "GIT_AUTHOR_EMAIL=local@localhost", "GIT_COMMITTER_EMAIL=local@localhost", "GIT_OPTIONAL_LOCKS=0")
	if g.index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+g.index)
	}
	data, err := cmd.Output()
	if e, ok := err.(*exec.ExitError); ok {
		return nil, fmt.Errorf("git %s: %w %s", args[0], err, e.Stderr)
	}
	return data, err
}
func (g gitRepo) line(args ...string) (string, error) {
	b, e := g.run(nil, args...)
	return strings.TrimRight(string(b), "\r\n"), e
}

func safeFile(root, name string) (string, error) {
	if !filepath.IsLocal(name) || filepath.ToSlash(filepath.Clean(name)) != name {
		return "", fmt.Errorf("unsafe path %q", name)
	}
	path := root
	for _, part := range strings.Split(name, "/") {
		if strings.EqualFold(part, ".git") || part == "." {
			return "", fmt.Errorf("invalid path %q", name)
		}
		path = filepath.Join(path, part)
		info, e := os.Lstat(path)
		if e != nil && !os.IsNotExist(e) {
			return "", e
		}
		if info != nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("symlink %q", path)
		}
	}
	return path, nil
}
func names(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

// Snapshot includes unstaged edits and explicit extras but never stages source files.
func (g gitRepo) snapshot(source string, paths, extra []string, initial bool) error {
	paths = append(paths, extra...)
	slices.Sort(paths)
	var manifest bytes.Buffer
	var size int64
	for _, name := range slices.Compact(paths) {
		p, err := safeFile(source, name)
		if err != nil {
			return err
		}
		info, err := os.Stat(p)
		if os.IsNotExist(err) && initial && !slices.Contains(extra, name) {
			continue
		}
		if err != nil {
			return fmt.Errorf("missing file or deletion requires review: %w", err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported submodule or special file %s", name)
		}
		size += info.Size()
		if size > 128<<20 {
			return errors.New("snapshot over 128 MiB")
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		hash, err := g.run(data, "hash-object", "-w", "--stdin")
		if err != nil {
			return err
		}
		mode := "100644"
		if info.Mode()&0100 != 0 {
			mode = "100755"
		}
		fmt.Fprintf(&manifest, "%s %s\t%s\x00", mode, bytes.TrimSpace(hash), name)
	}
	_, err := g.run(manifest.Bytes(), "update-index", "-z", "--index-info")
	return err
}

type batchInfo struct {
	Batch     string
	RepoInode uint64
	Source    string
	Head      string
	Base      string
	Count     int
}

func prepare(cwd, batches string, count int, extra []string) (string, error) {
	root, e := (gitRepo{dir: cwd}).line("rev-parse", "--show-toplevel")
	if e != nil {
		return "", e
	}
	src, e := filepath.EvalSymlinks(root)
	if e != nil {
		return "", e
	}
	source := gitRepo{dir: src}
	head, e := source.line("rev-parse", "HEAD")
	if e != nil {
		return "", e
	}
	unmerged, e := source.run(nil, "ls-files", "-u")
	if e != nil {
		return "", e
	}
	if len(unmerged) > 0 {
		return "", errors.New("unresolved Git conflicts")
	}
	paths, e := source.run(nil, "ls-files", "-z")
	if e != nil {
		return "", e
	}
	batch, e := os.MkdirTemp(batches, "workers-")
	if e != nil {
		return "", e
	}
	repo := gitRepo{dir: filepath.Join(batch, "snapshot.git")}
	if _, e = (gitRepo{dir: batch}).line("init", "--bare", repo.dir); e != nil {
		return "", e
	}
	if e = repo.snapshot(src, names(paths), extra, true); e != nil {
		return "", e
	}
	tree, e := repo.line("write-tree")
	if e != nil {
		return "", e
	}
	base, e := repo.line("commit-tree", tree, "-m", "batch baseline")
	if e != nil {
		return "", e
	}
	info, e := os.Stat(repo.dir)
	if e != nil {
		return "", e
	}
	meta, _ := json.Marshal(batchInfo{filepath.Base(batch), fingerprint(info).Inode, src, head, base, count})
	if e = os.WriteFile(filepath.Join(batch, "batch.json"), meta, 0600); e != nil {
		return "", e
	}
	for i := 1; i <= count; i++ {
		if _, e = repo.line("worktree", "add", "--detach", filepath.Join(batch, "w"+strconv.Itoa(i)), base); e != nil {
			return "", e
		}
	}
	return batch, nil
}

func (g gitRepo) patch(base string, extras []string) ([]byte, error) {
	idx, e := os.MkdirTemp(filepath.Dir(g.dir), "index-")
	if e != nil {
		return nil, e
	}
	g.index = filepath.Join(idx, "index")
	if _, e = g.line("read-tree", base); e != nil {
		return nil, e
	}
	paths, e := g.run(nil, "ls-files", "-z", "--cached")
	if e != nil {
		return nil, e
	}
	if e = g.snapshot(g.dir, names(paths), extras, false); e != nil {
		return nil, e
	}
	return g.run(nil, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary", "--no-renames", base)
}

func merge(batch string, m batchInfo, args []string, out io.Writer) error {
	var workers, extras []string
	add := map[string][]string{}
	for len(args) > 0 {
		if args[0] == "--include" {
			if len(args) < 3 || !slices.Contains(workers, args[1]) {
				return errors.New("expected --include <selected worker> <new file>")
			}
			add[args[1]] = append(add[args[1]], args[2])
			extras = append(extras, args[2])
			args = args[3:]
			continue
		}
		id, err := strconv.Atoi(strings.TrimPrefix(args[0], "w"))
		if err != nil || id < 1 || id > m.Count || args[0] != "w"+strconv.Itoa(id) || slices.Contains(workers, args[0]) {
			return errors.New("choose distinct batch workers")
		}
		workers = append(workers, args[0])
		args = args[1:]
	}
	if len(workers) == 0 {
		return errors.New("select at least one worker")
	}
	repo := gitRepo{dir: filepath.Join(batch, "snapshot.git")}
	review, e := os.MkdirTemp(batch, "review-")
	if e != nil {
		return e
	}
	combined := gitRepo{dir: filepath.Join(review, "merged")}
	if _, e = repo.line("worktree", "add", "--detach", combined.dir, m.Base); e != nil {
		return e
	}
	fmt.Fprintln(out, "review", review)
	for _, w := range workers {
		tree := gitRepo{dir: filepath.Join(batch, w)}
		if e = tree.checkTree(repo); e != nil {
			return e
		}
		other, e := tree.run(nil, "ls-files", "--others", "--exclude-standard", "-z")
		if e != nil {
			return e
		}
		staged, e := tree.run(nil, "diff", "--name-only", "--diff-filter=A", "-z", m.Base)
		if e != nil {
			return e
		}
		for _, name := range names(append(other, staged...)) {
			if !slices.Contains(add[w], name) {
				fmt.Fprintf(out, "%s new file excluded %q\n", w, name)
			}
		}
		diff, e := tree.patch(m.Base, add[w])
		if e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(review, w+".patch"), diff, 0600); e != nil {
			return e
		}
		if len(diff) > 0 {
			if _, e = combined.run(diff, "apply", "--check"); e != nil {
				return e
			}
			if _, e = combined.run(diff, "apply"); e != nil {
				return e
			}
		}
	}
	diff, e := combined.patch(m.Base, extras)
	if e != nil {
		return e
	}
	if e = os.WriteFile(filepath.Join(review, "combined.patch"), diff, 0600); e != nil {
		return e
	}
	if len(diff) == 0 {
		fmt.Fprintln(out, "no changes")
		return nil
	}
	stats, e := combined.run(diff, "apply", "--stat")
	if e != nil {
		return e
	}
	_, e = out.Write(stats)
	return e
}
func (g gitRepo) checkTree(repo gitRepo) error {
	if path, e := filepath.EvalSymlinks(g.dir); e != nil || path != g.dir {
		return errors.New("unexpected worktree path")
	}
	if st, e := os.Lstat(filepath.Join(g.dir, ".git")); e != nil || !st.Mode().IsRegular() {
		return errors.New("unexpected worktree metadata")
	}
	common, e := g.line("rev-parse", "--path-format=absolute", "--git-common-dir")
	if e != nil || filepath.Clean(common) != repo.dir {
		return errors.New("foreign worktree")
	}
	return nil
}
func check(review string, m batchInfo, out io.Writer) error {
	root := gitRepo{dir: m.Source}
	repo := gitRepo{dir: filepath.Join(filepath.Dir(review), "snapshot.git")}
	merged := gitRepo{dir: filepath.Join(review, "merged")}
	if e := merged.checkTree(repo); e != nil {
		return e
	}
	path := filepath.Join(review, "combined.patch")
	diff, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	if head, e := root.line("rev-parse", "HEAD"); e != nil || head != m.Head {
		return errors.New("source HEAD changed")
	}
	num, e := merged.run(diff, "apply", "--numstat", "-z")
	if e != nil {
		return e
	}
	for _, entry := range names(num) {
		fields := strings.SplitN(entry, "\t", 3)
		if len(fields) != 3 {
			return errors.New("invalid patch")
		}
		name := fields[2]
		file, e := safeFile(root.dir, name)
		if e != nil {
			return e
		}
		baseline, e := repo.run(nil, "ls-tree", "-z", m.Base, "--", ":(literal)"+name)
		if e != nil {
			return e
		}
		if len(baseline) == 0 {
			if _, e = os.Lstat(file); !os.IsNotExist(e) {
				return fmt.Errorf("new file already exists: %s", name)
			}
			continue
		}
		original, e := repo.run(nil, "show", m.Base+":"+name)
		if e != nil {
			return e
		}
		current, e := os.ReadFile(file)
		if e != nil || !bytes.Equal(original, current) {
			return fmt.Errorf("source changed: %s", name)
		}
	}
	if _, e = root.run(diff, "apply", "--check"); e != nil {
		return e
	}
	_, e = fmt.Fprintln(out, "checked", m.Source, path)
	return e
}

// Lease holds a shared lock for a worker, or an exclusive lock during cleanup.
func Lease(cwd string, exclusive bool) (*os.File, error) {
	var e error
	cwd, e = filepath.EvalSymlinks(cwd)
	if e != nil {
		return nil, e
	}
	base, e := area("batches")
	if e != nil {
		return nil, e
	}
	for path := cwd; filepath.Dir(path) != path; path = filepath.Dir(path) {
		if filepath.Dir(path) != base || !strings.HasPrefix(filepath.Base(path), "workers-") {
			continue
		}
		f, e := os.OpenFile(filepath.Join(path, ".lease"), os.O_CREATE|os.O_RDWR, 0600)
		if e != nil {
			return nil, e
		}
		if e = acquire(f, exclusive); e != nil {
			f.Close()
			return nil, errors.New("batch in use")
		}
		return f, nil
	}
	return nil, nil
}
func finish(batch string, m batchInfo, out io.Writer) error {
	repo := gitRepo{dir: filepath.Join(batch, "snapshot.git")}
	var trees []string
	for i := 1; i <= m.Count; i++ {
		trees = append(trees, filepath.Join(batch, "w"+strconv.Itoa(i)))
	}
	entries, e := os.ReadDir(batch)
	if e != nil {
		return e
	}
	for _, item := range entries {
		if strings.HasPrefix(item.Name(), "review-") {
			trees = append(trees, filepath.Join(batch, item.Name(), "merged"))
		}
	}
	for _, dir := range trees {
		if _, e = os.Lstat(dir); os.IsNotExist(e) {
			continue
		}
		tree := gitRepo{dir: dir}
		if e = tree.checkTree(repo); e != nil {
			return e
		}
		if head, e := tree.line("rev-parse", "HEAD"); e != nil || head != m.Base {
			return errors.New("changed worktree HEAD")
		}
		if ref, e := tree.line("rev-parse", "--abbrev-ref", "HEAD"); e != nil || ref != "HEAD" {
			return errors.New("attached branch")
		}
		dirty, e := tree.line("status", "--porcelain=v1", "--ignored", "--untracked-files=all")
		if e != nil {
			return e
		}
		if dirty != "" {
			fmt.Fprintln(out, "retained changes", dir)
			continue
		}
		data, e := tree.patch(m.Base, nil)
		if e != nil {
			return e
		}
		if len(data) > 0 {
			fmt.Fprintln(out, "retained hidden changes", dir)
			continue
		}
		if _, e = repo.line("worktree", "remove", dir); e != nil {
			return e
		}
		fmt.Fprintln(out, "removed clean worktree", dir)
	}
	_, e = fmt.Fprintln(out, "retained batch metadata and patches", batch)
	return e
}

func Workspace(cwd string, limit int, args []string, out io.Writer) error {
	if len(args) < 2 {
		return errors.New("usage: duet workspace prepare COUNT [extra...] | merge BATCH w1 ... [--include w1 file] | check REVIEW | finish BATCH")
	}
	root, e := area("batches")
	if e != nil {
		return e
	}
	if args[0] == "prepare" {
		n, e := strconv.Atoi(args[1])
		if e != nil || n < 1 || n > limit {
			return fmt.Errorf("choose 1..%d workers", limit)
		}
		path, e := prepare(cwd, root, n, args[2:])
		if e != nil {
			return e
		}
		_, e = fmt.Fprintln(out, path)
		return e
	}
	if args[0] != "merge" && len(args) != 2 {
		return errors.New("expected one directory")
	}
	path, e := filepath.Abs(args[1])
	if e != nil {
		return e
	}
	batch := path
	if args[0] == "check" {
		if !strings.HasPrefix(filepath.Base(path), "review-") {
			return errors.New("expected review directory")
		}
		batch = filepath.Dir(path)
	}
	if real, e := filepath.EvalSymlinks(path); e != nil || real != path || filepath.Dir(batch) != root || !strings.HasPrefix(filepath.Base(batch), "workers-") {
		return errors.New("not a managed batch")
	}
	lock, e := Lease(batch, args[0] == "finish")
	if e != nil {
		return e
	}
	if lock == nil {
		return errors.New("missing batch lease")
	}
	defer lock.Close()
	var meta batchInfo
	data, e := os.ReadFile(filepath.Join(batch, "batch.json"))
	if e != nil {
		return e
	}
	if e = json.Unmarshal(data, &meta); e != nil {
		return e
	}
	repo := filepath.Join(batch, "snapshot.git")
	if real, e := filepath.EvalSymlinks(repo); e != nil || real != repo || meta.Batch != filepath.Base(batch) || meta.Count < 1 || meta.Count > 1000 || !filepath.IsAbs(meta.Source) || !validHex(meta.Base, 40, 64) {
		return errors.New("batch identity mismatch")
	}
	info, e := os.Stat(repo)
	if e != nil || !info.IsDir() || fingerprint(info).Inode != meta.RepoInode {
		return errors.New("batch repository moved or replaced")
	}
	switch args[0] {
	case "merge":
		return merge(batch, meta, args[2:], out)
	case "check":
		return check(path, meta, out)
	case "finish":
		return finish(batch, meta, out)
	}
	return errors.New("unknown workspace action")
}
