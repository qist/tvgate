package phpgo

import "testing"

// TestOpenSSLDesEdeCBC 对齐原生 PHP 的 des-ede-cbc（wolive_live.php 用它加密信封）。
// 基准向量由 PHP 8.5 / OpenSSL 计算：
//   key = "8wrap2ih" 重复，iv = 01..08，明文 "hello world"
//   8 字节 key  → 26f882566268abed7c51de5bafc58086
//   16/24 字节  → 34bdc4e5f60d94548cc3f9c4ac21e81d
func TestOpenSSLDesEdeCBC(t *testing.T) {
	src := `<?php
$iv = "\x01\x02\x03\x04\x05\x06\x07\x08";
$full = str_repeat('8wrap2ih', 3);
foreach ([8, 16, 24] as $n) {
    $k = substr($full, 0, $n);
    $c = openssl_encrypt('hello world', 'des-ede-cbc', $k, OPENSSL_RAW_DATA, $iv);
    echo $n . ':' . bin2hex($c) . ':' . openssl_decrypt($c, 'des-ede-cbc', $k, OPENSSL_RAW_DATA, $iv) . "\n";
}
`
	env, err := Execute(src, nil, nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	want := "8:26f882566268abed7c51de5bafc58086:hello world\n" +
		"16:34bdc4e5f60d94548cc3f9c4ac21e81d:hello world\n" +
		"24:34bdc4e5f60d94548cc3f9c4ac21e81d:hello world\n"
	if got := env.EchoOutput(); got != want {
		t.Fatalf("des-ede-cbc mismatch:\n got=%q\nwant=%q", got, want)
	}
}
