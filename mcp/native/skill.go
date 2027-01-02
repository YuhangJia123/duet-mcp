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

// renderSkill writes the single MCP Skill. Only the tool-access paragraph
// depends on the host: tools/mcp-<host> when the repo ships one (claude),
// otherwise the generic tools/mcp that the installing agent adapts.
func renderSkill(w io.Writer, host string) error {
	access := "tools/mcp"
	if _, e := prompts.ReadFile("prompts/tools/mcp-" + host + ".txt"); e == nil {
		access = "tools/mcp-" + host
	}
	fmt.Fprintf(w, "---\nname: duet\ndescription: Duet 通用多 Agent 协作开发与独立审计工作流（build / verify / scout 三模式 × 总包/叶子 + DAG 拓扑调度 + 硬门禁验证）。\n---\n\n# Duet\n\n## 主聊天工作流\n\n%s\n## 共同规则\n\n%s\n%s\n## 工作模式\n", templateText("main"), templateText("rules"), templateText("dispatch"))
	fmt.Fprintf(w, "\n%s", templateText("modes-brief"))
	_, e := fmt.Fprintf(w, "\n## 工具接入\n\n%s%s", templateText(access), templateText("tools/managed"))
	return e
}
