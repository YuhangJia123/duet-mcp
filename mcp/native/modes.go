package main

// modeProfile defines the prompt template and default delivery contract for
// each mode ("build" | "verify" | "scout").
type modeProfile struct {
	name   string
	fields string
}

var modeProfiles = map[string]modeProfile{
	"build":  {name: "build", fields: "首行按需写 STATUS；随后依次给出 【完成】【变更】【现场地图】（涉及文件与符号/行号、关键接口、验收命令、踩过的坑）【验证】【红线核查】【防线自审】（E 四反逐条与四类防御净增 +N/-M）【未完成】。"},
	"scout":  {name: "scout", fields: "依次给出 【现场地图】（每个目标点写 文件路径 + 函数/类/符号名 + 行号范围、上下游调用与必保接口、相关测试与验收命令、已知坑与约束）【未查清】。"},
	"verify": {name: "verify", fields: "首段【审计基线】（本次审到的 commit 与未过条目编号），随后依次给出 【红线核查】（总包；leaf 免写）【发现】（按风险排序，每条写严重度、位置、预期、实测、复现步骤、建议，并注明本步回归或历史缺口）【防御膨胀核验】【验收缺口】【后续步骤】；末行单独一行 VERDICT: PASS、VERDICT: FAIL 或 VERDICT: INCOMPLETE，证据不足用 INCOMPLETE，进程退出码 0 不代替结论。"},
}

// leafBuildProfile is the short work-order brief injected into build leaves.
var leafBuildProfile = modeProfile{name: "leaf-build", fields: "首行按需写 STATUS；随后依次给出 【完成】【变更】【现场地图】（涉及文件与符号/行号、关键接口、验收命令、踩过的坑）【验证】（真实命令与 passed/failed/skipped 原始统计）【防御净增】（四类 +N/-M：计划外校验/封签字段、宽吞错兜底、兼容壳骗绿、脆性 sleep 或膨胀成手搓解析器的启发式）【未完成】。"}
