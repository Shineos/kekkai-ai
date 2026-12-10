package mcp

import "strings"

// ChildEnvironment は、対象 MCP サーバー（子プロセス）に渡す環境変数を組み立てる。
//
// inherit が true のときは nil を返す。exec.Cmd では Env が nil のとき全継承になる。
// false のときは base から KEKKAI_ で始まる変数（ゲートウェイ自身の資格情報）を除き、
// pass に列挙した名前だけを base から拾い直して加える。pass は「明示的に許可した変数」だけを通す。
func ChildEnvironment(base []string, pass []string, inherit bool) []string {
	if inherit {
		return nil
	}
	env := make([]string, 0, len(base))
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "KEKKAI_") {
			continue
		}
		env = append(env, kv)
	}
	seen := make(map[string]struct{}, len(pass))
	for _, name := range pass {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		for _, kv := range base {
			if strings.HasPrefix(kv, name+"=") {
				env = append(env, kv)
				break
			}
		}
	}
	return env
}

// ValidEnvName は、--pass-env に指定できる環境変数名かを返す。
func ValidEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r == '_':
		case r >= 'A' && r <= 'Z':
		case r >= 'a' && r <= 'z':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}
