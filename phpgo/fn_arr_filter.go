package phpgo

func init() {
	builtins["array_filter"] = func(e *Env, a []Value) (Value, error) {
		if len(a) < 1 || a[0].Kind != KindArray {
			return NewArray(), nil
		}
		result := NewArray()
		for _, k := range a[0].Keys {
			v := a[0].Arr[k]
			keep := true
			if len(a) >= 2 && a[1].Kind != KindNull {
				// 回调可能是闭包（KindArray）或函数名字符串，统一走 callCallable
				r, err := callCallable(e, a[1], []Value{v})
				if err != nil {
					return result, err
				}
				keep = r.ToBool()
			} else {
				keep = v.ToBool()
			}
			if keep {
				// PHP array_filter 保留原键
				result.ArraySet(NewString(k), v)
			}
		}
		return result, nil
	}
}
