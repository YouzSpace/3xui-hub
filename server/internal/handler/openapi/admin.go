package openapi

// 后台「API」页的接口（挂 /admin-api/api/*）。
//
// 这些是给面板管理员用的，走面板自己的 {code,msg,data} 约定和 admin 鉴权，
// 跟对外的 open/dujiao 协议完全隔离。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	lcrypto "controlhub-server/internal/crypto"
)

// AdminDomain 后台管理接口。
type AdminDomain struct {
	svc *Service
}

// NewAdminDomain 构造。
func NewAdminDomain(svc *Service) *AdminDomain { return &AdminDomain{svc: svc} }

// Register 挂到已鉴权的 admin 组上。
func (d *AdminDomain) Register(r gin.IRouter) {
	g := r.Group("/api")
	g.GET("/platforms", d.listPlatforms)
	g.GET("/clients", d.listClients)
	g.POST("/clients", d.createClient)
	g.PUT("/clients/:id", d.updateClient)
	g.DELETE("/clients/:id", d.deleteClient)
	g.GET("/clients/:id/secret", d.getSecret)
	g.POST("/clients/:id/secret", d.resetSecret)
	g.POST("/clients/:id/balance", d.adjustBalance)
	g.GET("/clients/:id/logs", d.listLogs)
	g.GET("/orders", d.listOrders)
	g.GET("/docs", d.docs)
}

func adminOK(c *gin.Context, data any) {
	c.JSON(200, gin.H{"code": 0, "msg": "ok", "data": data})
}

func adminFail(c *gin.Context, msg string, code int) {
	c.JSON(200, gin.H{"code": code, "msg": msg, "data": nil})
}

// listPlatforms 平台列表（后台卡片就靠它渲染，加新平台自动出现）。
func (d *AdminDomain) listPlatforms(c *gin.Context) {
	ctx := c.Request.Context()

	type stat struct {
		Clients int64
		Orders  int64
	}
	counts := map[string]*stat{}

	rows, err := d.svc.db.QueryContext(ctx,
		"SELECT platform, COUNT(*) FROM api_clients GROUP BY platform")
	if err == nil {
		for rows.Next() {
			var p string
			var n int64
			if rows.Scan(&p, &n) == nil {
				counts[p] = &stat{Clients: n}
			}
		}
		rows.Close()
	}

	orows, err := d.svc.db.QueryContext(ctx,
		"SELECT COALESCE(ac.platform,''), COUNT(*) FROM orders o "+
			"JOIN api_clients ac ON ac.id = o.api_client_id "+
			"WHERE o.api_client_id > 0 GROUP BY ac.platform")
	if err == nil {
		for orows.Next() {
			var p string
			var n int64
			if orows.Scan(&p, &n) == nil {
				if counts[p] == nil {
					counts[p] = &stat{}
				}
				counts[p].Orders = n
			}
		}
		orows.Close()
	}

	out := make([]gin.H, 0, 4)
	for _, p := range AllPlatforms() {
		s := counts[p.Key()]
		item := gin.H{
			"key":         p.Key(),
			"label":       p.Label(),
			"description": p.Description(),
			"clients":     0,
			"orders":      0,
		}
		if s != nil {
			item["clients"] = s.Clients
			item["orders"] = s.Orders
		}
		out = append(out, item)
	}
	adminOK(c, out)
}

// listClients 对接方列表（可按平台筛）。
func (d *AdminDomain) listClients(c *gin.Context) {
	platform := strings.TrimSpace(c.Query("platform"))

	q := "SELECT " + clientColumns + " FROM api_clients WHERE 1=1 "
	args := []any{}
	if platform != "" {
		q += "AND platform = ? "
		args = append(args, platform)
	}
	q += "ORDER BY id DESC LIMIT 200"

	rows, err := d.svc.db.QueryContext(c.Request.Context(), q, args...)
	if err != nil {
		adminFail(c, "查询对接方失败", 500)
		return
	}
	defer rows.Close()

	out := make([]gin.H, 0, 16)
	for rows.Next() {
		cl, err := scanClient(rows)
		if err != nil {
			adminFail(c, "读取对接方失败", 500)
			return
		}
		out = append(out, gin.H{
			"id":             cl.ID,
			"name":           cl.Name,
			"platform":       cl.Platform,
			"api_key":        maskKey(cl.APIKey),
			"api_key_full":   cl.APIKey,
			"balance":        cl.Balance,
			"status":         cl.Status,
			"allowed_plans":  cl.AllowedPlans,
			"plan_prices":    cl.PlanPrices,
			"rate_limit":     cl.RateLimit,
			"ip_whitelist":   cl.IPWhitelist,
			"remark":         cl.Remark,
			"last_called_at": cl.LastCalledAt,
		})
	}
	adminOK(c, out)
}

