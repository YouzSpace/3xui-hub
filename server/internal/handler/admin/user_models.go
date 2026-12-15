package admin

// 管理端用户域（P8a）的类型定义。
//
// 逐条对齐 backend/app/Http/Controllers/Admin/UserController.php 与
// backend/app/Services/UserAdminService.php；字段名与响应形态见
// contracts/api-contract.md §1 §3、contracts/data-contract.md §3。

import (
	"context"
	"errors"
	"time"
)

// UserRow 是用户域读取的一行（plan 信息来自 LEFT JOIN plans）。
//
// token/uuid 只在详情（full=true）时输出 —— 与 PHP 的 present($u, $full) 一致。
type UserRow struct {
	ID                  uint64
	Email               *string
	Token               string
	UUID                string
	Protocol            string
	PlanID              *uint64
	PlanType            *string
	PlanName            *string
	PlanMonths          *int64
	TrafficLimit        int64
	TrafficUsed         int64
	MonthlyTrafficUsed  int64
	MonthlyTrafficLimit int64
	NextTrafficResetAt  *time.Time
	ExpiredAt           *time.Time
	Enabled             bool
	CreatedAt           *time.Time
	// DispatchAll 是「全节点下发」**调试开关**（users.dispatch_all）：1=无视组级均衡与
	// 严格勾选、所有启用节点都下发。仅供后台临时测试/排障，默认 0；不是产品功能。
	DispatchAll bool
	// Balance 是用户账户余额（分）。管理端余额页按它排序；
	// 用户列表接口默认不输出该字段（保持原契约），仅 balance_order 生效时回传。
	Balance int64

	// NodeIDs / NodeNames 是用户绑定的节点（#地区功能-26）。
	//
	// 只由 /users 列表与 /users/:id 详情填充（一次 IN 查询批量取，不做 N+1）；
	// 其余写响应（改密/重置流量/续费等）不携带绑定信息，两列留空 —— 与
	// NodeIDs / NodeNames 口径：前端拿到 null 字段时显示「—」。
	NodeIDs   []int64
	NodeNames []string
}

// UserNodeRef 是一条「用户 → 节点」绑定（带节点名，列表与改绑弹窗用）。
type UserNodeRef struct {
	NodeID int64
	Name   string
}

// NodeOption 是节点下拉候选（用户列表的「绑定节点」筛选 + 改绑弹窗共用）。
type NodeOption struct {
	ID         uint64
	Name       string
	RegionName *string // 节点未归属地区时为 nil（前端显示「未归属」）
}

// ErrNodeNotFound 表示改绑的目标节点不存在（接口映射成 422，不是 500）。
var ErrNodeNotFound = errors.New("admin: 节点不存在")

// ClientEmail 对齐 User::clientEmail()：3x-ui client 主键。
func (u *UserRow) ClientEmail() string { return "ch_user_" + itoaUint(u.ID) }

// IsPeriodPlan / IsTotalPlan 对齐 User::isPeriodPlan() / isTotalPlan()（无套餐 → false）。
func (u *UserRow) IsPeriodPlan() bool { return u.PlanType != nil && *u.PlanType == "period" }
func (u *UserRow) IsTotalPlan() bool  { return u.PlanType != nil && *u.PlanType == "total" }

// UserPlan 是套餐换算（applyPlan / create）需要的列。
type UserPlan struct {
	ID             uint64
	Name           string
	Type           string
	Months         *int64
	MonthlyTraffic *int64
	PeriodTraffic  *int64
	TotalTraffic   *int64
	// Deleted = 该套餐已被管理员软删除（不能再分配给新用户，但已购用户仍可继续用）。
	Deleted bool
}

// UserCreateInput 是建号落库的完整字段（PHP UserAdminService::create 的产物）。
type UserCreateInput struct {
	Email               *string
	Token               string
	UUID                string
	Protocol            string
	PlanID              *uint64
	TrafficLimit        int64
	MonthlyTrafficLimit int64
	NextTrafficResetAt  *time.Time
	ExpiredAt           *time.Time
	Enabled             bool
	// DispatchAll = 全节点下发调试开关（users.dispatch_all），建号时可直接打开（测试用）。
	DispatchAll bool
	Now         time.Time
}

