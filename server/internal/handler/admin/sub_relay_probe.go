package admin

// 订阅分发前置机的在线探测（B2.2）。
//
// 面板不主动连前置机的管理口，只按「前置机地址:端口/api/sub/__probe」发一次带
// X-Relay-Key 的 GET：
//   - 前置机 nginx 把 /api/sub/ 反代到面板 1919；
//   - 1919 的订阅 Handler 对未知 token 返回 HTTP 200 + 正文 "[404] 用户不存在"；
//   - 因此「200 且正文含 [404]」= 整条链路（前置机 nginx → 面板 1919）是通的。
//
// 前置机自己的 404（路径没配对）是 nginx 的 HTML 错误页，不含 "[404]"，判 offline。
// 探测只写 sub_relays 的 status / config_version / last_check_at / last_error，不动别的。

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

const (
	// subRelayProbeInterval 是轮询间隔（设计文档 5.3：60s）。
	subRelayProbeInterval = 60 * time.Second
	// subRelayProbeInitialDelay 是进程启动后首轮探测的延迟：别和建表/监听器启动抢资源。
	subRelayProbeInitialDelay = 10 * time.Second
	// subRelayProbeTimeout 是单次探测的超时（设计文档 5.3：5s）。
	subRelayProbeTimeout = 5 * time.Second
	// subRelayProbeConcurrency 是单轮并发上限（设计文档 5.3：8）。
	subRelayProbeConcurrency = 8
	// subRelayProbeBodyLimit 是读取响应体的上限：判定只需要前几十字节，别被大响应拖住。
	subRelayProbeBodyLimit = 64 << 10
	// subRelayProbeMarker 是「链路通」的正文标记（1919 对未知 token 的固定正文）。
	subRelayProbeMarker = "[404]"
	// subRelayProbeMaxErrorLen 对齐 last_error varchar(255)。
	subRelayProbeMaxErrorLen = 255
)

// StartProbeLoop 启动 60 秒一轮的探测循环，直到 ctx 退出。
//
// 首轮延迟 10 秒；每轮内部并发上限 8；单台失败/panic 只影响那一台，绝不终止循环
// （一台坏机器不该让整个列表永远停在 unknown）。
func (d *SubRelayDomain) StartProbeLoop(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	initial := time.NewTimer(subRelayProbeInitialDelay)
	defer initial.Stop()
	select {
	case <-ctx.Done():
		return
	case <-initial.C:
	}

	d.probeAll(ctx)

	ticker := time.NewTicker(subRelayProbeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.probeAll(ctx)
		}
	}
}

// probeAll 探测当前全部前置机（并发上限 subRelayProbeConcurrency）。
func (d *SubRelayDomain) probeAll(ctx context.Context) {
	rows, err := d.store.List(ctx)
	if err != nil {
		d.logger.Printf("订阅分发探测：读取前置机列表失败: %v", err)
		return
	}
	if len(rows) == 0 {
		return
	}

	sem := make(chan struct{}, subRelayProbeConcurrency)
	var wg sync.WaitGroup
	for i := range rows {
		if ctx.Err() != nil {
			break
		}
		id := rows[i].ID
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			// 先装 panic 兜底、再释放信号量：单台 panic 不能带走整个循环。
			defer func() {
				if r := recover(); r != nil {
					d.logger.Printf("订阅分发探测 panic（id=%d）: %v", id, r)
				}
			}()
			defer func() { <-sem }()
			if _, err := d.ProbeOnce(ctx, id); err != nil {
				d.logger.Printf("订阅分发探测失败（id=%d）: %v", id, err)
			}
		}()
	}
	wg.Wait()
}

// ProbeOnce 立即探测一台前置机并落库，返回本次结果。
//
// 网络层的失败不是 error（会变成 Status=offline + Error 文案落库）；error 只表示
// 「查不到这台机器 / 写库失败」，供 HTTP 层返回 404/500。
func (d *SubRelayDomain) ProbeOnce(ctx context.Context, id int64) (SubRelayProbe, error) {
	row, err := d.store.Get(ctx, id)
	if err != nil {
		return SubRelayProbe{}, err
	}
	if row == nil {
		return SubRelayProbe{}, errSubRelayNotFound
	}
	return d.probeRow(ctx, row)
}

// probeRelay 处理 POST /sub-relays/:id/probe（立即探测一次，结果落库并回给前端）。
func (d *SubRelayDomain) probeRelay(c *gin.Context) {
	id, ok := parseUint(c.Param("id"))
	if !ok {
		d.fail(c, "前置机不存在", 404)
		return
	}
	probe, err := d.ProbeOnce(ctxOf(c), int64(id))
	if err != nil {
		if NoRows(err) || errors.Is(err, errSubRelayNotFound) {
			d.fail(c, "前置机不存在", 404)
			return
		}
		d.failServer(c, "探测前置机", err)
		return
	}
	d.success(c, jo(
		"status", probe.Status,
		"config_version", probe.ConfigVersion,
		"latency_ms", probe.LatencyMS,
		"error", probe.Error,
	))
}

// errSubRelayNotFound 用于 Store 返回 nil 行（SQL 实现用 sql.ErrNoRows，fake 可能返回 nil）。
var errSubRelayNotFound = errors.New("前置机不存在")

