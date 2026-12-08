package phpgo

import "testing"

// TestURLEncodePHPCompat 对齐原生 PHP 的 rawurlencode/urlencode 字符集。
// Go 的 url.PathEscape 会保留 + / = : @，曾导致 wolive_live.php 的双重编码
// 与原生不一致，服务端鉴权报 status=1。
func TestURLEncodePHPCompat(t *testing.T) {
	src := `<?php
$s = 'a b+c/d=e&f~g*中-_.';
echo rawurlencode($s) . "\n";
echo urlencode($s) . "\n";
echo rawurlencode(rawurlencode($s)) . "\n";
echo rawurldecode('a%20b%2Bc%2Fd') . "\n";
echo rawurldecode('a+b') . "\n";
echo urldecode('a+b') . "\n";
echo http_build_query(['a' => 'x y+z'], '', '&', PHP_QUERY_RFC3986) . "\n";
echo http_build_query(['a' => 'x y+z'], '', '&', PHP_QUERY_RFC1738) . "\n";
`
	env, err := Execute(src, nil, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	want := "a%20b%2Bc%2Fd%3De%26f~g%2A%E4%B8%AD-_.\n" +
		"a+b%2Bc%2Fd%3De%26f%7Eg%2A%E4%B8%AD-_.\n" +
		"a%2520b%252Bc%252Fd%253De%2526f~g%252A%25E4%25B8%25AD-_.\n" +
		"a b+c/d\n" +
		"a+b\n" +
		"a b\n" +
		"a=x%20y%2Bz\n" +
		"a=x+y%2Bz\n"
	if got := env.EchoOutput(); got != want {
		t.Fatalf("url encode mismatch:\n got=%q\nwant=%q", got, want)
	}
}