// UserPatch 是 users 表的部分更新（Set 标志区分「未传」与「显式 null」）。
//
// PHP 侧 update() 用 isset / array_key_exists 区分这两种情况，Go 用显式标志复刻，
// 避免把「没传」误当成「清空」。
type UserPatch struct {
	Email               *string
	EmailSet            bool
	Protocol            *string
	ProtocolSet         bool
	PlanID              *uint64
	PlanIDSet           bool
	TrafficLimit        *int64
	TrafficLimitSet     bool
	TrafficUsed         *int64
	TrafficUsedSet      bool
	MonthlyTrafficUsed  *int64
	MonthlyUsedSet      bool
	MonthlyTrafficLimit *int64
	MonthlyLimitSet     bool
	NextTrafficResetAt  *time.Time
	NextResetSet        bool
	ExpiredAt           *time.Time
	ExpiredAtSet        bool
	Enabled             *bool
	EnabledSet          bool
	// DispatchAll = 全节点下发调试开关（users.dispatch_all）的部分更新。
	DispatchAll    *bool
	DispatchAllSet bool
	Password       *string
	PasswordSet    bool
	// Token / UUID 只服务于「重置订阅」：一次性换掉订阅链接与节点凭据。
	//
	// 为什么不并进普通编辑：普通编辑改 token/uuid 会把用户手里的订阅链接和
	// 已导入客户端的配置无端作废，必须由明确的「重置」动作触发。
	Token    *string
	TokenSet bool
	UUID     *string
	UUIDSet  bool
	Now      time.Time
}

// AdminUserStore 是用户域对数据库的全部依赖（SQL 实现见 user_sqlstore.go）。
//
// 刻意不与 P8d 的 Store 合并：各域在自己文件里声明窄接口，互不牵连，
// 测试也能只实现自己用到的部分。
type AdminUserStore interface {
	// UserPage 分页查用户；search 走全表模糊/精确匹配。
	// cursor > 0 走主键游标；nodeID > 0 时只返回「绑定了该节点」的用户（0 = 不筛选）；
	// balanceOrder ∈ "asc"/"desc" 时按 users.balance 排序（空 = 默认 id 倒序，与升级前一致）。
	UserPage(ctx context.Context, search string, page, perPage, cursor, nodeID int64, now time.Time, balanceOrder string) ([]UserRow, int64, error)
	UserByID(ctx context.Context, id uint64) (*UserRow, error)
	// UserNodesBindings 批量取「用户 → 绑定节点」，一次 IN 查询（列表 50 行不能 N+1）。
	UserNodesBindings(ctx context.Context, userIDs []uint64) (map[uint64][]UserNodeRef, error)
	// NodeOptions 全部节点（含地区名），给筛选下拉与改绑弹窗用。
	NodeOptions(ctx context.Context) ([]NodeOption, error)
	// MoveUserNode 单用户改绑：事务内 DELETE（fromNodeID>0 时）+ INSERT IGNORE
	// + users.updated_at（节点侧靠它判断配置变了）+ user_node_migrations(reason=manual)。
	// 目标节点不存在返回 ErrNodeNotFound。
	MoveUserNode(ctx context.Context, userID uint64, fromNodeID, toNodeID int64, operator *string) error
	UserExists(ctx context.Context, id uint64) (bool, error)
	UserPlanByID(ctx context.Context, id uint64) (*UserPlan, error)
	PlanExists(ctx context.Context, id uint64) (bool, error)
	CreateUser(ctx context.Context, in UserCreateInput) (*UserRow, error)
	UpdateUser(ctx context.Context, id uint64, patch UserPatch) error
	DeleteUser(ctx context.Context, id uint64) error
	DeleteAccessTokens(ctx context.Context, userID uint64) error
}

// UserPanelOps 是用户域对节点侧（3x-ui / xray）的动作接缝。
//
// 为什么要接缝：PHP 的 UserAdminService 会直接调 NodeDriverFactory 遍历启用节点
// （provision / resetClientTraffic / toggleClient）。节点驱动属于 P5/P8b 的地盘，
// 这里只声明语义，真实实现由 cmd/server 组装时注入；未注入时用 NoopUserPanelOps，
// 数据库侧行为与 PHP 一致（PHP 对面板失败也只是 report()，不影响接口成功）。
type UserPanelOps interface {
	ProvisionUser(ctx context.Context, user *UserRow) error
	ResetClientTraffic(ctx context.Context, user *UserRow) error
	SetClientEnabled(ctx context.Context, user *UserRow, enable bool) error
	// SwitchProtocol 负责各节点 attach/detach；protocol 列由调用方在成功后落库
	// （与 P2 PanelSwitcher 的分工一致，避免网络调用进入事务）。
	SwitchProtocol(ctx context.Context, user *UserRow, newProtocol string) error
	DeleteUserClients(ctx context.Context, user *UserRow) error
	// RebuildUserCredentials 在凭据（uuid）换新后重建该用户在各节点的 client。
	//
	// 触发场景：管理员重置订阅（订阅链接泄露处置）。用户行里的 token/uuid 换新后，
	// 各节点上的旧凭据必须一并作废，否则旧订阅导入出去的客户端照样能连。
	//
	// 实现语义（用户定稿：**先删再加**，不做原地 update）：
	//   - 3x-ui：DeleteClient(email) 后按新 uuid AddClient 重新挂到各入站；
	//   - xray（裸内核）：投 rmu 再投 adu，agent 按新配置重建 client。
	// 单节点失败只记日志、不影响接口成功（与 PHP 对面板错误的口径一致）。
	RebuildUserCredentials(ctx context.Context, user *UserRow) error
}

