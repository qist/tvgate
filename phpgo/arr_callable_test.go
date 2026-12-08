package phpgo

import "testing"

// TestArrayCallbacks 验证 array_filter/array_map/uasort/usort 支持闭包回调，
// 以及 <=> 运算符（migyy.php 的筛选与排序依赖这些）。
func TestArrayCallbacks(t *testing.T) {
	src := `<?php
$rows = [
    ['sport' => '足球', 'n' => 2, 'k' => 'a'],
    ['sport' => '篮球', 'n' => 1, 'k' => 'b'],
    ['sport' => '足球', 'n' => 3, 'k' => 'c'],
];
$f = array_values(array_filter($rows, function ($r) { return $r['sport'] === '足球'; }));
echo "FILTER=" . count($f) . "\n";
$names = array_map(function ($r) { return $r['k']; }, $f);
echo "MAP=" . implode(',', $names) . "\n";
uasort($rows, function ($a, $b) { return $b['n'] <=> $a['n']; });
echo "UASORT=" . implode(',', array_column($rows, 'k')) . "\n";
usort($rows, function ($a, $b) { return $a['n'] <=> $b['n']; });
echo "USORT=" . implode(',', array_column($rows, 'k')) . "\n";
echo "CMP=" . (2 <=> 5) . (5 <=> 5) . (5 <=> 2) . "\n";
`
	env, err := Execute(src, nil, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	want := "FILTER=2\nMAP=a,c\nUASORT=c,a,b\nUSORT=b,a,c\nCMP=-101\n"
	if got := env.EchoOutput(); got != want {
		t.Fatalf("array callbacks failed:\n got=%q\nwant=%q", got, want)
	}
}

// TestNumericArrayKeys 验证 PHP 数组的规范数字键在 foreach/array_keys 中还原为 int，
// json_encode 时输出数字而不是字符串（wolive_live.php 频道列表依赖）。
func TestNumericArrayKeys(t *testing.T) {
	src := `<?php
$m = [2665 => 'a', 'x' => 'b', 481 => 'c'];
foreach ($m as $k => $v) {
    echo (is_int($k) ? 'int' : 'str') . ':' . $k . ' ';
}
echo "\n" . json_encode(array_keys($m)) . "\n";
echo json_encode(['cid' => 2665]) . "\n";
`
	env, err := Execute(src, nil, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	want := "int:2665 str:x int:481 \n[2665,\"x\",481]\n{\"cid\":2665}\n"
	if got := env.EchoOutput(); got != want {
		t.Fatalf("numeric keys failed:\n got=%q\nwant=%q", got, want)
	}
}
