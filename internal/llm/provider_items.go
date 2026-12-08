package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// rawJSON 把已解码的 JSON 值重新编码为原始 JSON 值，用于 provider 输出项的
// 原样回放（字段与值不变，键顺序由编码器决定）。
func rawJSON(value any) jsontext.Value {
	if value == nil {
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return jsontext.Value(data)
}

// rawObject 把原始 JSON 值解析为对象；非对象返回 nil。
func rawObject(raw jsontext.Value) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	return asObject(parseJSONValue(raw))
}

// hasCiphertext 判断 reasoning 项是否带非空 encrypted_content。
func hasCiphertext(item map[string]any) bool {
	text, ok := stringAt(item, "encrypted_content")
	return ok && text != ""
}

// includeCiphertext 注入 include: ["reasoning.encrypted_content"]：已有
// 数组则去重追加；用户给的非数组形态保持原样，不覆盖。与 Rig 的
// include_ciphertext 对齐（数组语义一致）。
func includeCiphertext(body map[string]any) {
	const ciphertext = "reasoning.encrypted_content"
	existing, present := body["include"]
	if present {
		list, ok := existing.([]any)
		if !ok {
			return
		}
		for _, item := range list {
			if text, ok := asString(item); ok && text == ciphertext {
				return
			}
		}
		body["include"] = append(list, ciphertext)
		return
	}
	body["include"] = []any{ciphertext}
}
