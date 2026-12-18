package tools

import "encoding/json"

// 导出的 schema 构造辅助（供 engine 里注册工具时用）。

// SchemaOf 构造一个 object schema。
func SchemaOf(props map[string]any, required ...string) json.RawMessage {
	return schemaOf(props, required...)
}

// Str 是一个 string 属性。
func Str(desc string) map[string]any { return str(desc) }

// Num 是一个 integer 属性。
func Num(desc string) map[string]any { return num(desc) }

// Bool 是一个 boolean 属性。
func Bool(desc string) map[string]any { return boolean(desc) }

// StrEnum 是一个 enum 字符串属性。
func StrEnum(desc string, vals ...string) map[string]any { return strEnum(desc, vals...) }

// Arr 是一个数组属性。
func Arr(desc string, items any) map[string]any {
	return map[string]any{"type": "array", "description": desc, "items": items}
}

// Obj 是嵌套对象属性。
func Obj(desc string, schema json.RawMessage) map[string]any {
	return map[string]any{"type": "object", "description": desc, "properties": schema}
}

// AnyObj 是一个「任意结构的对象」属性（key 不固定，接受任意字段）。
// 用于 run_parallel 的 args 这种「把参数原样转发给别的工具」的字段。
func AnyObj(desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc, "additionalProperties": true}
}
