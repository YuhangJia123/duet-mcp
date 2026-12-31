package main

import (
	"embed"
	"fmt"
	"io"
	"strings"
)

//go:embed prompts
var prompts embed.FS

func templateText(name string) string {
	b, e := prompts.ReadFile("prompts/" + name + ".txt")
	if e != nil {
		panic(e)
	}
	return string(b)
}

func modeText(p modeProfile) string {
	return strings.TrimSpace(templateText(p.name)) + "\n交付格式：" + p.fields + "\n"
}

// renderSkill writes the single MCP Skill; host-specific tool names live in
// tools/mcp and are adapted by the installing agent.
func renderSkill(w io.Writer) error {
	fmt.Fprintf(w, "---\nname: duet\ndescription: Duet 通用多 Agent 协作开发与独立审计工作流（build / verify / scout 三模式 × 总包/叶子 + DAG 拓扑调度 + 硬门禁验证）。\n---\n\n# Duet\n\n## 共同规则\n\n%s\n%s\n## 工作模式\n", templateText("rules"), templateText("dispatch"))
	for _, k := range []string{"build", "verify", "scout"} {
		fmt.Fprintf(w, "\n### mode=%s\n\n%s", k, modeText(modeProfiles[k]))
	}
	for _, s := range []string{"coordinator", "leaf"} {
		fmt.Fprintf(w, "\n### scope=%s\n\n%s", s, templateText(s))
	}
	_, e := fmt.Fprintf(w, "\n## 工具接入\n\n%s%s", templateText("tools/mcp"), templateText("tools/managed"))
	return e
}
