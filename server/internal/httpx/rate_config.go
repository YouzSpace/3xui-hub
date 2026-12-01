package httpx

// rate_config.go 是进程内「限流配置版本号」。
//
// 背景（安全改造 2026-12，契约 1.5）：限流参数存 site_configs，管理端 PUT
// /admin-api/rate-limits 保存后必须**立即生效**，但管理端登录 guard（admin 包）
// 与全局限流（本包）都带 60 秒内存缓存 —— 直接等缓存过期会让管理员以为没保存上。
//
// 做法：这里维护一个进程内单调递增的版本号，保存后 Bump 一下；两个组件每次用缓存前
// 比对版本号，发现变了就重新查库。不依赖 cache 表/Redis，单进程语义简单可靠
// （多实例部署本就要求「改完重启或等 60 秒」，与原设计一致）。

import "sync/atomic"

// rateConfigVersion 是当前配置版本号（0 = 从未保存过）。
var rateConfigVersion uint64

// BumpRateConfigVersion 推进版本号，使 admin guard / 全局限流的下一次判定重读配置。
func BumpRateConfigVersion() {
	atomic.AddUint64(&rateConfigVersion, 1)
}

// RateConfigVersion 返回当前版本号。
func RateConfigVersion() uint64 {
	return atomic.LoadUint64(&rateConfigVersion)
}
