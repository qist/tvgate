package phpgo

import (
	"strings"
	"testing"
)

// TestNestedIndexAssign 验证函数/表达式中的嵌套下标赋值与自增（$states[$i]['k']++、
// $rows[$i]['play'] = ...）。此前这类写入被静默丢弃，取流循环因此永远退不出。
func TestNestedIndexAssign(t *testing.T) {
	src := `<?php
$s = [7 => ['n' => 0, 'done' => false]];
$i = 7;
$s[$i]['n']++;
$s[$i]['n']++;
$s[$i]['done'] = true;
$s[$i]['deep']['v'] = 'x';
echo "N=" . $s[$i]['n'] . " DONE=" . ($s[$i]['done'] ? 'yes' : 'no') . " V=" . $s[$i]['deep']['v'] . "\n";
function fill(&$rows) {
    $rows[3]['k'] = 'v';
    $rows[3]['n']++;
}
$a = [3 => ['n' => 0]];
fill($a);
echo "REF=" . $a[3]['k'] . $a[3]['n'] . "\n";
`
	env, err := Execute(src, nil, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	want := "N=2 DONE=yes V=x\nREF=v1\n"
	if got := env.EchoOutput(); got != want {
		t.Fatalf("nested index assign failed:\n got=%q\nwant=%q", got, want)
	}
}

// TestCurlMultiGetcontentHeader 验证 curl_multi_getcontent 在 CURLOPT_HEADER 下
// 与 curl_exec 一样返回「响应头 + 空行 + 正文」，脚本按 header_size 截取正文才正确。
func TestCurlMultiGetcontentHeader(t *testing.T) {
	proxy := func(method, url string, opts *CurlOptions) (*ProxyResult, error) {
		return &ProxyResult{
			Body:       "hello",
			StatusCode: 200,
			Headers:    []string{"Content-Type: text/plain", "Login: true"},
		}, nil
	}
	src := `<?php
$ch = curl_init('http://example.test/x');
curl_setopt_array($ch, [
    CURLOPT_RETURNTRANSFER => true,
    CURLOPT_HTTPHEADER => ['X-Test: 1'],
    CURLOPT_HEADER => true,
]);
$mh = curl_multi_init();
curl_multi_add_handle($mh, $ch);
do { $st = curl_multi_exec($mh, $running); } while ($running > 0 && $st === CURLM_OK);
$resp = curl_multi_getcontent($ch);
$info = curl_getinfo($ch);
$hs = (int)$info['header_size'];
echo "START=" . (strpos($resp, 'HTTP/1.1 200') === 0 ? 'yes' : 'no') . "\n";
echo "BODY=" . substr($resp, $hs) . "\n";
`
	env, err := Execute(src, proxy, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	out := env.EchoOutput()
	if !strings.Contains(out, "START=yes") {
		t.Fatalf("multi response should start with status line, got=%q", out)
	}
	if !strings.Contains(out, "BODY=hello") {
		t.Fatalf("body after header_size mismatch, got=%q", out)
	}
}
