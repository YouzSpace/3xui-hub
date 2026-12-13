package openapi

// 通用 OpenAPI 协议层（/api/open/v1/*）。
//
// 给自建系统、脚本、其它面板对接用。认证是 Bearer Token，响应统一
// {ok, data} / {ok:false, error_code, error_message}，任何语言都好接。
//
// 金额一律以「分」为单位的整数返回（amount / price 都是 int），
// 不返回带小数的元，避免对接方用浮点算账出偏差。

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// 编译期确认：通用协议实现了 Platform。
var _ Platform = (*openPlatform)(nil)

type openPlatform struct{}

func init() { Register(&openPlatform{}) }

func (p *openPlatform) Key() string   { return "open" }
func (p *openPlatform) Label() string { return "通用 OpenAPI" }
func (p *openPlatform) Description() string {
	return "给自建系统/脚本用，Bearer Token 认证，标准 JSON"
}

// RegisterRoutes 挂载通用 API。
func (p *openPlatform) RegisterRoutes(r gin.IRouter, svc *Service) {
	g := r.Group("/api/open/v1")
	g.Use(svc.BearerAuth(p.Key()))

	g.GET("/products", func(c *gin.Context) { p.listProducts(c, svc) })
	g.GET("/products/:id", func(c *gin.Context) { p.getProduct(c, svc) })
	g.POST("/orders", func(c *gin.Context) { p.createOrder(c, svc) })
	g.GET("/orders/:id", func(c *gin.Context) { p.getOrder(c, svc) })
	g.POST("/orders/:id/cancel", func(c *gin.Context) { p.cancelOrder(c, svc) })
	g.GET("/balance", func(c *gin.Context) { p.balance(c, svc) })
}

func (p *openPlatform) listProducts(c *gin.Context, svc *Service) {
	client := ClientFrom(c)
	var after *time.Time
	if v := strings.TrimSpace(c.Query("updated_after")); v != "" {
		if ts, err := strconv.ParseInt(v, 10, 64); err == nil {
			t := time.Unix(ts, 0)
			after = &t
		}
	}
	includeInactive := c.Query("include_inactive") == "1" || c.Query("include_inactive") == "true"

	list, err := svc.ListProducts(c.Request.Context(), client, after, includeInactive)
	if err != nil {
		abortJSON(c, 500, "internal_error", "查询商品失败")
		return
	}
	items := make([]gin.H, 0, len(list))
	for _, it := range list {
		items = append(items, productJSON(it))
	}
	writeJSON(c, gin.H{"ok": true, "data": gin.H{"total": len(items), "items": items}})
}

func (p *openPlatform) getProduct(c *gin.Context, svc *Service) {
	client := ClientFrom(c)
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		abortJSON(c, 400, "bad_id", "商品 id 不合法")
		return
	}
	item, err := svc.GetProduct(c.Request.Context(), client, id)
	if err != nil {
		p.abortService(c, err)
		return
	}
	writeJSON(c, gin.H{"ok": true, "data": productJSON(*item)})
}

func (p *openPlatform) createOrder(c *gin.Context, svc *Service) {
	client := ClientFrom(c)
	var body struct {
		PlanID   int64  `json:"plan_id"`
		Email    string `json:"email"`
		Quantity int    `json:"quantity"`
		OrderNo  string `json:"order_no"`
		Password string `json:"password"`
	}
	if !decodeBody(c, &body) {
		return
	}
	res, err := svc.CreateOrder(c.Request.Context(), client, CreateOrderRequest{
		PlanID:     body.PlanID,
		Email:      body.Email,
		Quantity:   body.Quantity,
		ApiOrderNo: body.OrderNo,
		Password:   body.Password,
	})
	if err != nil {
		p.abortService(c, err)
		return
	}
	writeJSON(c, gin.H{"ok": true, "data": gin.H{
		"order":    orderJSON(res.Order),
		"delivery": deliveryJSON(res.Delivery),
	}})
}

func (p *openPlatform) getOrder(c *gin.Context, svc *Service) {
	client := ClientFrom(c)
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		abortJSON(c, 400, "bad_id", "订单 id 不合法")
		return
	}
	o, err := svc.GetOrder(c.Request.Context(), client, id)
	if err != nil {
		p.abortService(c, err)
		return
	}
	writeJSON(c, gin.H{"ok": true, "data": orderJSON(o)})
}

// cancelOrder 取消订单。
//
// 我们是「下单即开通」，钱已扣、套餐已生效、客户端已下发，所以不存在可撤销的
// 中间态。这里明确回 409，让下游走人工/退款流程，而不是假装取消成功。
func (p *openPlatform) cancelOrder(c *gin.Context, svc *Service) {
	client := ClientFrom(c)
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		abortJSON(c, 400, "bad_id", "订单 id 不合法")
		return
	}
	if _, err := svc.GetOrder(c.Request.Context(), client, id); err != nil {
		p.abortService(c, err)
		return
	}
	abortJSON(c, 409, "not_cancellable", "订单已即时开通，无法取消；如需退款请联系管理员")
}

func (p *openPlatform) balance(c *gin.Context, svc *Service) {
	client := ClientFrom(c)
	writeJSON(c, gin.H{"ok": true, "data": gin.H{
		"balance":  client.Balance,
		"currency": "CNY",
	}})
}

