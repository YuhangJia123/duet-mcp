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
func modeText(p profile) string {
	return strings.TrimSpace(templateText(p.name)) + " 默认交付 " + p.fields + "\n"
}
func renderSkill(host string, w io.Writer) error {
	if host != "codex" && host != "antigravity" {
		return fmt.Errorf("expected codex or antigravity")
	}
	fmt.Fprintf(w, "---\nname: duet\ndescription: 用于用户要求 Duet 或授权协作的开发、调研、测试和独立审计。\n---\n\n# Duet\n\n## 共同规则\n\n%s\n## 工作模式\n", templateText("rules"))
	for _, k := range []string{"开发", "审计", "实现", "调研"} {
		fmt.Fprintf(w, "\n### %s\n\n%s", k, modeText(profiles[k]))
	}
	_, e := fmt.Fprintf(w, "\n## 工具接入\n\n%s", templateText("tools/"+host))
	return e
}
