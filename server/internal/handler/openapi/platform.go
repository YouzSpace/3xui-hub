package openapi

// 对外 API 的平台注册表。
//
// 设计目标：加一个对接平台只改两处 ——
//   1. 新建一个文件实现 Platform 接口
//   2. 在 init() 里调 Register
// 路由、后台卡片、接口文档都从这个注册表长出来，别处不需要动。
//
// 现有平台：
//   open    通用 OpenAPI（Bearer Token + {code,data} 响应）
//   dujiao  独角兽（Dujiao-Next）上游协议（HMAC 签名 + 裸 JSON 响应）

import (
	"github.com/gin-gonic/gin"
)

// Endpoint 描述一个对外端点，后台「接口文档」页直接渲染它。
type Endpoint struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Summary string `json:"summary"`
	// Request 请求体示例（JSON 字符串，可为空）
	Request string `json:"request,omitempty"`
	// Response 响应示例
	Response string `json:"response,omitempty"`
	// Note 需要注意的坑（比如签名只签 path 不带 query）
	Note string `json:"note,omitempty"`
}

// Platform 是一个对接平台的协议实现。
type Platform interface {
	// Key 平台标识，落库用（api_clients.platform）
	Key() string
	// Label 后台展示名
	Label() string
	// Description 后台卡片上的一行说明
	Description() string
	// RegisterRoutes 把该平台的端点挂到路由组上。
	// svc 提供业务能力，平台的差别只在「怎么认证」和「响应什么形状」。
	RegisterRoutes(r gin.IRouter, svc *Service)
	// Docs 接口文档
	Docs() []Endpoint
}

var platforms = map[string]Platform{}
var platformOrder []string

// Register 由各平台文件在 init() 里调用。
func Register(p Platform) {
	if p == nil {
		panic("openapi: Register 传入 nil")
	}
	key := p.Key()
	if key == "" {
		panic("openapi: Platform.Key() 不能为空")
	}
	if _, dup := platforms[key]; dup {
		panic("openapi: 平台重复注册: " + key)
	}
	platforms[key] = p
	platformOrder = append(platformOrder, key)
}

// LookupPlatform 按标识取平台实现。
func LookupPlatform(key string) (Platform, bool) {
	p, ok := platforms[key]
	return p, ok
}

// AllPlatforms 按注册顺序返回，后台卡片和文档页据此渲染。
func AllPlatforms() []Platform {
	out := make([]Platform, 0, len(platformOrder))
	for _, k := range platformOrder {
		out = append(out, platforms[k])
	}
	return out
}

// PlatformExists 判断标识是否合法（保存对接方前校验）。
func PlatformExists(key string) bool {
	_, ok := platforms[key]
	return ok
}
