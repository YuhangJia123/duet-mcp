package gpu

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestInventory(t *testing.T) {
	rows := "0, GPU-A, 32, 0\n1, GPU-B, 33, 0\n2, GPU-C, 0, 1\n3, GPU-D, 0, 0\n4, GPU-E, 0, 0\n5, GPU-F, N/A, 0"
	got := idle(rows, "GPU-D\n", map[string]int{"GPU-A": 7, "GPU-B": 1, "GPU-C": 2, "GPU-D": 0, "GPU-F": 3})
	if !maps.Equal(got, map[int]int{0: 7}) {
		t.Fatal(got)
	}
}

func TestGrant(t *testing.T) {
	dir := t.TempDir()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, d := range []string{a, b} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	c := Config{Projects: dir, Allow: map[string][]int{"a": {2, 3}, "b": {2, 3}}, Python: map[string]string{"a": bin, "b": bin}}
	if err := validate(c, a, []int{3, 2}, nil); err != nil {
		t.Fatal(err)
	}
	parent := &GrantContext{IDs: []int{3}, Cwd: a}
	if err := validate(c, a, []int{3}, parent); err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]int{{2}, {3, 3}, {-1}, {0, 3}} {
		if validate(c, a, ids, parent) == nil {
			t.Fatalf("accepted %v", ids)
		}
	}
	for _, cwd := range []string{dir, b, t.TempDir(), "."} {
		if validate(c, cwd, []int{3}, parent) == nil {
			t.Fatalf("accepted %s", cwd)
		}
	}
	if Grant(c, a, []int{3}, nil) == nil {
		t.Fatal("missing runner accepted")
	}
	if Grant(Config{}, a, nil, nil) != nil {
		t.Fatal("CPU-only job blocked")
	}
}

func TestInvalidCalls(t *testing.T) {
	args := []string{"-m", "unittest"}
	zero, three := 0, 3
	negative := int64(-1)
	for _, in := range []Input{
		{}, {Args: []string{"x\x00"}}, {Args: args, IDs: []int{}}, {Args: args, IDs: []int{2, 2}},
		{Args: args, IDs: []int{0}}, {Args: args, Count: &zero}, {Args: args, Count: &three},
		{Args: args, Timeout: &negative},
	} {
		if in.check([]int{2, 3}) == nil {
			t.Fatalf("unexpectedly accepted %+v", in)
		}
	}
	in := Input{Args: args}
	if err := in.check([]int{2, 3}); err != nil || *in.Count != 1 || len(in.IDs) != 2 || in.Timeout != nil {
		t.Fatalf("%+v %v", in, err)
	}
	limit := int64(1800)
	in.Timeout = &limit
	if err := in.check([]int{2, 3}); err != nil {
		t.Fatal(err)
	}
}
func TestNoGPU(t *testing.T) {
	if args, err := Flags(Config{}, "", nil, nil); err != nil || len(args) != 0 {
		t.Fatal(args, err)
	}
	if err := Serve(t.Context(), Config{}, GrantContext{}); err == nil {
		t.Fatal("context-free GPU service started")
	}
}
func TestBoundedTail(t *testing.T) {
	var out outputTail
	chunk := make([]byte, 12000)
	out.Write(chunk)
	out.Write([]byte("done"))
	if len(out.buf) != 8192 || string(out.buf[8188:]) != "done" || !out.truncated {
		t.Fatal("bad GPU tail")
	}
}
