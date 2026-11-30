package config

import (
	"fmt"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// maxDepth は、文書の入れ子とアンカーの参照をたどる深さの上限。
const maxDepth = 100

// strictDecode は、YAML の文書を構造体に厳格に読み込む。
//   - 定義されていないキーは、そのキーのパスと行番号をエラーに含める
//   - 型の違う値は、キーのパスと期待する型をエラーに含める（値そのものは出さない。値に秘密が書かれることがあるため）
//   - 同じキーの重複をエラーにする
//
// path は、エラーに書くキーのパスの接頭辞（ルートは空文字列）。
func strictDecode(doc *yaml.Node, out any, path string) error {
	return decodeNode(doc, reflect.ValueOf(out).Elem(), path, 0)
}

func decodeNode(n *yaml.Node, rv reflect.Value, path string, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("%s: 入れ子が深すぎます", orRoot(path))
	}
	for n != nil && (n.Kind == yaml.DocumentNode || n.Kind == yaml.AliasNode) {
		if n.Kind == yaml.DocumentNode {
			if len(n.Content) == 0 {
				return nil
			}
			n = n.Content[0]
			continue
		}
		if n.Alias == nil {
			break
		}
		n = n.Alias
		depth++
		if depth > maxDepth {
			return fmt.Errorf("%s: アンカーの参照が深すぎます", orRoot(path))
		}
	}
	if n == nil || n.Tag == "!!null" {
		rv.Set(reflect.Zero(rv.Type()))
		return nil
	}
	t := rv.Type()
	switch t.Kind() {
	case reflect.Pointer:
		p := reflect.New(t.Elem())
		if err := decodeNode(n, p.Elem(), path, depth+1); err != nil {
			return err
		}
		rv.Set(p)
		return nil
	case reflect.Struct:
		return decodeMapping(n, rv, path, depth)
	case reflect.Map:
		return decodeMap(n, rv, path, depth)
	case reflect.Slice:
		return decodeSequence(n, rv, path, depth)
	case reflect.String:
		if n.Kind != yaml.ScalarNode {
			return typeError(n, path, "文字列")
		}
		rv.SetString(n.Value)
		return nil
	case reflect.Int:
		var v int64
		if n.Kind != yaml.ScalarNode || n.Tag != "!!int" || n.Decode(&v) != nil {
			return typeError(n, path, "整数")
		}
		rv.SetInt(v)
		return nil
	case reflect.Float64:
		var v float64
		if n.Kind != yaml.ScalarNode || n.Tag != "!!int" && n.Tag != "!!float" || n.Decode(&v) != nil {
			return typeError(n, path, "数値")
		}
		rv.SetFloat(v)
		return nil
	case reflect.Bool:
		var v bool
		if n.Kind != yaml.ScalarNode || n.Tag != "!!bool" || n.Decode(&v) != nil {
			return typeError(n, path, "真偽値（true か false）")
		}
		rv.SetBool(v)
		return nil
	}
	return fmt.Errorf("%s: この場所には対応していない型があります", orRoot(path))
}

func decodeMapping(n *yaml.Node, rv reflect.Value, path string, depth int) error {
	if n.Kind != yaml.MappingNode {
		return typeError(n, path, "キーと値のまとまり（マップ）")
	}
	fields := structFields(rv.Type())
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, val := n.Content[i], n.Content[i+1]
		if key.Kind != yaml.ScalarNode {
			return fmt.Errorf("%s: キーは文字列にしてください（%d行目）", orRoot(path), key.Line)
		}
		name := key.Value
		idx, ok := fields[name]
		if !ok {
			return fmt.Errorf("%s は定義されていないキーです（%d行目）", join(path, name), key.Line)
		}
		if seen[name] {
			return fmt.Errorf("%s が重複しています（%d行目）", join(path, name), key.Line)
		}
		seen[name] = true
		if err := decodeNode(val, rv.Field(idx), join(path, name), depth+1); err != nil {
			return err
		}
	}
	return nil
}

func decodeMap(n *yaml.Node, rv reflect.Value, path string, depth int) error {
	if n.Kind != yaml.MappingNode {
		return typeError(n, path, "キーと値のまとまり（マップ）")
	}
	m := reflect.MakeMapWithSize(rv.Type(), len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, val := n.Content[i], n.Content[i+1]
		if key.Kind != yaml.ScalarNode || strings.TrimSpace(key.Value) == "" {
			return fmt.Errorf("%s: キーは空でない文字列にしてください（%d行目）", orRoot(path), key.Line)
		}
		k := reflect.ValueOf(key.Value).Convert(rv.Type().Key())
		if m.MapIndex(k).IsValid() {
			return fmt.Errorf("%s.%s が重複しています（%d行目）", path, key.Value, key.Line)
		}
		elem := reflect.New(rv.Type().Elem()).Elem()
		if err := decodeNode(val, elem, join(path, key.Value), depth+1); err != nil {
			return err
		}
		m.SetMapIndex(k, elem)
	}
	rv.Set(m)
	return nil
}

func decodeSequence(n *yaml.Node, rv reflect.Value, path string, depth int) error {
	if n.Kind != yaml.SequenceNode {
		return typeError(n, path, "リスト")
	}
	s := reflect.MakeSlice(rv.Type(), len(n.Content), len(n.Content))
	for i, c := range n.Content {
		if err := decodeNode(c, s.Index(i), fmt.Sprintf("%s[%d]", path, i), depth+1); err != nil {
			return err
		}
	}
	rv.Set(s)
	return nil
}

// structFields は、構造体の yaml タグの名前と、フィールドの位置の対応を作る。
func structFields(t reflect.Type) map[string]int {
	out := map[string]int{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.PkgPath != "" {
			continue // 非公開のフィールド
		}
		tag := f.Tag.Get("yaml")
		if tag == "-" {
			continue
		}
		if name, _, _ := strings.Cut(tag, ","); name != "" {
			out[name] = i
		} else {
			out[strings.ToLower(f.Name)] = i
		}
	}
	return out
}

func typeError(n *yaml.Node, path, want string) error {
	return fmt.Errorf("%s: %sを指定してください（%d行目）", orRoot(path), want, n.Line)
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

func orRoot(path string) string {
	if path == "" {
		return "（ファイルの先頭）"
	}
	return path
}