// createClient 新建对接方。返回一次明文 secret。
func (d *AdminDomain) createClient(c *gin.Context) {
	var body struct {
		Name         string          `json:"name"`
		Platform     string          `json:"platform"`
		AllowedPlans []int64         `json:"allowed_plans"`
		PlanPrices   map[int64]int64 `json:"plan_prices"`
		RateLimit    int             `json:"rate_limit"`
		IPWhitelist  string          `json:"ip_whitelist"`
		Remark       string          `json:"remark"`
		Balance      int64           `json:"balance"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		adminFail(c, "请求体不合法", 400)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		adminFail(c, "请填写名称", 400)
		return
	}
	// 库里是 varchar(100)，超长直接插会变成 500，这里提前拦住
	if utf8.RuneCountInString(name) > 100 {
		adminFail(c, "名称最多 100 个字符", 400)
		return
	}
	platform := strings.TrimSpace(body.Platform)
	if !PlatformExists(platform) {
		adminFail(c, "不支持的平台", 422)
		return
	}
	if body.RateLimit <= 0 {
		body.RateLimit = 60
	}

	key := platform + "_" + randomHex(12)
	secret := randomHex(32)
	enc, err := lcrypto.EncryptString(secret, d.svc.appKey)
	if err != nil {
		adminFail(c, "加密密钥失败", 500)
		return
	}

	allowedJSON := ""
	if len(body.AllowedPlans) > 0 {
		if b, err := json.Marshal(body.AllowedPlans); err == nil {
			allowedJSON = string(b)
		}
	}
	pricesJSON := ""
	if len(body.PlanPrices) > 0 {
		if b, err := json.Marshal(body.PlanPrices); err == nil {
			pricesJSON = string(b)
		}
	}

	now := time.Now().UTC().Truncate(time.Second)
	// 余额先写 0，下面用 AddBalance 加：AddBalance 会同时改余额和记流水，
	// 这里再写一遍 body.Balance 就变成双倍入账（初始 100 分，建完变 200 分）。
	res, err := d.svc.db.ExecContext(c.Request.Context(),
		"INSERT INTO api_clients (name, platform, api_key, api_secret_enc, balance, status, "+
			"allowed_plans, plan_prices, rate_limit, ip_whitelist, remark, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, 0, 1, NULLIF(?, ''), NULLIF(?, ''), ?, ?, ?, ?, ?)",
		name, platform, key, enc, allowedJSON, pricesJSON,
		body.RateLimit, strings.TrimSpace(body.IPWhitelist), strings.TrimSpace(body.Remark), now, now)
	if err != nil {
		adminFail(c, "创建失败", 500)
		return
	}
	id, _ := res.LastInsertId()

	// 建号就带余额的，走 AddBalance（改余额 + 记流水，只此一处入账）
	if body.Balance > 0 {
		if _, err := d.svc.store.AddBalance(c.Request.Context(), uint64(id), body.Balance,
			"recharge", "创建时初始余额", 0); err != nil {
			d.svc.logger.Printf("openapi: 初始余额写流水失败 client=%d err=%v", id, err)
		}
	}

	adminOK(c, gin.H{
		"id":       id,
		"api_key":  key,
		"secret":   secret, // 只在这里出现一次
		"platform": platform,
	})
}

// updateClient 改名称 / 状态 / 授权 / 价格 / 限流 / IP。
func (d *AdminDomain) updateClient(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		adminFail(c, "id 不合法", 400)
		return
	}
	var body struct {
		Name         *string          `json:"name"`
		Status       *int             `json:"status"`
		AllowedPlans *[]int64         `json:"allowed_plans"`
		PlanPrices   *map[int64]int64 `json:"plan_prices"`
		RateLimit    *int             `json:"rate_limit"`
		IPWhitelist  *string          `json:"ip_whitelist"`
		Remark       *string          `json:"remark"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		adminFail(c, "请求体不合法", 400)
		return
	}

	sets := []string{"updated_at = NOW()"}
	args := []any{}

	if body.Name != nil {
		if strings.TrimSpace(*body.Name) == "" {
			adminFail(c, "名称不能为空", 400)
			return
		}
		sets = append(sets, "name = ?")
		args = append(args, strings.TrimSpace(*body.Name))
	}
	if body.Status != nil {
		sets = append(sets, "status = ?")
		args = append(args, *body.Status)
	}
	if body.AllowedPlans != nil {
		v := ""
		if len(*body.AllowedPlans) > 0 {
			if b, err := json.Marshal(*body.AllowedPlans); err == nil {
				v = string(b)
			}
		}
		sets = append(sets, "allowed_plans = NULLIF(?, '')")
		args = append(args, v)
	}
	if body.PlanPrices != nil {
		v := ""
		if len(*body.PlanPrices) > 0 {
			if b, err := json.Marshal(*body.PlanPrices); err == nil {
				v = string(b)
			}
		}
		sets = append(sets, "plan_prices = NULLIF(?, '')")
		args = append(args, v)
	}
	if body.RateLimit != nil {
		n := *body.RateLimit
		if n <= 0 {
			n = 60
		}
		sets = append(sets, "rate_limit = ?")
		args = append(args, n)
	}
	if body.IPWhitelist != nil {
		sets = append(sets, "ip_whitelist = ?")
		args = append(args, strings.TrimSpace(*body.IPWhitelist))
	}
	if body.Remark != nil {
		sets = append(sets, "remark = ?")
		args = append(args, strings.TrimSpace(*body.Remark))
	}

	args = append(args, id)
	if _, err := d.svc.db.ExecContext(c.Request.Context(),
		"UPDATE api_clients SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
		adminFail(c, "保存失败", 500)
		return
	}
	adminOK(c, nil)
}

