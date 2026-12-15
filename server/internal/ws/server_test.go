package ws

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"controlhub-server/internal/nodeapi"

	"github.com/gorilla/websocket"
)

// fakeBackend 是最小 Backend 实现：握手鉴权必过、其余调用返回零值。
type fakeBackend struct{}

func (fakeBackend) Authenticate(context.Context, string, []byte) (nodeapi.Node, error) {
	return nodeapi.Node{ID: 1, Name: "n1"}, nil
}
func (fakeBackend) NodeByID(context.Context, int64) (nodeapi.Node, error) {
	return nodeapi.Node{ID: 1}, nil
}
func (fakeBackend) MergeDriverConfig(context.Context, int64, nodeapi.Object) error { return nil }
func (fakeBackend) MergeDriverConfigAndMarkOnline(context.Context, int64, nodeapi.Object) error {
	return nil
}
func (fakeBackend) ClaimPending(context.Context, int64, int) ([]nodeapi.Command, error) {
	return nil, nil
}
func (fakeBackend) ReclaimStale(context.Context, int64) (int64, error) { return 0, nil }
func (fakeBackend) ApplyAcks(context.Context, int64, []nodeapi.AckResult) (int, error) {
	return 0, nil
}
func (fakeBackend) SyncNodeFromPush(context.Context, nodeapi.Node, []nodeapi.PushStats) (nodeapi.SyncResult, error) {
	return nodeapi.SyncResult{}, nil
}
func (fakeBackend) PullInterval(context.Context) int { return 30 }

// TestReadLoopDropsHalfOpenConnection 钉住半开连接的退出路径：
// 节点连上后不再发任何消息，readLoop 的读超时必须到期返回，连接随后被移出 registry
// 并执行 onClose（修复前 ReadMessage 永久阻塞，goroutine 与条目一起泄漏）。
//
// 变异靶子：去掉 readLoop 里的 SetReadDeadline，本用例在等待窗口内会超时变红。
func TestReadLoopDropsHalfOpenConnection(t *testing.T) {
	if connReadWait <= 2*time.Duration(PING_INTERVAL)*time.Second {
		t.Fatalf("读超时 %v 必须大于两个心跳周期（%v），否则活跃连接会被误断",
			connReadWait, 2*time.Duration(PING_INTERVAL)*time.Second)
	}

	s := NewServer(Options{Backend: fakeBackend{}, Logf: func(string, ...any) {}})
	s.readWait = 100 * time.Millisecond
	ts := httptest.NewServer(http.HandlerFunc(s.ServeHTTP))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/node-ws"
	hdr := http.Header{}
	hdr.Set("X-Node-Secret", "secret")
	client, resp, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial failed: %v (resp=%v)", err, resp)
	}
	defer client.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if s.Registry().Count() == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := s.Registry().Count(); got != 1 {
		t.Fatalf("连接应先注册进 registry，实际 count=%d", got)
	}

	// 客户端保持连接但不发任何消息（半开）：超时后服务端必须主动断开并清理。
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s.Registry().Count() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := s.Registry().Count(); got != 0 {
		t.Fatalf("读超时后半开连接必须被断开并移出 registry，实际 count=%d（readLoop 卡住未返回）", got)
	}
}
