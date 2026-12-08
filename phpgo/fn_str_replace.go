package phpgo

import "strings"

// asciiLower 仅做 ASCII 小写折叠。PHP 的 str_ireplace 只按字节做 ASCII 大小写折叠，
// 用 strings.ToLower 会改变部分 Unicode 字符的字节长度，导致与原串下标错位。
func asciiLower(s string) string {
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

// strReplaceOne 单组替换；fold=true 时按 ASCII 大小写不敏感匹配，保留原串大小写。
func strReplaceOne(subj, search, repl string, fold bool) string {
	if search == "" {
		return subj
	}
	if !fold {
		return strings.ReplaceAll(subj, search, repl)
	}
	low := asciiLower(subj)
	lowSearch := asciiLower(search)
	var b strings.Builder
	idx := 0
	for {
		pos := strings.Index(low[idx:], lowSearch)
		if pos < 0 {
			b.WriteString(subj[idx:])
			break
		}
		b.WriteString(subj[idx : idx+pos])
		b.WriteString(repl)
		idx += pos + len(lowSearch)
	}
	return b.String()
}

// phpStrReplace 实现 PHP str_replace / str_ireplace 的数组语义：
//   - search 为数组时逐项替换；replace 为数组时按相同下标取替换串（缺失补 ""）
//   - search 为标量而 replace 为数组时，取 replace 第一个元素（PHP 行为）
//   - subject 为数组时逐元素替换并保持键
func phpStrReplace(search, replace, subject Value, fold bool) Value {
	if subject.Kind == KindArray {
		out := NewArray()
		for _, k := range subject.Keys {
			out.ArraySet(NewString(k), phpStrReplace(search, replace, subject.Arr[k], fold))
		}
		return out
	}

	var searches []string
	if search.Kind == KindArray {
		for _, k := range search.Keys {
			searches = append(searches, search.Arr[k].ToString())
		}
	} else {
		searches = []string{search.ToString()}
	}

	var reps []string
	replaceIsArr := replace.Kind == KindArray
	if replaceIsArr {
		for _, k := range replace.Keys {
			reps = append(reps, replace.Arr[k].ToString())
		}
	}

	subj := subject.ToString()
	for i, s := range searches {
		var r string
		if replaceIsArr {
			if i < len(reps) {
				r = reps[i]
			}
		} else {
			r = replace.ToString()
		}
		subj = strReplaceOne(subj, s, r, fold)
	}
	return NewString(subj)
}

func init() {
	builtins["str_replace"] = func(e *Env, a []Value) (Value, error) {
		if len(a) < 3 {
			return NewString(""), nil
		}
		return phpStrReplace(a[0], a[1], a[2], false), nil
	}
}
