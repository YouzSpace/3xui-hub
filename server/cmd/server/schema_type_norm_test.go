package main

// 列类型断言的归一化工具。
//
// 背景：information_schema.COLUMNS.COLUMN_TYPE 的文本形态由服务端决定 ——
// MySQL 8 回显 "bigint unsigned" / "tinyint"（不带显示宽度），
// MariaDB 11.8 回显 "bigint(20) unsigned" / "tinyint(4)"（带宽度）。
// 本仓库规定集成测试跑 MariaDB 11.8（与生产同版本线），按 MySQL 的形态硬比字符串
// 会在这两处必然失败，而那跟被测的 ensureSchema 无关。
//
// 断言该钉的是「类型语义」（无符号 / 宽度 / 家族），所以统一过一层归一化：
// 去掉整数族的显示宽度（MariaDB 的 20 / 4 / 1 都是隐式宽度），其余原样保留。

import "regexp"

// intDisplayWidthRe 匹配整数类型的显示宽度：(20) / (4) / (1) / (10) 等。
// 只对整数族生效 —— varchar(16) 的 (16) 是有意义的上限，不能删。
var intDisplayWidthRe = regexp.MustCompile(`^(tinyint|smallint|mediumint|int|bigint)\(\d+\)`)

// normColumnType 把 COLUMN_TYPE 归一成与服务端无关的形态。
//
//	tinyint(4)            → tinyint
//	tinyint(1)            → tinyint(1)   ← 布尔语义，保留（项目里刻意用 tinyint(1) 表布尔）
//	bigint(20) unsigned   → bigint unsigned
//	varchar(16)           → varchar(16)  ← 不动
//	longtext              → json         ← MariaDB 的 JSON 是 longtext 别名 + CHECK(json_valid)
func normColumnType(t string) string {
	// MariaDB 把 JSON 实现成 longtext 别名，information_schema 里看到的是 longtext。
	if t == "longtext" {
		return "json"
	}
	// tinyint(1) 是项目里表布尔的固定写法，宽度有意义，原样返回。
	if t == "tinyint(1)" {
		return t
	}
	return intDisplayWidthRe.ReplaceAllString(t, "$1")
}

// normColumnDefault 把 COLUMN_DEFAULT 归一成与服务端无关的形态。
//
// MariaDB 会把字符串默认值连引号一起回显（'inherit'），MySQL 只给裸值（inherit）。
// 断言关心的是「默认值是什么」，不是服务端怎么加引号。
func normColumnDefault(d string) string {
	if len(d) >= 2 && d[0] == '\'' && d[len(d)-1] == '\'' {
		return d[1 : len(d)-1]
	}
	return d
}
