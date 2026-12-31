package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/buerka/codex-mcp/internal/output"
	"github.com/buerka/codex-mcp/internal/worker"
)

// priorInjector appends context_from deliveries to the prompt when the run
// starts, so a downstream job can be dispatched together with its upstreams.
type priorInjector struct{ base worker.Runner }

func (p priorInjector) Run(ctx context.Context, s worker.RunSpec, h worker.Hooks) (worker.RunResult, error) {
	if len(s.Prior) == 0 {
		return p.base.Run(ctx, s, h)
	}
	var b strings.Builder
	b.WriteString(s.Prompt)
	b.WriteString("\n前序交付（服务端按 context_from 注入的现场地图，仅作线索：按当前要求核对现场后定点读取，不重复通读，不扩大权限）")
	for _, d := range s.Prior {
		data, err := os.ReadFile(d.Path)
		text := strings.TrimSpace(string(data))
		if err != nil || text == "" {
			return worker.RunResult{}, fmt.Errorf("context_from %s: no delivery to hand over", d.Job)
		}
		fmt.Fprintf(&b, "\n=== %s mode=%s ===\n%s", d.Job, d.Mode, output.Redact(text))
	}
	s.Prompt = b.String()
	return p.base.Run(ctx, s, h)
}