// NoopUserPanelOps 是未接线时的默认实现：全部成功（PHP 对面板错误同样只记日志）。
type NoopUserPanelOps struct{}

// ProvisionUser 见 UserPanelOps。
func (NoopUserPanelOps) ProvisionUser(context.Context, *UserRow) error { return nil }

// ResetClientTraffic 见 UserPanelOps。
func (NoopUserPanelOps) ResetClientTraffic(context.Context, *UserRow) error { return nil }

// SetClientEnabled 见 UserPanelOps。
func (NoopUserPanelOps) SetClientEnabled(context.Context, *UserRow, bool) error { return nil }

// SwitchProtocol 见 UserPanelOps。
func (NoopUserPanelOps) SwitchProtocol(context.Context, *UserRow, string) error { return nil }

// DeleteUserClients 见 UserPanelOps。
func (NoopUserPanelOps) DeleteUserClients(context.Context, *UserRow) error { return nil }

// RebuildUserCredentials 见 UserPanelOps。
func (NoopUserPanelOps) RebuildUserCredentials(context.Context, *UserRow) error { return nil }

// UserConfig 是用户域需要的站点配置。
type UserConfig struct {
	// BcryptRounds 对齐 BCRYPT_ROUNDS（Laravel Hash::make 默认 12）。
	BcryptRounds int

	// AppTimezone 对齐 config/app.php 的 timezone（默认 UTC）。
	AppTimezone string
	// BusinessTimezone 对齐 config/panel.php 的 business_timezone（默认 Asia/Shanghai）。
	// 空 → 回落 AppTimezone（与 PHP 的 `config('panel.business_timezone') ?: config('app.timezone')` 一致）。
	BusinessTimezone string
}

// UserNotifier 把用户侧的变更推给该用户的在线前端（可空）。
//
// 独立成小接口的原因同 UserPanelOps：admin 包不 import internal/handler/api，
// 真实实现是 api.UserHub，由 cmd/server 组装时注入。为空则跳过推送 ——
// 前端仍能靠轮询 /api/me 补到最新状态，只是慢一拍。
type UserNotifier interface {
	// NotifySubscriptionReset 通知该用户「订阅已重置」。
	NotifySubscriptionReset(ctx context.Context, userID uint64, token, subPath string) error
}

// UserDelivery 把「用户节点下发」派进后台任务队列。
//
// 为什么不在 handler 里同步做：线上一次下发要 3–5 秒（多节点多次往返），前端有超时、
// 支付平台回调也有自己的超时。改成「接口只改库 + 入队」，下发结果由异步任务页呈现。
type UserDelivery interface {
	// Dispatch 建一条下发任务并入队，立即返回（不等待节点）。
	Dispatch(ctx context.Context, userID uint64) error
}

// UserDeps 是 NewUserDomain 的依赖清单。
type UserDeps struct {
	// Store / Users 是同一个 AdminUserStore（Store 为兼容旧命名）。
	Store AdminUserStore
	Users AdminUserStore
	Ops   UserPanelOps
	// Delivery 把「换套餐后的节点下发」交给后台异步任务（可空：为空则退回同步下发）。
	// 接口在这里声明、由 cmd/server 注入，admin 包不 import internal/task。
	Delivery UserDelivery
	// AssignNodes 建号 / 换套餐后按地区给用户绑 1 台节点（默认组每人 1 台）。
	// 与支付链路的自动分配是同一个 scheduler 实现，由 cmd/server 注入（可空：跳过分配）。
	//
	// 为什么管理端也必须调它：默认组的「组内跟随」判据是 user_nodes；
	// 新用户没有任何绑定 → 整组可见 → 会被下发到组内全部节点。
	AssignNodes func(ctx context.Context, userID uint64) error
	// PruneNodes 换套餐后清理「新套餐不允许地区」的旧绑定（可空：跳过）。
	PruneNodes func(ctx context.Context, userID uint64) (int64, error)
	// PurgePlan 在旧套餐已软删除且无人引用时物理删除它（可空：跳过）。
	PurgePlan func(ctx context.Context, planID uint64) error
	// Notifier 是用户端下行通知（可空）。
	Notifier UserNotifier
	// Alerts 解锁邮件提醒防重标记（可空：为空则续费/重置后不再提醒）。
	Alerts  AlertRestorer
	Plans   PlanStore
	Orders  OrderStore
	Stats   StatsStore
	Traffic TrafficStore
	Config  UserConfig
	Now     func() time.Time
	Logger  loggerLike
}

