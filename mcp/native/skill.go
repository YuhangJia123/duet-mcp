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
	return strings.TrimSpace(templateText(p.name)) + " 默认交付 " + p.fields + "\n"
}

func renderSkill(host string, w io.Writer) error {
	if host != "codex" && host != "antigravity" && host != "codex-mcp" {
		return fmt.Errorf("expected codex, codex-mcp or antigravity")
	}
	fmt.Fprintf(w, "---\nname: duet\ndescription: Duet v2 通用多 Agent 协作开发与独立审计工作流（2x2 正交模式 + DAG 拓扑调度 + 硬门禁验证）。\n---\n\n# Duet\n\n## 共同规则\n\n%s\n## 工作模式（2x2 正交）\n", templateText("rules"))
	for _, k := range []string{"build", "verify"} {
		fmt.Fprintf(w, "\n### mode=%s\n\n%s", k, modeText(modeProfiles[k]))
	}
	for _, s := range []string{"coordinator", "leaf"} {
		fmt.Fprintf(w, "\n### scope=%s\n\n%s", s, templateText(s))
	}
	_, e := fmt.Fprintf(w, "\n## 工具接入\n\n%s", hostTools(host))
	return e
}

func hostTools(host string) string {
	if host == "codex" {
		return templateText("tools/codex")
	}
	return templateText("tools/"+host) + templateText("tools/managed")
}
