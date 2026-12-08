package phpgo

import "testing"

// TestInterpMultibyteBoundary 验证双引号插值的变量名按 PHP 字节规则扫描：
// 中文/全角符号的字节 >=0x80 都属于变量名，必须整体吞掉，不能残留半个字符
// （否则输出非法 UTF-8，即“乱码”）。{$var} 则按显式边界取值。
func TestInterpMultibyteBoundary(t *testing.T) {
	src := `<?php
$comp = '足球';
$rp = 2;
echo "【$comp】1 场\n";
echo "回放 $rp）\n";
echo "【{$comp}】1 场\n";
echo "回放 {$rp}）\n";
`
	env, err := Execute(src, nil, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	// 前两行与原生 PHP 一致：】/） 被算进变量名（未定义 → 空），输出保持合法 UTF-8；
	// 后两行用 {$var} 明确边界，正常取值。
	want := "【 场\n回放 \n【足球】1 场\n回放 2）\n"
	if got := env.EchoOutput(); got != want {
		t.Fatalf("interpolation mismatch:\n got=%q\nwant=%q", got, want)
	}
}
