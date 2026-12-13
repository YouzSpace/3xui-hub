module controlhub/agent

go 1.26.12

require (
	github.com/go-acme/lego/v4 v4.35.2
	github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4 // 与 server 同版本：固定 v1.5.3 之后的不可变 commit
	golang.org/x/sys v0.50.0
)

require (
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/go-jose/go-jose/v4 v4.1.6 // indirect
	github.com/miekg/dns v1.1.72 // indirect
	golang.org/x/crypto v0.60.0 // indirect
	golang.org/x/mod v0.42.0 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/tools v0.52.0 // indirect
)
