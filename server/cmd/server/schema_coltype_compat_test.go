package main

// MariaDB 与 MySQL 8 对 information_schema 的返回口径不同，会让 schema 用例在
// 生产同线（MariaDB 11.8）上假红，而 CI（MySQL 8）是绿的。这里做统一归一：
//   - COLUMN_TYPE：MariaDB 给整型补显示宽度（tinyint(4) / bigint(20)），MySQL 8 不补；
//     整型忽略显示宽度，字符型仍保留宽度（varchar(16) ≠ varchar(8)）。
//   - COLUMN_DEFAULT：个别版本会带回成对单引号，比较前剥掉。

import "strings"

// colTypeEq 比较列类型（整型忽略显示宽度）。
func colTypeEq(got, want string) bool {
	if got == want {
		return true
	}
	return stripIntDisplayWidth(got) == stripIntDisplayWidth(want)
}

func stripIntDisplayWidth(s string) string {
	i := strings.IndexByte(s, '(')
	if i < 0 {
		return s
	}
	j := strings.IndexByte(s[i:], ')')
	if j < 0 {
		return s
	}
	base := strings.TrimSpace(s[:i])
	switch base {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint":
		// 去掉 "(N)"，保留 " unsigned" 等后缀。
		return base + s[i+j+1:]
	}
	return s
}

// colDefaultEq 比较默认值（忽略 MariaDB 可能带回的成对单引号）。
func colDefaultEq(got, want string) bool {
	return strings.Trim(strings.TrimSpace(got), "'") == want
}

// colTypeIsJSON 判断列是否为 JSON 列：MySQL 8 的 COLUMN_TYPE 是 json；
// MariaDB 的 JSON 是 LONGTEXT 别名，COLUMN_TYPE 报 longtext。
func colTypeIsJSON(got string) bool {
	g := strings.ToLower(strings.TrimSpace(got))
	return g == "json" || g == "longtext"
}
