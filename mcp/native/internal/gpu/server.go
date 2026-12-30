package gpu

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/buerka/codex-mcp/internal/output"
	"github.com/buerka/codex-mcp/internal/worker"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"strings"
	"sync"
	"time"
)

// Input contains test arguments only. Job scope is fixed by the dispatcher.
type Input struct {
	Args    []string `json:"args" jsonschema:"Project Python argument vector"`
	IDs     []int    `json:"gpu_ids,omitempty" jsonschema:"Optional ordered subset of the job grant"`
	Count   *int     `json:"count,omitempty" jsonschema:"One or two idle physical GPUs (default one)"`
	Timeout *int64   `json:"timeout_sec,omitempty" jsonschema:"Optional positive seconds within Worker budget"`
}

func (i *Input) check(grant []int) error {
	if i.IDs == nil {
		i.IDs = grant
	}
	if i.Count == nil {
		n := 1
		i.Count = &n
	}
	if *i.Count < 1 || *i.Count > 2 || *i.Count > len(i.IDs) || !allowed(i.IDs, grant) {
		return errors.New("invalid GPU count or subset")
	}
	if i.Timeout != nil && (*i.Timeout < 1 || *i.Timeout > 1<<32) {
		return errors.New("invalid timeout_sec")
	}
	if len(i.Args) == 0 {
		return errors.New("missing test arguments")
	}
	for _, arg := range i.Args {
		if strings.ContainsRune(arg, 0) {
			return errors.New("invalid test argument")
		}
	}
	return nil
}

type outputTail struct {
	buf       []byte
	truncated bool
}

func (t *outputTail) Write(p []byte) (int, error) {
	n := len(p)
	const limit = 8192
	if len(t.buf)+n > limit {
		t.truncated = true
		if n >= limit {
			t.buf = t.buf[:0]
			p = p[n-limit:]
		} else {
			t.buf = append(t.buf[:0], t.buf[len(t.buf)+n-limit:]...)
		}
	}
	t.buf = append(t.buf, p...)
	return n, nil
}
func (t *outputTail) String() string {
	if t.truncated {
		return "[last 8192 bytes]\n" + string(t.buf)
	}
	return string(t.buf)
}

// MCPServer builds a CLI-agnostic MCP server descriptor for authorized GPU
// testing. Returns nil when no GPU IDs are requested.
func MCPServer(c Config, cwd string, ids []int, parent *GrantContext) (*worker.MCPServer, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if err := Grant(c, cwd, ids, parent); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	g := GrantContext{IDs: ids, Cwd: cwd, UID: fmt.Sprintf("%x", randBytes())}
	data, err := json.Marshal(g)
	if err != nil {
		return nil, err
	}
	env := map[string]string{
		"DUET_GPU_CONTEXT": string(data),
	}
	if home := os.Getenv("DUET_HOME"); home != "" {
		env["DUET_HOME"] = home
	}
	return &worker.MCPServer{
		Name:           "duet_gpu",
		Command:        exe,
		Args:           []string{"gpu-mcp"},
		Env:            env,
		ToolTimeoutSec: 2147483647,
	}, nil
}

func Start(ctx context.Context, c Config) error {
	var g GrantContext
	if err := json.Unmarshal([]byte(os.Getenv("DUET_GPU_CONTEXT")), &g); err != nil {
		return err
	}
	return Serve(ctx, c, g)
}

func Serve(ctx context.Context, c Config, g GrantContext) error {
	if len(g.IDs) == 0 || len(g.UID) != 32 || strings.Trim(g.UID, "0123456789abcdef") != "" {
		return errors.New("missing GPU job context")
	}
	if err := Grant(c, g.Cwd, g.IDs, nil); err != nil {
		return err
	}
	return newServer(ctx, c, g, run).Run(ctx, &mcp.StdioTransport{})
}

func newServer(ctx context.Context, c Config, g GrantContext, execute func(context.Context, Config, GrantContext, Input) (string, error)) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "duet_gpu", Version: "1"}, nil)
	var gate sync.Mutex
	mcp.AddTool(s, &mcp.Tool{Name: "gpu_test", Description: fmt.Sprintf("Run a Python test on idle authorized GPUs %v. Write only to DUET_TEST_DIR. Logical IDs start at zero.", g.IDs)}, func(call context.Context, _ *mcp.CallToolRequest, in Input) (*mcp.CallToolResult, any, error) {
		if !gate.TryLock() {
			return nil, nil, errors.New("GPU test already running")
		}
		defer gate.Unlock()
		if err := in.check(g.IDs); err != nil {
			return nil, nil, err
		}
		if in.Timeout != nil {
			var cancel context.CancelFunc
			call, cancel = context.WithTimeout(call, time.Duration(*in.Timeout)*time.Second)
			defer cancel()
		}
		call, cancel := context.WithCancel(call)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		text, err := execute(call, c, g, in)
		if err != nil {
			text += "\n" + err.Error()
		}
		return &mcp.CallToolResult{IsError: err != nil, Content: []mcp.Content{&mcp.TextContent{Text: output.Redact(text)}}}, nil, nil
	})
	return s
}
func randBytes() (b [16]byte) { rand.Read(b[:]); return }
