package admin

// 手动发信（原「批量发信」的单发入口）：支持任意外部邮箱，不要求先注册成站内用户。

import (
	"context"
	"fmt"
	"strings"
)

// maxManualRecipients 限制一次手动发信最多几个收件人，挡住误贴整本通讯录把队列打爆。
const maxManualRecipients = 500

// splitManualRecipients 把收件人输入拆成去重后的有序列表。
//
// 逗号（中英文）、分号、空白、换行都当分隔符；同一收件人不区分大小写只保留一个。
// 纯空白 / 没有内容是空列表（由调用方报错）。
func splitManualRecipients(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', '，', ';', '；', '\n', '\r', '\t', ' ':
			return true
		}
		return false
	})
	seen := make(map[string]struct{}, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		key := strings.ToLower(f)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, f)
	}
	return out
}

// manualTokenIsID 判断收件人片段是不是「用户 ID」（纯十进制数字）。
func manualTokenIsID(s string) bool {
	if s == "" {
		return false
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

// resolveManualRecipients 解析手动发信收件人。
//
// 规则（与原来的 single 分支兼容并扩到外部邮箱）：
//   - 纯数字 → 站内用户 ID（必须存在）；
//   - 含 @ 的地址 → 先按站内用户邮箱匹配（命中就用该用户，变量能渲染套餐/订阅信息）；
//     没命中且邮箱格式合法 → 直接按这个外部邮箱发（用户字段按空处理，不影响发送）；
//   - 其它 → 报错。
//
// 多个收件人按解析后的邮箱去重（同一用户用 ID 和邮箱各写一遍只发一封）。
func (d *MailDomain) resolveManualRecipients(ctx context.Context, raw string) ([]MailUser, error) {
	tokens := splitManualRecipients(raw)
	if len(tokens) == 0 {
		return nil, errNoMailRecipient
	}
	if len(tokens) > maxManualRecipients {
		return nil, fmt.Errorf("一次最多发 %d 个收件人（当前 %d 个）", maxManualRecipients, len(tokens))
	}

	out := make([]MailUser, 0, len(tokens))
	seenEmail := make(map[string]struct{}, len(tokens))
	for _, tok := range tokens {
		var u *MailUser
		var err error
		if manualTokenIsID(tok) {
			u, err = d.store.MailUserByLogin(ctx, tok)
			if err != nil {
				return nil, fmt.Errorf("查找用户 ID %s 失败: %w", tok, err)
			}
			if u == nil {
				return nil, fmt.Errorf("找不到用户 ID %s", tok)
			}
		} else if strings.Contains(tok, "@") {
			if !emailValid(tok) {
				return nil, fmt.Errorf("邮箱格式不正确：%s", tok)
			}
			u, err = d.store.MailUserByLogin(ctx, tok)
			if err != nil {
				return nil, fmt.Errorf("查找用户 %s 失败: %w", tok, err)
			}
			if u == nil {
				u = &MailUser{Email: tok}
			}
		} else {
			return nil, fmt.Errorf("收件人应为邮箱地址或用户 ID：%s", tok)
		}
		key := strings.ToLower(strings.TrimSpace(u.Email))
		if _, dup := seenEmail[key]; dup {
			continue
		}
		seenEmail[key] = struct{}{}
		out = append(out, *u)
	}
	return out, nil
}
