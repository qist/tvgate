package phpgo

import (
	"testing"
)

// TestDateTimeClass：内置 DateTime 最小实现，覆盖 xxx.php 回看分支的用法
// （new DateTime('YmdHis') → modify('-8 hours') → format('YmdHis')）。
func TestDateTimeClass(t *testing.T) {
	out := runPHP(t, `<?php
date_default_timezone_set('UTC');
$d = new DateTime('20260904200000');
$d->modify('-8 hours');
echo $d->format('YmdHis') . "\n";
$d2 = new DateTime('2026-09-04 20:00:00');
$d2->modify('+1 day');
echo $d2->format('Y-m-d H:i:s') . "\n";
$d3 = new DateTime('20260904200000');
echo $d3->getTimestamp() . "\n";
$d3->setTimestamp(1788000000);
echo $d3->format('U') . "\n";
$d4 = new DateTime();
echo ($d4->getTimestamp() > 0 ? 'now-ok' : 'now-bad') . "\n";
$bad = new DateTime('not-a-date');
echo ($bad->format('YmdHis') === false ? 'parse-fail' : 'parse-ok') . "\n";
`)
	expectContains(t, out, "20260904120000")
	expectContains(t, out, "2026-09-05 20:00:00")
	// 20260904200000 UTC = 1788552000
	expectContains(t, out, "1788552000")
	expectContains(t, out, "1788000000")
	expectContains(t, out, "now-ok")
	expectContains(t, out, "parse-fail")
}

// TestDateTimeMultiPartModify：modify 支持多段相对表达式。
func TestDateTimeMultiPartModify(t *testing.T) {
	out := runPHP(t, `<?php
date_default_timezone_set('UTC');
$d = new DateTime('20260904200000');
$d->modify('+1 day -2 hours');
echo $d->format('YmdHis') . "\n";
`)
	expectContains(t, out, "20260905180000")
}

// TestDateTimeCreateFromFormatAndUnixts：createFromFormat 返回对象（失败返回 false），
// new DateTime('@ts') + setTimezone 可用（migyy.php 的 sysdate / 毫秒时间转换依赖）。
func TestDateTimeCreateFromFormatAndUnixts(t *testing.T) {
	out := runPHP(t, `<?php
date_default_timezone_set('Asia/Shanghai');
$d = DateTime::createFromFormat('YmdHis', '20261208092845', new DateTimeZone('Asia/Shanghai'));
echo $d->format('Y-m-d H:i:s') . "\n";
$bad = DateTime::createFromFormat('YmdHis', '', new DateTimeZone('Asia/Shanghai'));
echo ($bad === false ? 'false-ok' : 'false-bad') . "\n";
$u = new DateTime('@1788000000');
$u->setTimezone(new DateTimeZone('Asia/Shanghai'));
echo $u->format('Y-m-d H:i:s') . "\n";
`)
	expectContains(t, out, "2026-12-08 09:28:45")
	expectContains(t, out, "false-ok")
	// 1788000000 UTC = 2026-08-29 18:40:00 +08:00
	expectContains(t, out, "2026-08-29 18:40:00")
}
