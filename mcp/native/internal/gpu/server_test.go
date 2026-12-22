package gpu

import (
	"context"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"testing"
	"time"
)

func TestMCPGrantAndStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	job, stop := context.WithCancel(ctx)
	defer stop()
	entered := make(chan struct{})
	ended := make(chan struct{})
	server := newServer(job, Config{}, GrantContext{IDs: []int{3}}, func(call context.Context, c Config, g GrantContext, in Input) (string, error) {
		close(entered)
		<-call.Done()
		close(ended)
		return "", call.Err()
	})
	st, ct := mcp.NewInMemoryTransports()
	go server.Run(ctx, st)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	call := func(id int) (*mcp.CallToolResult, error) {
		return cs.CallTool(ctx, &mcp.CallToolParams{Name: "gpu_test", Arguments: Input{IDs: []int{id}, Args: []string{"-V"}}})
	}
	if r, err := call(2); err != nil || !r.IsError {
		t.Fatal(r, err)
	}
	result := make(chan error, 1)
	go func() { _, e := call(3); result <- e }()
	select {
	case <-entered:
	case e := <-result:
		t.Fatalf("test did not start %v", e)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stop()
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("job cancellation did not reach runner")
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
