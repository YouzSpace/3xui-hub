package domainops

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// serverNameLineRe 抽出 conf 行里 server_name 的参数部分。
// `.*` 贪婪，与旧助手 sed 的 `s/.*server_name[[:space:]]*//` 一致（取行内最后一次出现）。
var serverNameLineRe = regexp.MustCompile(`^.*server_name[ \t]+([^;]*);?`)

// ConfConflicts 扫描 confDir 下其它 *.conf 已声明的 server_name，返回
// 域名 → 占用文件路径（每个域名取第一个命中的文件，与旧助手相同）。
//
// 规则对齐旧助手 find_conf_conflict：跳过自有 conf、跳过空值与 `_`、大小写不敏感、
// 逐个 server_name 整词比较。
func ConfConflicts(confDir, ownConfName string) map[string]string {
	out := make(map[string]string)
	entries, err := os.ReadDir(confDir)
	if err != nil {
		return out
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") || e.Name() == ownConfName {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names) // ReadDir 已排序，显式再排一次保证与文件名顺序一致
	for _, name := range names {
		full := path.Join(confDir, name)
		raw, err := os.ReadFile(filepath.FromSlash(full))
		if err != nil {
			continue
		}
		for _, d := range serverNames(string(raw)) {
			if _, seen := out[d]; !seen {
				out[d] = full
			}
		}
	}
	return out
}

// serverNames 解析一份 conf 内容里声明的所有 server_name（小写、去 `_` 与空值）。
func serverNames(conf string) []string {
	var out []string
	for _, line := range strings.Split(conf, "\n") {
		if !strings.Contains(line, "server_name") {
			continue
		}
		m := serverNameLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for _, tok := range strings.FieldsFunc(m[1], func(r rune) bool {
			return r == ' ' || r == '\t' || r == ','
		}) {
			tok = strings.ToLower(strings.TrimSuffix(tok, ";"))
			if tok == "" || tok == "_" {
				continue
			}
			out = append(out, tok)
		}
	}
	return out
}
