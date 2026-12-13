package httpx

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"controlhub-server/internal/config"
	"controlhub-server/internal/crypto"
)

// App 持有跨 handler 共享的依赖（DB 连接池、配置、session）。
//
// 数据库是 database/sql 连接池，并发安全；handler 拿 *sql.DB 直接执行手写 SQL。
// 认证中间件（ApiAuth/AdminAuth/NodeAuth）在后续模块接入，本阶段不注册。
type App struct {
	DB      *sql.DB
	Cfg     *config.Config
	session *SessionStore
}

// NewApp 组装共享依赖。db 可为 nil（仅做无库路由的单测/健康检查）。
func NewApp(db *sql.DB, cfg *config.Config) *App {
	return &App{DB: db, Cfg: cfg, session: NewSessionStore()}
}

// Session 返回 session store（供登录 handler 写入、中间件读取）。
func (a *App) Session() *SessionStore { return a.session }

// DecryptNodeSecret 解密 nodes.driver_config JSON 里的 node_secret 字段
// （driver_config 整体是 JSON 文本，node_secret 是 Crypt::encryptString 的密文）。
// 返回空串表示该节点没有密钥或密文无法解密。
func (a *App) DecryptNodeSecret(driverConfig sql.NullString) string {
	if !driverConfig.Valid || driverConfig.String == "" {
		return ""
	}
	var cfg struct {
		NodeSecret string `json:"node_secret"`
	}
	if err := json.Unmarshal([]byte(driverConfig.String), &cfg); err != nil || cfg.NodeSecret == "" {
		return ""
	}
	plain, err := crypto.DecryptString(cfg.NodeSecret, a.Cfg.AppKey)
	if err != nil {
		return ""
	}
	return plain
}

// SessionEntry 是一个管理端会话的完整状态（安全审计 6.5）。
//
// 为什么要 IP/UA：升级前 session 只存 adminID，服务端不知道「谁在哪台设备登录」。
// token 一旦被偷（XSS、日志泄露、共享电脑），攻击者可从任意 IP/设备无痕复用 ——
// 报告实测：一个从未在该 IP 登录过的来源持有效会话访问后台 246 次，只能靠 UA 与
// Referer 人工排除成站主本人，服务端全程没有任何告警。
type SessionEntry struct {
	AdminID   uint64
	IP        string    // 首次登录 IP：只记不改，IP 变化只写日志（手机漫游很常见）
	UA        string    // 首次登录 User-Agent：完全变化 = 换了客户端，强制重新登录
	CreatedAt time.Time // 签发时间（会话硬过期判断用）
	LastSeen  time.Time // 最后活跃时间
}

// SessionStore 内存 session（sessionID → SessionEntry）。
// 并存期不读 Laravel 的 sessions 表（PHP 序列化格式不同），切 Go 后 admin 重新登录一次即可。
type SessionStore struct {
	mu sync.Mutex
	m  map[string]SessionEntry
}

// NewSessionStore 创建空的 session 表。
func NewSessionStore() *SessionStore {
	return &SessionStore{m: make(map[string]SessionEntry)}
}

// Set 写入 session。
func (s *SessionStore) Set(id string, e SessionEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[id] = e
}

// Get 读取 session。
func (s *SessionStore) Get(id string) (SessionEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[id]
	return v, ok
}

// Touch 更新最后活跃时间（其它字段保持不变）。
func (s *SessionStore) Touch(id string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.m[id]; ok {
		e.LastSeen = now
		s.m[id] = e
	}
}

// Del 删除 session。
func (s *SessionStore) Del(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
}

// DeleteByAdmin 删除某个管理员的会话，exceptID 非空时保留该条（当前会话）。
// 返回实际删除的条数，用于「退出所有设备」回执。
func (s *SessionStore) DeleteByAdmin(adminID uint64, exceptID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, e := range s.m {
		if e.AdminID != adminID || id == exceptID {
			continue
		}
		delete(s.m, id)
		n++
	}
	return n
}

// RevokeAdminSessions 删除某个管理员的会话（exceptID 为空 = 全部踢下线）。
func (a *App) RevokeAdminSessions(adminID uint64, exceptID string) int {
	if a == nil || a.session == nil {
		return 0
	}
	return a.session.DeleteByAdmin(adminID, exceptID)
}

// Len 返回当前会话数（诊断/活跃会话展示用）。
func (s *SessionStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}

// NewSessionID 生成 32 字节随机 session id（hex）。
func NewSessionID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败意味着系统熵源异常，此时拒绝发 session 比发可预测 id 安全。
		panic("httpx: 生成 session id 失败: " + err.Error())
	}
	return hex.EncodeToString(b)
}
