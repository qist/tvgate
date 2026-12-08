package phpgo

func init() {
	builtins["array_map"] = func(e *Env, a []Value) (Value, error) {
		if len(a) < 2 {
			return NewArray(), nil
		}
		result := NewArray()
		if len(a) == 2 {
			arr := a[1]
			if arr.Kind != KindArray {
				return NewArray(), nil
			}
			for _, k := range arr.Keys {
				v := arr.Arr[k]
				mapped := v
				if a[0].Kind != KindNull {
					r, err := callCallable(e, a[0], []Value{v})
					if err != nil {
						return result, err
					}
					mapped = r
				}
				// 单数组时保留原键（PHP 行为）
				result.ArraySet(NewString(k), mapped)
			}
			return result, nil
		}
		// 多数组：按位置打包，结果重排为 0..n-1，长度取最短（PHP 行为）
		lists := make([][]Value, len(a)-1)
		length := -1
		for i := 1; i < len(a); i++ {
			if a[i].Kind != KindArray {
				return NewArray(), nil
			}
			vals := make([]Value, len(a[i].Keys))
			for j, k := range a[i].Keys {
				vals[j] = a[i].Arr[k]
			}
			lists[i-1] = vals
			if length < 0 || len(vals) < length {
				length = len(vals)
			}
		}
		for idx := 0; idx < length; idx++ {
			args := make([]Value, len(lists))
			for i := range lists {
				args[i] = lists[i][idx]
			}
			mapped := NewNull()
			if a[0].Kind != KindNull {
				r, err := callCallable(e, a[0], args)
				if err != nil {
					return result, err
				}
				mapped = r
			}
			result.ArraySet(NewInt(int64(idx)), mapped)
		}
		return result, nil
	}
}