// userDomainError 对齐 ProtocolSwitchService 抛出的 DomainException
// （handler 映射成 code=400 而不是 500）。
type userDomainError struct{ msg string }

func (e *userDomainError) Error() string { return e.msg }

// NewUserDomainError 构造 DomainException 等价错误（供 ops 实现使用）。
func NewUserDomainError(msg string) error { return &userDomainError{msg: msg} }

// loggerLike 是 *log.Logger 的最小面（与 UserDeps.Logger 同型，测试可塞假实现）。
type loggerLike interface {
	Printf(format string, v ...any)
}

// UserTrafficRow 是流量排行的一行（user-ranking / node-ranking / 单用户明细共用）。
//
// 缺数据 ≠ 0：库里查不到的用户/节点直接不出现；并集补出来的行把三列留 null。
type UserTrafficRow struct {
	NodeID     uint64
	UserID     uint64
	Name       string  // 节点名（node-ranking / 明细）
	EmailPtr   *string // user-ranking 的 users.email（nullable）
	PlanType   *string
	PlanName   *string
	PlanMonths *int64
	Weighted   int64
	Up         int64
	Down       int64

	// 仅 userNodeBreakdown：倍率与占比。
	Multiplier *float64
	Share      *float64

	// nodeRanking：用户腿缺数据时为 nil（不是 0），网卡口径同理。
	WeightedPtr *int64
	UpPtr       *int64
	DownPtr     *int64
	UserRaw     *int64
	NicUp       *int64
	NicDown     *int64
	NicTotal    *int64
}

// TrafficWindow 是 resolve() 的产物：表、桶列、起止与窗口键。
type TrafficWindow struct {
	Table  string
	Column string
	Start  string
	End    string
	Key    string
}

// TrafficStore 是流量排行对数据库的依赖（SQL 实现见 user_traffic_sqlstore.go）。
type TrafficStore interface {
	// ResolveWindow 把 window 参数解析成表/桶列/起止（非法值回退 24h）。
	ResolveWindow(window string, now time.Time) TrafficWindow
	// DataStart 取表里最早那个桶的业务日期（没数据 → nil）。
	DataStart(ctx context.Context, w TrafficWindow, now time.Time) (*string, error)
	UserRanking(ctx context.Context, w TrafficWindow, limit int64) ([]UserTrafficRow, error)
	// UserTotals 取该窗口内**全部用户**的合计（占比分母 + 顶部「用户口径 vs 服务器」对比条）。
	// 不受 limit 影响。
	UserTotals(ctx context.Context, w TrafficWindow) (UserTrafficTotals, error)
	NodeRanking(ctx context.Context, w TrafficWindow) ([]UserTrafficRow, error)
	UserNodeBreakdown(ctx context.Context, w TrafficWindow, userID uint64) ([]UserTrafficRow, error)
	// NodesByID 取节点名与 traffic_multiplier（含停用节点，倍率是配置属性）。
	NodesByID(ctx context.Context, ids []uint64) (map[uint64]NodeTrafficMeta, error)
	// DefaultNodeMultiplier 取 site_configs.default_node_multiplier（缺省 1.0）。
	DefaultNodeMultiplier(ctx context.Context) (float64, error)
	// NicSummary 取网卡口径（monitor_samples 差分合计）；无样本的节点不出现。
	NicSummary(ctx context.Context, w TrafficWindow) (map[uint64]NicTraffic, error)
}

// NodeTrafficMeta 是倍率换算需要的节点列。
type NodeTrafficMeta struct {
	Name              string
	TrafficMultiplier *float64
}

// NicTraffic 是网卡口径的 up/down/total（单位字节，窗口合计）。
type NicTraffic struct {
	Up    int64
	Down  int64
	Total int64
}

// UserTrafficTotals 是该窗口内全部用户的合计（三项都是字节）。
//
// Weighted 是**套餐口径**（已乘节点倍率，与 users.traffic_used 同源）＝真正从用户套餐里扣的量；
// Up/Down 是面板侧原始字节（未乘倍率）。顶部对比条用它和服务器网卡口径并排，好一眼看出
// 倍率是否合适（加权合计 ≈ 原始合计 × 平均倍率）、两个口径差得是否过大。
type UserTrafficTotals struct {
	Weighted int64
	Up       int64
	Down     int64
}

// MultiplierFor 对齐 TrafficSyncService::multiplierFor：节点值非 null 用节点值，
// 否则回落 site_configs.default_node_multiplier（空 → 1.0）。
//
// 不做进程内缓存（behavior-contract §1：queue worker 长驻，静态缓存会让改倍率后按旧值计费）。
func MultiplierFor(meta NodeTrafficMeta, defaultMultiplier float64) float64 {
	if meta.TrafficMultiplier != nil {
		return *meta.TrafficMultiplier
	}
	return defaultMultiplier
}
