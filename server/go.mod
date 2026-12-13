module controlhub-server

go 1.26.12

require (
	github.com/gin-gonic/gin v1.12.0
	github.com/go-acme/lego/v4 v4.35.2
	github.com/go-sql-driver/mysql v1.8.1
	github.com/goccy/go-yaml v1.19.2
	github.com/joho/godotenv v1.5.1
	github.com/redis/go-redis/v9 v9.11.0
)

// 迁移后续阶段（P2+）直接使用的依赖，先按其版本固定下来：
// gorilla/websocket = 节点端 WS 通道，robfig/cron = 定时任务，x/crypto = bcrypt 密码校验。
// 本阶段尚无 import，跑 go mod tidy 会被裁掉，届时随对应模块一起接入。
require (
	github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4 // 固定 v1.5.3 之后的不可变 commit：上游尚无更新正式 tag，降级会回退修复；由 go.sum/sumdb + govulncheck 门禁覆盖
	github.com/robfig/cron/v3 v3.0.1
	golang.org/x/crypto v0.60.0
)

require (
	filippo.io/edwards25519 v1.1.1 // indirect
	github.com/altcha-org/altcha-lib-go/v2 v2.5.0 // indirect
	github.com/bytedance/gopkg v0.1.3 // indirect
	github.com/bytedance/sonic v1.15.0 // indirect
	github.com/bytedance/sonic/loader v0.5.0 // indirect
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/cloudwego/base64x v0.1.6 // indirect
	github.com/dgryski/go-rendezvous v0.0.0-20200823014737-9f7001d12a5f // indirect
	github.com/gabriel-vasile/mimetype v1.4.13 // indirect
	github.com/gin-contrib/sse v1.1.0 // indirect
	github.com/go-jose/go-jose/v4 v4.1.6 // indirect
	github.com/go-playground/locales v0.14.1 // indirect
	github.com/go-playground/universal-translator v0.18.1 // indirect
	github.com/go-playground/validator/v10 v10.30.1 // indirect
	github.com/goccy/go-json v0.10.5 // indirect
	// gin/sonic 传递依赖；伪版本随上游升级收敛，勿单独降级。
	github.com/json-iterator/go v1.1.13-0.20220915233716-71ac16282d12 // indirect
	github.com/klauspost/cpuid/v2 v2.3.0 // indirect
	github.com/leodido/go-urn v1.4.0 // indirect
	github.com/mattn/go-isatty v0.0.21 // indirect
	github.com/miekg/dns v1.1.72 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	// gin/sonic 传递依赖；伪版本随上游升级收敛，勿单独降级。
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/pelletier/go-toml/v2 v2.2.4 // indirect
	github.com/quic-go/qpack v0.6.0 // indirect
	github.com/quic-go/quic-go v0.66.0 // indirect
	github.com/twitchyliquid64/golang-asm v0.15.1 // indirect
	github.com/ugorji/go/codec v1.3.1 // indirect
	go.mongodb.org/mongo-driver/v2 v2.5.0 // indirect
	golang.org/x/arch v0.22.0 // indirect
	golang.org/x/mod v0.42.0 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/tools v0.52.0 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
)
