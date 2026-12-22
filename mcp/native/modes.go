package main

type profile struct{ name, fields string }

var profiles = map[string]profile{
	"开发": {"develop", "【完成】【变更】【验证】【未完成】【未测】"},
	"审计": {"review", "【本步回归】【验收缺口】【历史缺口】【后续步骤】末行 VERDICT: PASS、FAIL 或 INCOMPLETE，证据不足用 INCOMPLETE。"},
	"实现": {"implement", "【变更】【验证】【未完成】【未测】"},
	"调研": {"research", "【结论】【证据】【限制】"},
}
