package phpgo

import "testing"

// TestStrReplaceArrays 覆盖 PHP str_replace 的数组参数语义（migyy.php 用数组占位符替换）。
func TestStrReplaceArrays(t *testing.T) {
	src := `<?php
$tpl = 'x/{date}/{competition}/y';
echo str_replace(['{date}', '{competition}'], ['0', 'all'], $tpl) . "\n";
echo str_replace(['a', 'b'], 'z', 'abc') . "\n";
echo str_replace('a', ['X', 'Y'], 'abc') . "\n";
echo str_replace(['a', 'b'], ['1'], 'ab') . "\n";
echo implode(',', str_replace(['a'], ['b'], ['a1', 'a2'])) . "\n";
echo str_ireplace(['HELLO', 'World'], ['hi', 'earth'], 'Hello world') . "\n";
`
	env, err := Execute(src, nil, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	want := "x/0/all/y\nzzc\nXbc\n1\nb1,b2\nhi earth\n"
	if got := env.EchoOutput(); got != want {
		t.Fatalf("str_replace arrays failed:\n got=%q\nwant=%q", got, want)
	}
}
