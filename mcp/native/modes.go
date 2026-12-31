package main

// modeProfile defines the prompt template and default delivery contract for
// each orthogonal mode ("build" | "verify").
type modeProfile struct {
	name   string
	fields string
}

var modeProfiles = map[string]modeProfile{
	"build":  {name: "build", fields: "【完成】【变更】【现场地图：涉及文件与行号范围、关键符号/接口、验收命令、踩过的坑】【验证】【四反自省与防御净增】【未完成】【未测】；计划外防御性代码须停手报 STATUS: NEED_APPROVAL。"},
	"verify": {name: "verify", fields: "【核心与防线逐条核查】【本步回归】【验收缺口】【防御膨胀核验】【历史缺口】【后续步骤】末行 VERDICT: PASS、FAIL 或 INCOMPLETE，证据不足用 INCOMPLETE。"},
}