// probeRow 执行一次探测并写库。
func (d *SubRelayDomain) probeRow(ctx context.Context, row *SubRelay) (SubRelayProbe, error) {
	probe := SubRelayProbe{
		Status:        subRelayStatusOffline,
		ConfigVersion: row.ConfigVersion,
	}
	if subRelayHeartbeatFresh(row, d.clock()) {
		probe.Status = subRelayStatusOnline
		return probe, d.recordProbe(ctx, row.ID, probe)
	}
	started := time.Now()

	reqCtx, cancel := context.WithTimeout(ctx, subRelayProbeTimeout)
	defer cancel()

	target := subRelayProbeTarget(row)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		probe.LatencyMS = time.Since(started).Milliseconds()
		probe.Error = subRelayTruncateError(err.Error())
		return probe, d.recordProbe(ctx, row.ID, probe)
	}
	// 与 1919 的 keyGuard 同源：密钥为空时不加头（服务端会按 fail closed 拒绝）。
	if d.settings != nil {
		if key := d.settings.RelayKey(ctx); key != "" {
			req.Header.Set("X-Relay-Key", key)
		}
	}

	client, cleanup := d.subRelayProbeClient(row)
	defer cleanup()
	resp, err := client.Do(req)
	if err != nil {
		probe.LatencyMS = time.Since(started).Milliseconds()
		probe.Error = subRelayTruncateError(err.Error())
		return probe, d.recordProbe(ctx, row.ID, probe)
	}
	defer func() { _ = resp.Body.Close() }()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, subRelayProbeBodyLimit))
	probe.LatencyMS = time.Since(started).Milliseconds()

	configVersion := strings.TrimSpace(resp.Header.Get("X-Relay-Config"))
	switch {
	case resp.StatusCode == http.StatusOK && strings.Contains(string(body), subRelayProbeMarker):
		probe.Status = subRelayStatusOnline
		// 头里没有版本就记空（前端据此显示「无版本」），不继承旧值。
		probe.ConfigVersion = configVersion
		probe.Error = ""
	case resp.StatusCode != http.StatusOK:
		probe.Status = subRelayStatusOffline
		probe.Error = subRelayTruncateError(fmt.Sprintf("HTTP %d", resp.StatusCode))
	case readErr != nil:
		probe.Status = subRelayStatusOffline
		probe.Error = subRelayTruncateError("读取响应失败: " + readErr.Error())
	default:
		probe.Status = subRelayStatusOffline
		probe.Error = "响应缺少 [404] 标记"
	}

	return probe, d.recordProbe(ctx, row.ID, probe)
}

// subRelayProbeClient 为 selfsigned 行走独立 HTTPS transport：只跳过本次自签证书校验，
// 不修改共享 client，也不改变 acme 行走的默认证书校验。其它客户端配置（超时、重定向、
// Cookie Jar）通过浅拷贝保留。
func (d *SubRelayDomain) subRelayProbeClient(row *SubRelay) (*http.Client, func()) {
	base := d.httpClient
	if base == nil {
		base = &http.Client{}
	}
	if row == nil || subRelayEffectiveCertMode(row.CertMode) != subRelayCertModeSelfSigned {
		return base, func() {}
	}

	clone := *base
	var oneShot *http.Transport
	switch tr := base.Transport.(type) {
	case nil:
		if def, ok := http.DefaultTransport.(*http.Transport); ok {
			oneShot = def.Clone()
		} else {
			oneShot = &http.Transport{}
		}
	case *http.Transport:
		oneShot = tr.Clone()
	default:
		// 自定义 RoundTripper 无法通用注入 TLS 配置，保留其行为并仅隔离 Client 外壳。
		return &clone, func() {}
	}
	tlsCfg := &tls.Config{}
	if oneShot.TLSClientConfig != nil {
		tlsCfg = oneShot.TLSClientConfig.Clone()
	}
	tlsCfg.InsecureSkipVerify = true //nolint:gosec // 仅用于用户明确选择 selfsigned 的探测请求
	oneShot.TLSClientConfig = tlsCfg
	clone.Transport = oneShot
	return &clone, oneShot.CloseIdleConnections
}

// recordProbe 把结果写回 sub_relays（成功时 Error 为空 → last_error 置 NULL）。
func (d *SubRelayDomain) recordProbe(ctx context.Context, id int64, probe SubRelayProbe) error {
	if err := d.store.UpdateProbe(ctx, id, probe.Status, probe.ConfigVersion, probe.Error, d.clock()); err != nil {
		return fmt.Errorf("写入探测结果失败: %w", err)
	}
	return nil
}

// subRelayProbeTarget 拼探测地址：IP 用 http，域名用 https（域名场景前置机有证书）。
func subRelayProbeTarget(row *SubRelay) string {
	scheme := "https"
	if ip := net.ParseIP(row.Addr); ip != nil {
		scheme = "http"
	}
	host := net.JoinHostPort(row.Addr, strconv.Itoa(row.Port))
	return scheme + "://" + host + "/api/sub/__probe"
}

// subRelayTruncateError 按 255 字节截断错误文案（不切断 UTF-8）。
func subRelayTruncateError(s string) string {
	if len(s) <= subRelayProbeMaxErrorLen {
		return s
	}
	cut := subRelayProbeMaxErrorLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
