package phpgo

func init() {
	builtins["str_ireplace"] = func(e *Env, a []Value) (Value, error) {
		if len(a) < 3 {
			return NewString(""), nil
		}
		return phpStrReplace(a[0], a[1], a[2], true), nil
	}
}
