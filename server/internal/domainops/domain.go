package domainops

import "regexp"

// domainRe 与旧助手 DOMAIN_RE 同源：标签 1–63 字符，字母/数字/连字符，
// 不以连字符开头或结尾；总长另由 ValidDomain 判 1–253。
// 与 handler/admin 的 domainHostRe 一致；本包独立一份，避免跨包依赖。
var domainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// ValidDomain 判断域名是否可安全写入 nginx 配置。
//
// 只接受小写字母、数字、连字符和点，天然排除空白 / `;` / `{` / 换行等注入字符。
func ValidDomain(domain string) bool {
	n := len(domain)
	if n == 0 || n > 253 {
		return false
	}
	return domainRe.MatchString(domain)
}
