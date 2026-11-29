package admin

// 中转（对齐 FLYX 的三层模型）：线路 → 转发规则 → 入口端口。
//
// 为什么是三层：
//   - 线路（Tunnel）：一条可复用的加密通道，协议/引擎/流量倍率挂在这里；
//   - 转发规则（Forward）：一个落地目标，挂在线路上，多出口靠 strategy 轮询；
//   - 入口端口（ForwardPort）：一条规则在哪些节点上开哪些端口，多节点 = 多入口。
//
// 为什么不复用 nodes / regions：中转是「入口机 → 线路 → 落地地址」的网络转发
// 关系，和「用户属于哪个地区」的分发概念无关，混在一起会让两边的语义都变脏。

import (
	"context"
	"time"
)

// RelayTunnel 是一条中转线路。
type RelayTunnel struct {
	ID              uint64    `json:"id"`
	Name            string    `json:"name"`
	Protocol        string    `json:"protocol"`       // tls / ws / mtls
	Engine          string    `json:"engine"`         // "" = agent 内置转发器；realm = realm 二进制
	IPPreference    string    `json:"ip_preference"`  // "" = 跟随节点；v4 / v6 = 强制
	ProbeTargetHost string    `json:"probe_target_host"`
	ProbeTargetPort int       `json:"probe_target_port"`
	TrafficRatio    float64   `json:"traffic_ratio"`
	InFlow          int64     `json:"in_flow"`
	OutFlow         int64     `json:"out_flow"`
	Status          int       `json:"status"` // 1 = 启用；0 = 停用
	Sort            int       `json:"sort"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// RelayForward 是一条转发规则（一个落地目标）。
type RelayForward struct {
	ID                   uint64    `json:"id"`
	TunnelID             uint64    `json:"tunnel_id"`
	Name                 string    `json:"name"`
	RemoteAddr           string    `json:"remote_addr"` // host:port
	Strategy             string    `json:"strategy"`    // fifo / round
	InFlow               int64     `json:"in_flow"`
	OutFlow              int64     `json:"out_flow"`
	SpeedID              *uint64   `json:"speed_id"`
	IPSpeedID            *uint64   `json:"ip_speed_id"`
	MaxConn              int       `json:"max_conn"`    // 0 = 不限
	IPMaxConn            int       `json:"ip_max_conn"` // 0 = 不限
	ProxyProtocol        int       `json:"proxy_protocol"`
	ProxyProtocolReceive int       `json:"proxy_protocol_receive"`
	ProxyProtocolSend    int       `json:"proxy_protocol_send"`
	Status               int       `json:"status"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// RelayForwardPort 是一条规则在某台入口节点上监听的端口。
type RelayForwardPort struct {
	ID        uint64 `json:"id"`
	ForwardID uint64 `json:"forward_id"`
	NodeID    uint64 `json:"node_id"`
	Port      int    `json:"port"`
	InIP      string `json:"in_ip"` // 空 = 监听 0.0.0.0
}

// RelayForwardView 是转发规则的列表/详情视图，带上入口端口与其节点名。
type RelayForwardView struct {
	RelayForward
	Ports      []RelayForwardPort `json:"ports"`
	NodeNames  []string           `json:"node_names"`
	TunnelName string             `json:"tunnel_name"`
}

// RelayTunnelView 是线路的列表视图，附带规则数与入口节点数。
type RelayTunnelView struct {
	RelayTunnel
	ForwardCount int      `json:"forward_count"`
	EntryNodes   []uint64 `json:"entry_nodes"`
	EntryNames   []string `json:"entry_names"`
}

// RelayStore 是中转域的数据访问接口。
//
// 约定与 RegionStore 一致：不存在返回 sql.ErrNoRows；更新只改传入的非 nil 字段。
type RelayStore interface {
	// 线路
	RelayTunnelList(ctx context.Context) ([]RelayTunnelView, error)
	RelayTunnelByID(ctx context.Context, id uint64) (*RelayTunnel, error)
	RelayTunnelCreate(ctx context.Context, in RelayTunnelInput) (*RelayTunnel, error)
	RelayTunnelUpdate(ctx context.Context, id uint64, in RelayTunnelInput) (*RelayTunnel, error)
	RelayTunnelDelete(ctx context.Context, id uint64) error
	RelayTunnelNameTaken(ctx context.Context, name string, excludeID uint64) (bool, error)

	// 转发规则
	RelayForwardList(ctx context.Context, tunnelID uint64) ([]RelayForwardView, error)
	RelayForwardByID(ctx context.Context, id uint64) (*RelayForwardView, error)
	RelayForwardCreate(ctx context.Context, in RelayForwardInput) (*RelayForward, error)
	RelayForwardUpdate(ctx context.Context, id uint64, in RelayForwardInput) (*RelayForward, error)
	RelayForwardDelete(ctx context.Context, id uint64) error
	// RelayForwardSetPorts 整体替换一条规则的入口端口（差量增删）。
	RelayForwardSetPorts(ctx context.Context, forwardID uint64, ports []RelayForwardPort) error
}

// RelayTunnelInput 是线路的新建/更新入参（指针 = 不改）。
type RelayTunnelInput struct {
	Name            *string  `json:"name"`
	Protocol        *string  `json:"protocol"`
	Engine          *string  `json:"engine"`
	IPPreference    *string  `json:"ip_preference"`
	ProbeTargetHost *string  `json:"probe_target_host"`
	ProbeTargetPort *int     `json:"probe_target_port"`
	TrafficRatio    *float64 `json:"traffic_ratio"`
	Status          *int     `json:"status"`
	Sort            *int     `json:"sort"`
}

// RelayForwardInput 是转发规则的新建/更新入参（指针 = 不改）。
type RelayForwardInput struct {
	TunnelID             *uint64              `json:"tunnel_id"`
	Name                 *string              `json:"name"`
	RemoteAddr           *string              `json:"remote_addr"`
	Strategy             *string              `json:"strategy"`
	SpeedID              *uint64              `json:"speed_id"`
	IPSpeedID            *uint64              `json:"ip_speed_id"`
	MaxConn              *int                 `json:"max_conn"`
	IPMaxConn            *int                 `json:"ip_max_conn"`
	ProxyProtocol        *int                 `json:"proxy_protocol"`
	ProxyProtocolReceive *int                 `json:"proxy_protocol_receive"`
	ProxyProtocolSend    *int                 `json:"proxy_protocol_send"`
	Status               *int                 `json:"status"`
	Ports                []RelayForwardPortIn `json:"ports"`
}

// RelayForwardPortIn 是入口端口的入参（不带 id，整体替换）。
type RelayForwardPortIn struct {
	NodeID uint64 `json:"node_id"`
	Port   int    `json:"port"`
	InIP   string `json:"in_ip"`
}
