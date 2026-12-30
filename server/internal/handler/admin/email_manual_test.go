package admin

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

type manualRecipientStore struct {
	MailStore
	usersByQuery map[string]*MailUser
}

func (s *manualRecipientStore) MailUserByLogin(_ context.Context, q string) (*MailUser, error) {
	u := s.usersByQuery[q]
	if u == nil {
		return nil, nil
	}
	copied := *u
	return &copied, nil
}

func TestSplitManualRecipients(t *testing.T) {
	got := splitManualRecipients(" a@x.com,b@y.com；c@z.com\n a@x.com \t 12 ")
	want := []string{"a@x.com", "b@y.com", "c@z.com", "12"}
	if len(got) != len(want) {
		t.Fatalf("split = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 个 = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestResolveManualRecipientsAllowsUnregisteredEmail(t *testing.T) {
	st := &manualRecipientStore{usersByQuery: map[string]*MailUser{
		"12":                 {ID: 12, Email: "member@example.com", Token: "tok"},
		"member@example.com": {ID: 12, Email: "member@example.com", Token: "tok"},
	}}
	d := &MailDomain{store: st}

	got, err := d.resolveManualRecipients(context.Background(), "12, MEMBER@example.com, new@external.test; NEW@external.test")
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	// 12 与 member@example.com 是同一用户（只留一个），NEW@external.test 大小写去重
	if len(got) != 2 {
		t.Fatalf("应解析出 2 个收件人，实际 %d: %+v", len(got), got)
	}
	if got[0].ID != 12 || got[0].Email != "member@example.com" {
		t.Fatalf("第 1 个应为站内用户，实际 %+v", got[0])
	}
	if got[1].ID != 0 || got[1].Email != "new@external.test" {
		t.Fatalf("未注册邮箱应得到无 ID 的 MailUser，实际 %+v", got[1])
	}
}

func TestResolveManualRecipientsRejectsBadInput(t *testing.T) {
	st := &manualRecipientStore{usersByQuery: map[string]*MailUser{}}
	d := &MailDomain{store: st}

	cases := []string{
		"not-an-email",
		"not email@example.com", // 含有空格会被拆成两个 token，前面 not 非法
		"999",                   // 找不到的用户 ID
		"bad@@example.com",
	}
	for _, in := range cases {
		if _, err := d.resolveManualRecipients(context.Background(), in); err == nil {
			t.Errorf("输入 %q 应该报错", in)
		}
	}
}

func TestResolveManualRecipientsTooMany(t *testing.T) {
	st := &manualRecipientStore{usersByQuery: map[string]*MailUser{}}
	d := &MailDomain{store: st}
	var parts []string
	for i := 0; i < maxManualRecipients+1; i++ {
		parts = append(parts, fmt.Sprintf("u%d@example.com", i))
	}
	if _, err := d.resolveManualRecipients(context.Background(), strings.Join(parts, ",")); err == nil {
		t.Fatalf("超过 %d 个收件人应该报错", maxManualRecipients)
	}
}