// getSecret 查看当前密钥。
//
// 为什么允许看：密钥是给自己管理员用的，加密存库的目的是「数据库泄露也拿不到明文」，
// 不是防管理员。真按「只显示一次」来，老板第二天想再给对方看一眼就得重置、对方要重启对接。
func (d *AdminDomain) getSecret(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		adminFail(c, "id 不合法", 400)
		return
	}
	var enc string
	if err := d.svc.db.QueryRowContext(c.Request.Context(),
		"SELECT api_secret_enc FROM api_clients WHERE id = ?", id).Scan(&enc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			adminFail(c, "对接方不存在", 404)
			return
		}
		adminFail(c, "读取失败", 500)
		return
	}
	plain, err := lcrypto.DecryptString(enc, d.svc.appKey)
	if err != nil {
		adminFail(c, "解密失败（APP_KEY 可能被换过，需要重置密钥）", 500)
		return
	}
	adminOK(c, gin.H{"secret": plain})
}

// deleteClient 删除对接方。
//
// 只删对接方本身；它下过的订单保留（对账要用），orders.api_client_id 会变成孤儿值，
// 订单列表用 LEFT JOIN，不会因此丢数据。
func (d *AdminDomain) deleteClient(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		adminFail(c, "id 不合法", 400)
		return
	}
	// 先确认存在，避免删了个不存在的东西还回「成功」
	var name string
	if err := d.svc.db.QueryRowContext(c.Request.Context(),
		"SELECT name FROM api_clients WHERE id = ?", id).Scan(&name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			adminFail(c, "对接方不存在", 404)
			return
		}
		adminFail(c, "查询失败", 500)
		return
	}
	// 余额流水一起清掉：对接方都没了，留着流水没有主体
	if _, err := d.svc.db.ExecContext(c.Request.Context(),
		"DELETE FROM api_client_logs WHERE api_client_id = ?", id); err != nil {
		adminFail(c, "清理流水失败", 500)
		return
	}
	if _, err := d.svc.db.ExecContext(c.Request.Context(),
		"DELETE FROM api_clients WHERE id = ?", id); err != nil {
		adminFail(c, "删除失败", 500)
		return
	}
	d.svc.logger.Printf("openapi: 已删除对接方 id=%d name=%s", id, name)
	adminOK(c, nil)
}

