package httpx

import (
	"testing"
	"time"
)

// 难度回归：挑战的 keyPrefix 必须是 16 bit（4 个 hex 字符）。
//
// 背景：altcha-lib-go/v2 在没传 KeyPrefix 时用常量 "00"（8 bit = 256 次尝试），
// 脚本平均 1 秒就能解出，人机验证等于没有。这个测试锁住「位数不再回退到 8 bit」。
func TestALTCHAChallengePrefixIs16Bit(t *testing.T) {
	for i := 0; i < 5; i++ {
		ch, err := NewALTCHAChallenge("test-key", ALTCHADefaultCost, time.Minute)
		if err != nil {
			t.Fatalf("生成挑战失败: %v", err)
		}
		params, ok := ch["parameters"].(map[string]any)
		if !ok {
			t.Fatalf("挑战缺少 parameters")
		}
		prefix, _ := params["keyPrefix"].(string)
		if len(prefix) != ALTCHAKeyPrefixBytes*2 {
			t.Fatalf("keyPrefix=%q 长度 %d，期望 %d（16 bit）", prefix, len(prefix), ALTCHAKeyPrefixBytes*2)
		}
		if prefix == "00" {
			t.Fatalf("keyPrefix 回退到默认 \"00\"（8 bit），难度未生效")
		}
	}
}

// 随机性回归：连续两次挑战的前缀不应该相同（固定前缀可被离线预计算）。
func TestALTCHAChallengePrefixIsRandom(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 8; i++ {
		ch, err := NewALTCHAChallenge("test-key", ALTCHADefaultCost, time.Minute)
		if err != nil {
			t.Fatalf("生成挑战失败: %v", err)
		}
		params := ch["parameters"].(map[string]any)
		prefix := params["keyPrefix"].(string)
		if seen[prefix] {
			t.Fatalf("前缀 %q 重复出现，随机性不足", prefix)
		}
		seen[prefix] = true
	}
}