// abortService 把业务错误翻译成 HTTP 响应。
func (p *openPlatform) abortService(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrInsufficientBalance):
		abortJSON(c, 402, "insufficient_balance", "余额不足，请先充值")
	case errors.Is(err, ErrPlanNotAllowed):
		abortJSON(c, 403, "plan_not_allowed", "该套餐未授权给此对接方")
	case errors.Is(err, ErrPlanNotFound):
		abortJSON(c, 404, "plan_not_found", "套餐不存在或已下架")
	case errors.Is(err, ErrOrderNotFound):
		abortJSON(c, 404, "order_not_found", "订单不存在")
	case errors.Is(err, ErrInvalidEmail):
		abortJSON(c, 400, "invalid_email", "邮箱格式不正确")
	case errors.Is(err, ErrUnsupportedQuantity):
		abortJSON(c, 400, "bad_quantity", "quantity 目前只支持 1")
	case errors.Is(err, ErrActivateFailed):
		abortJSON(c, 500, "activate_failed", "开通失败，款项已退回余额")
	case errors.Is(err, ErrEmailNotOwnedByClient):
		abortJSON(c, 403, "email_not_owned", "该邮箱账号已存在且不属于本对接方，不能代为续费")
	default:
		if svc := ServiceFrom(c); svc != nil {
			svc.logger.Printf("openapi/open: 请求失败 path=%s err=%v", c.FullPath(), err)
		}
		abortJSON(c, 500, "internal_error", "服务器错误")
	}
}

// ---- 共用的 JSON 视图 ----

// productJSON 商品视图。
func productJSON(p Product) gin.H {
	return gin.H{
		"id":             p.ID,
		"name":           p.Name,
		"sku_code":       p.SKUCode,
		"price":          p.Price,     // 分，该对接方的成本价
		"list_price":     p.ListPrice, // 分，套餐原价
		"currency":       "CNY",
		"months":         p.Months,
		"traffic_gb":     p.TrafficGB,
		"plan_type":      p.PlanType,
		"is_active":      p.IsActive,
		"updated_at":     p.UpdatedAt.Unix(),
		"stock_quantity": -1, // 虚拟商品，不限量
	}
}

func orderJSON(o *OrderResult) gin.H {
	if o == nil {
		return gin.H{}
	}
	h := gin.H{
		"id":           o.ID,
		"order_no":     o.OrderNo,
		"api_order_no": o.ApiOrderNo,
		"status":       o.Status,
		"amount":       o.Amount, // 分
		"currency":     o.Currency,
		"plan_id":      o.PlanID,
		"plan_name":    o.PlanName,
		"email":        o.Email,
		"created_at":   o.CreatedAt.Unix(),
	}
	if o.PaidAt != nil {
		h["paid_at"] = o.PaidAt.Unix()
	}
	if o.Delivery != nil {
		h["delivery"] = deliveryJSON(o.Delivery)
	}
	return h
}

func deliveryJSON(d *Delivery) gin.H {
	if d == nil {
		return nil
	}
	return gin.H{
		"email":       d.Email,
		"password":    d.Password, // 只有新建号时才有值
		"login_url":   d.LoginURL,
		"expired_at":  d.ExpiredAt,
		"is_new_user": d.IsNewUser,
	}
}

// Docs 通用协议的接口文档。
func (p *openPlatform) Docs() []Endpoint {
	return []Endpoint{
		{
			Method: "GET", Path: "/api/open/v1/products",
			Summary: "套餐列表。只返回已授权给该对接方的套餐。",
			Response: `{"ok":true,"data":{"total":1,"items":[
  {"id":1,"name":"HK Standard","sku_code":"plan_1","price":1000,
   "list_price":1000,"currency":"CNY","months":1,"traffic_gb":100,
   "plan_type":"period","is_active":true,"stock_quantity":-1}]}}`,
			Note: "price/amount 一律是「分」的整数。可选参数 updated_after=<unix秒> 做增量同步，include_inactive=1 带上已下架。",
		},
		{
			Method: "GET", Path: "/api/open/v1/products/{id}",
			Summary:  "单个套餐详情。",
			Response: `{"ok":true,"data":{"id":1,"name":"HK Standard","price":1000,...}}`,
		},
		{
			Method: "POST", Path: "/api/open/v1/orders",
			Summary: "下单并立即开通。同 order_no 重复提交返回原订单，不会重复扣款。",
			Request: `{"plan_id":1,"email":"buyer@example.com","quantity":1,
 "order_no":"YOUR-ORDER-123","password":"可选，不给则随机生成"}`,
			Response: `{"ok":true,"data":{
  "order":{"id":10,"order_no":"20261130120000123456","status":"paid","amount":1000},
  "delivery":{"email":"buyer@example.com","password":"Ab3xK9mPq2Zt",
              "login_url":"https://panel.example.com","expired_at":"2026-12-30","is_new_user":true}}}`,
			Note: "同一个 email 买第二次会自动识别为续费，不建新号；password 字段只在新建号时出现在交付信息里。",
		},
		{
			Method: "GET", Path: "/api/open/v1/orders/{id}",
			Summary: "查订单状态和交付信息。",
		},
		{
			Method: "POST", Path: "/api/open/v1/orders/{id}/cancel",
			Summary: "取消订单（当前一律返回 409：下单即开通，无中间态）。",
			Note:    "需要退款请走人工，别指望这个接口能撤销。",
		},
		{
			Method: "GET", Path: "/api/open/v1/balance",
			Summary:  "查当前对接方余额（分）。",
			Response: `{"ok":true,"data":{"balance":48000,"currency":"CNY"}}`,
		},
	}
}