// resetSecret 重置密钥（旧的立即失效）。
func (d *AdminDomain) resetSecret(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		adminFail(c, "id 不合法", 400)
		return
	}
	secret := randomHex(32)
	enc, err := lcrypto.EncryptString(secret, d.svc.appKey)
	if err != nil {
		adminFail(c, "加密密钥失败", 500)
		return
	}
	res, err := d.svc.db.ExecContext(c.Request.Context(),
		"UPDATE api_clients SET api_secret_enc = ?, updated_at = NOW() WHERE id = ?", enc, id)
	if err != nil {
		adminFail(c, "重置失败", 500)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		adminFail(c, "对接方不存在", 404)
		return
	}
	adminOK(c, gin.H{"secret": secret})
}

// adjustBalance 充值 / 扣减（正数加，负数扣）。
func (d *AdminDomain) adjustBalance(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		adminFail(c, "id 不合法", 400)
		return
	}
	var body struct {
		Amount int64  `json:"amount"`
		Note   string `json:"note"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		adminFail(c, "请求体不合法", 400)
		return
	}
	if body.Amount == 0 {
		adminFail(c, "金额不能为 0", 400)
		return
	}
	typ := "recharge"
	if body.Amount < 0 {
		typ = "adjust"
	}
	after, err := d.svc.store.AddBalance(c.Request.Context(), id, body.Amount, typ,
		strings.TrimSpace(body.Note), adminID(c))
	if err != nil {
		if errors.Is(err, ErrInsufficientBalance) {
			adminFail(c, "余额不足，扣不动", 422)
			return
		}
		adminFail(c, "调账失败", 500)
		return
	}
	adminOK(c, gin.H{"balance": after})
}

// listLogs 余额流水。
func (d *AdminDomain) listLogs(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		adminFail(c, "id 不合法", 400)
		return
	}
	logs, err := d.svc.store.RecentLogs(c.Request.Context(), id, 50)
	if err != nil {
		adminFail(c, "查询流水失败", 500)
		return
	}
	out := make([]gin.H, 0, len(logs))
	for _, l := range logs {
		out = append(out, gin.H{
			"id":            l.ID,
			"amount":        l.Amount,
			"type":          l.Type,
			"balance_after": l.BalanceAfter,
			"order_id":      l.OrderID,
			"note":          l.Note,
			"created_at":    l.CreatedAt,
		})
	}
	adminOK(c, out)
}

// listOrders 渠道订单（client_id=0 表示全部）。
func (d *AdminDomain) listOrders(c *gin.Context) {
	clientID, _ := strconv.ParseUint(c.DefaultQuery("client_id", "0"), 10, 64)
	orders, err := d.svc.ListOrders(c.Request.Context(), clientID, 100)
	if err != nil {
		adminFail(c, "查询订单失败", 500)
		return
	}
	out := make([]gin.H, 0, len(orders))
	for _, o := range orders {
		out = append(out, gin.H{
			"id":           o.ID,
			"order_no":     o.OrderNo,
			"api_order_no": o.ApiOrderNo,
			"status":       o.Status,
			"amount":       o.Amount,
			"plan_name":    o.PlanName,
			"email":        o.Email,
			"created_at":   o.CreatedAt,
		})
	}
	adminOK(c, out)
}

// docs 接口文档（按平台分组）。
func (d *AdminDomain) docs(c *gin.Context) {
	platform := strings.TrimSpace(c.Query("platform"))
	out := make([]gin.H, 0, 4)
	for _, p := range AllPlatforms() {
		if platform != "" && p.Key() != platform {
			continue
		}
		out = append(out, gin.H{
			"key":   p.Key(),
			"label": p.Label(),
			"docs":  p.Docs(),
		})
	}
	adminOK(c, out)
}

// maskKey 只显示前后各 4 位，避免截图外泄完整 key。
func maskKey(k string) string {
	if len(k) <= 10 {
		return k
	}
	return k[:6] + strings.Repeat("•", 6) + k[len(k)-4:]
}

// adminID 取当前管理员 id（拿不到就 0）。
func adminID(c *gin.Context) uint64 {
	if v, ok := c.Get("admin_id"); ok {
		switch t := v.(type) {
		case uint64:
			return t
		case int64:
			return uint64(t)
		case int:
			return uint64(t)
		case float64:
			return uint64(t)
		}
	}
	return 0
}

// 编译期确保 context/sql/fmt 有用到（避免 import 抖动）
var (
	_ = context.Background
	_ = sql.ErrNoRows
	_ = fmt.Sprintf
)
