package phpgo

import "testing"

// TestPostIncInExpr 验证表达式内的后缀自增（如 if ($i++ >= 60)、$arr[$k]++）能正确解析求值。
func TestPostIncInExpr(t *testing.T) {
	src := `<?php
$i = 0;
$n = 0;
$comps = ['a', 'b', 'c'];
foreach ($comps as $c) {
    if ($i++ >= 2) break;
    $n++;
}
$arr = [10, 20];
$k = 0;
$x = $arr[$k]++;
$y = $arr[$k];
$f = 1.5;
$f++;
echo "I=$i N=$n X=$x Y=$y F=$f\n";
`
	env, err := Execute(src, nil, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	want := "I=3 N=2 X=10 Y=11 F=2.5\n"
	if got := env.EchoOutput(); got != want {
		t.Fatalf("postfix inc in expr failed:\n got=%q\nwant=%q", got, want)
	}
}

// TestExitEvaluatesArg 验证 exit(f()) 会先执行 f()（其 echo 输出不能丢），再退出。
func TestExitEvaluatesArg(t *testing.T) {
	src := `<?php
function f() { echo "IN\n"; return 0; }
echo "BEFORE\n";
exit(f());
`
	env, err := Execute(src, nil, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !env.ExitCalled() {
		t.Fatalf("期望触发 exit()，实际未触发")
	}
	want := "BEFORE\nIN\n"
	if got := env.EchoOutput(); got != want {
		t.Fatalf("exit arg output failed:\n got=%q\nwant=%q", got, want)
	}
}
