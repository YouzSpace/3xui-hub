package openapi

// 独角兽（Dujiao-Next）上游协议层（/api/v1/upstream/*）。
//
// 严格按对方的 internal/upstream/adapter.go 实现，字段名、类型、响应形状都不能改：
//   金额是 decimal 字符串（"10.00"），不是数字
//   balance 也是字符串
//   响应是裸 JSON，没有 {code,data} 信封
//
// 我方是「上游」，对方（发卡站）是「下游」。商品 = 我们的套餐，SKU 与套餐一一对应
// （sku_id 直接就是 plan_id），买家身份通过 manual_form_data 里的 email 传递。

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

var _ Platform = (*dujiaoPlatform)(nil)

type dujiaoPlatform struct{}

func init() { Register(&dujiaoPlatform{}) }

func (p *dujiaoPlatform) Key() string   { return "dujiao" }
func (p *dujiaoPlatform) Label() string { return "独角兽 Dujiao" }
func (p *dujiaoPlatform) Description() string {
	return "Dujiao-Next 发卡站上游协议，HMAC 签名，卖出自动开通"
}

// RegisterRoutes 挂载独角兽协议端点。
func (p *dujiaoPlatform) RegisterRoutes(r gin.IRouter, svc *Service) {
	g := r.Group("/api/v1/upstream")
	g.Use(svc.HMACAuth(p.Key()))

	g.POST("/ping", func(c *gin.Context) { p.ping(c, svc) })
	g.GET("/categories", func(c *gin.Context) { p.categories(c, svc) })
	g.GET("/products", func(c *gin.Context) { p.listProducts(c, svc) })
	g.GET("/products/:id", func(c *gin.Context) { p.getProduct(c, svc) })
	g.POST("/orders", func(c *gin.Context) { p.createOrder(c, svc) })
	g.GET("/orders/:id", func(c *gin.Context) { p.getOrder(c, svc) })
	g.POST("/orders/:id/cancel", func(c *gin.Context) { p.cancelOrder(c, svc) })
}

// ping 连接测试。对方用 balance 展示「在该上游还有多少钱」。
func (p *dujiaoPlatform) ping(c *gin.Context, svc *Service) {
	client := ClientFrom(c)
	siteName := svc.siteTitle(c.Request.Context())
	if siteName == "" {
		siteName = "ControlHub"
	}
	writeJSON(c, gin.H{
		"ok":               true,
		"site_name":        siteName,
		"protocol_version": "1.0",
		"user_id":          client.ID,
		"balance":          centsToDecimal(client.Balance),
		"currency":         "CNY",
	})
}

// categories 商品分类。
//
// 对方要求每个商品有分类，返回空列表时导入会报
// "upstream product has no category, select a local category manually"。
// 我们所有商品都是套餐，统一归到一个虚拟分类「套餐」，
// 对方勾了「自动创建本地同名分类」就会按 slug=plans 建一次，之后复用。
func (p *dujiaoPlatform) categories(c *gin.Context, svc *Service) {
	writeJSON(c, gin.H{
		"ok":        true,
		"supported": true,
		"categories": []gin.H{
			{
				"id":         1,
				"parent_id":  0,
				"slug":       "plans",
				"name":       gin.H{"zh-CN": "套餐"},
				"icon":       "",
				"sort_order": 0,
			},
		},
	})
}

// listProducts 商品列表。
//
// 对方会带 page / page_size / updated_after / include_inactive，
// 其中 updated_after 是增量同步用的时间戳。
func (p *dujiaoPlatform) listProducts(c *gin.Context, svc *Service) {
	client := ClientFrom(c)

	page, pageSize := dujiaoPagination(c.DefaultQuery("page", "1"), c.DefaultQuery("page_size", "50"))

	var after *time.Time
	if v := strings.TrimSpace(c.Query("updated_after")); v != "" {
		if ts, err := strconv.ParseInt(v, 10, 64); err == nil {
			t := time.Unix(ts, 0)
			after = &t
		}
	}
	includeInactive := c.Query("include_inactive") == "1" || c.Query("include_inactive") == "true"

	all, err := svc.ListProducts(c.Request.Context(), client, after, includeInactive)
	if err != nil {
		abortJSON(c, 500, "internal_error", "查询商品失败")
		return
	}

	total := len(all)
	start, end := dujiaoPageRange(total, page, pageSize)

	items := make([]gin.H, 0, end-start)
	for _, it := range all[start:end] {
		items = append(items, dujiaoProduct(it))
	}
	writeJSON(c, gin.H{"total": total, "items": items, "includes_inactive": true})
}

// dujiaoPagination 解析并约束分页参数：page 至少 1，page_size 限制在 1..200。
// 防止 page<=0 或超大导致 (page-1)*pageSize 为负 / 溢出后在切片时 panic。
func dujiaoPagination(pageRaw, pageSizeRaw string) (page, pageSize int) {
	page, _ = strconv.Atoi(pageRaw)
	if page < 1 {
		page = 1
	}
	pageSize, _ = strconv.Atoi(pageSizeRaw)
	if pageSize < 1 {
		pageSize = 1
	} else if pageSize > 200 {
		pageSize = 200
	}
	return page, pageSize
}

// dujiaoPageRange 计算 [start, end) 切片区间，避免 page 极大时乘法溢出。
func dujiaoPageRange(total, page, pageSize int) (start, end int) {
	start = total
	if page-1 <= total/pageSize {
		start = (page - 1) * pageSize
	}
	end = start + pageSize
	if end > total {
		end = total
	}
	return start, end
}

func (p *dujiaoPlatform) getProduct(c *gin.Context, svc *Service) {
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
	writeJSON(c, gin.H{"ok": true, "product": dujiaoProduct(*item)})
}

// createOrder 下单。
//
// 对方传的 sku_id 就是我们的 plan_id；买家邮箱从 manual_form_data.email 里取，
// 兼容它把表单字段塞在不同 key 下的情况（email / 邮箱）。
func (p *dujiaoPlatform) createOrder(c *gin.Context, svc *Service) {
	client := ClientFrom(c)
	var body struct {
		SKUID             int64          `json:"sku_id"`
		Quantity          int            `json:"quantity"`
		ManualFormData    map[string]any `json:"manual_form_data"`
		DownstreamOrderNo string         `json:"downstream_order_no"`
		TraceID           string         `json:"trace_id"`
		CallbackURL       string         `json:"callback_url"`
	}
	if !decodeBody(c, &body) {
		return
	}

	email := pickEmail(body.ManualFormData)
	res, err := svc.CreateOrder(c.Request.Context(), client, CreateOrderRequest{
		PlanID:     body.SKUID,
		Email:      email,
		Quantity:   body.Quantity,
		ApiOrderNo: body.DownstreamOrderNo,
	})
	if err != nil {
		p.writeOrderError(c, err)
		return
	}

	// 异步通知下游（不阻塞本次响应；失败只记日志）
	if strings.TrimSpace(body.CallbackURL) != "" {
		svc.notifyDownstream(client, body.CallbackURL, res)
	}

	writeJSON(c, gin.H{
		"ok":       true,
		"order_id": res.Order.ID,
		"order_no": res.Order.OrderNo,
		"status":   "delivered",
		"amount":   centsToDecimal(res.Order.Amount),
		"currency": "CNY",
	})
}

func (p *dujiaoPlatform) getOrder(c *gin.Context, svc *Service) {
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

	resp := gin.H{
		"order_id": o.ID,
		"order_no": o.OrderNo,
		"status":   dujiaoStatus(o.Status),
		"amount":   centsToDecimal(o.Amount),
		"currency": o.Currency,
	}
	if o.Delivery != nil {
		resp["fulfillment"] = gin.H{
			"type":    "auto",
			"status":  "delivered",
			"payload": buildDeliveryPayload(o.Delivery),
			"delivery_data": gin.H{
				"email":            o.Delivery.Email,
				"login_url":        o.Delivery.LoginURL,
				"subscription_url": o.Delivery.SubscriptionURL,
				"expired_at":       o.Delivery.ExpiredAt,
				"is_new_user":      o.Delivery.IsNewUser,
			},
		}
	}
	writeJSON(c, resp)
}

// cancelOrder 取消。下单即开通，没有可撤销的中间态，明确拒绝。
func (p *dujiaoPlatform) cancelOrder(c *gin.Context, svc *Service) {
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
	abortJSON(c, 409, "not_cancellable", "订单已即时开通，无法取消")
}

// writeOrderError 下单失败：按对方能识别的 error_code 形状返回。
func (p *dujiaoPlatform) writeOrderError(c *gin.Context, err error) {
	code, msg, status := "internal_error", "服务器错误", 500
	switch {
	case errors.Is(err, ErrInsufficientBalance):
		code, msg, status = "insufficient_balance", "上游余额不足", 402
	case errors.Is(err, ErrPlanNotAllowed):
		code, msg, status = "product_unavailable", "该商品未授权", 403
	case errors.Is(err, ErrPlanNotFound):
		code, msg, status = "product_unavailable", "商品不存在或已下架", 404
	case errors.Is(err, ErrOrderNotFound):
		// 查别人的订单也走这里：对下游来说就是「你这边没有这个单」，不能暴露单号是否存在
		code, msg, status = "order_not_found", "订单不存在", 404
	case errors.Is(err, ErrInvalidEmail):
		code, msg, status = "invalid_form_data", "缺少或非法的买家邮箱", 400
	case errors.Is(err, ErrUnsupportedQuantity):
		code, msg, status = "invalid_quantity", "quantity 只支持 1", 400
	case errors.Is(err, ErrActivateFailed):
		code, msg, status = "fulfillment_failed", "开通失败，款项已退回", 500
	case errors.Is(err, ErrEmailNotOwnedByClient):
		code, msg, status = "email_not_owned", "该邮箱账号已存在且不属于本对接方，不能代为续费", 403
	}
	if code == "internal_error" {
		p.logf(c, err)
	}
	c.AbortWithStatusJSON(status, gin.H{
		"ok":            false,
		"error_code":    code,
		"error_message": msg,
	})
}

func (p *dujiaoPlatform) abortService(c *gin.Context, err error) {
	p.writeOrderError(c, err)
}

// logf 只在无法归类时才打，避免把业务错误刷屏。
func (p *dujiaoPlatform) logf(c *gin.Context, err error) {
	if svc := ServiceFrom(c); svc != nil {
		svc.logger.Printf("openapi/dujiao: 下单失败 path=%s err=%v", c.FullPath(), err)
	}
}

// dujiaoProduct 商品视图，字段名对齐对方的 UpstreamProduct / UpstreamSKU。
func dujiaoProduct(it Product) gin.H {
	price := centsToDecimal(it.Price)
	listPrice := centsToDecimal(it.ListPrice)

	return gin.H{
		"id":               it.ID,
		"title":            gin.H{"zh-CN": it.Name},
		"description":      gin.H{"zh-CN": productDesc(it)},
		"content":          gin.H{"zh-CN": ""},
		"images":           []string{},
		"tags":             []string{},
		"price_amount":     price,
		"original_price":   listPrice,
		"currency":         "CNY",
		"fulfillment_type": "auto",
		// 下单前必须拿到买家邮箱：同一邮箱续费，新邮箱建号。
		// label/placeholder 必须是多语言 map（{"zh-CN": "..."}）——对方
		// parseLocaleTextMapStrict 只认 map，纯字符串会判「表单配置不合法」。
		"manual_form_schema": gin.H{
			"fields": []gin.H{
				{"key": "email", "label": gin.H{"zh-CN": "邮箱（续费请填上次的同一个）"}, "type": "email", "required": true},
			},
		},
		"is_active":   it.IsActive,
		"category_id": 1, // 统一归到 categories 里的「套餐」分类，导入才能自动建本地分类
		"skus": []gin.H{
			{
				"id":             it.ID, // SKU 与套餐一一对应
				"sku_code":       it.SKUCode,
				"spec_values":    gin.H{"zh-CN": it.Name},
				"price_amount":   price,
				"original_price": listPrice,
				"stock_status":   "in_stock",
				"stock_quantity": -1,
				"is_active":      it.IsActive,
			},
		},
		"updated_at": it.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func productDesc(it Product) string {
	if it.PlanType == "period" {
		return it.Name + "，周期 " + strconv.Itoa(it.Months) + " 个月，流量 " +
			strconv.FormatInt(it.TrafficGB, 10) + " GB"
	}
	return it.Name + "，总量 " + strconv.FormatInt(it.TrafficGB, 10) + " GB，不限时长"
}

// pickEmail 从下游传来的表单里取邮箱（兼容中英文字段名）。
func pickEmail(form map[string]any) string {
	if form == nil {
		return ""
	}
	for _, k := range []string{"email", "Email", "邮箱", "mail"} {
		if v, ok := form[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

// dujiaoStatus 我们内部的订单状态映射成对方认识的字符串。
func dujiaoStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "paid", "completed", "delivered":
		return "delivered"
	case "failed", "cancelled", "canceled":
		return "failed"
	case "pending", "unpaid":
		return "pending"
	}
	return s
}

// buildDeliveryPayload 给买家的纯文本交付内容。
func buildDeliveryPayload(d *Delivery) string {
	if d == nil {
		return ""
	}
	var b strings.Builder
	if d.SubscriptionURL != "" {
		b.WriteString("订阅链接：" + d.SubscriptionURL + "\n")
	}
	b.WriteString("登录地址：" + d.LoginURL + "\n")
	b.WriteString("账号：" + d.Email + "\n")
	if d.Password != "" {
		b.WriteString("密码：" + d.Password + "\n")
	}
	if d.ExpiredAt != "" {
		b.WriteString("到期时间：" + d.ExpiredAt + "\n")
	}
	b.WriteString("续费请使用同一个邮箱下单。")
	return b.String()
}

// Docs 独角兽协议的接口文档。
func (p *dujiaoPlatform) Docs() []Endpoint {
	return []Endpoint{
		{
			Method: "POST", Path: "/api/v1/upstream/ping",
			Summary: "连接测试，返回站点名、协议版本和该对接方的余额（字符串）。",
			Response: `{"site_name":"ControlHub","protocol_version":"1.0",
 "user_id":3,"balance":"480.00","currency":"CNY"}`,
			Note: "对方用 balance 显示「在该上游还有多少钱」，余额不足会下单失败。",
		},
		{
			Method: "GET", Path: "/api/v1/upstream/categories",
			Summary:  "分类列表。我们不支持分类，固定返回 supported=false。",
			Response: `{"supported":false,"categories":[]}`,
		},
		{
			Method: "GET", Path: "/api/v1/upstream/products",
			Summary: "商品列表（= 我们的套餐），支持 page / page_size / updated_after / include_inactive。",
			Response: `{"total":1,"items":[{"id":1,"title":{"zh-CN":"HK Standard"},
 "price_amount":"10.00","currency":"CNY","fulfillment_type":"auto",
 "skus":[{"id":1,"sku_code":"plan_1","price_amount":"10.00",
          "stock_status":"in_stock","stock_quantity":-1,"is_active":true}],
 "is_active":true,"updated_at":"2026-11-30T12:00:00Z"}],"includes_inactive":true}`,
			Note: "金额是 decimal 字符串。sku_id 与套餐 id 一一对应，下单时原样传回来即可。",
		},
		{
			Method: "GET", Path: "/api/v1/upstream/products/{id}",
			Summary: "单个商品详情。",
		},
		{
			Method: "POST", Path: "/api/v1/upstream/orders",
			Summary: "下单并立即开通。downstream_order_no 是幂等键，重复提交返回原单。",
			Request: `{"sku_id":1,"quantity":1,
 "manual_form_data":{"email":"buyer@example.com"},
 "downstream_order_no":"SHOP-123","trace_id":"trace-1",
 "callback_url":"https://your-shop.com/api/v1/upstream/callback"}`,
			Response: `{"ok":true,"order_id":10,"order_no":"20261130120000123456",
 "status":"delivered","amount":"10.00","currency":"CNY"}`,
			Note: "manual_form_data 必须带 email（续费请填上次同一个邮箱）。开通后我们会主动 POST callback_url 通知结果。",
		},
		{
			Method: "GET", Path: "/api/v1/upstream/orders/{id}",
			Summary: "查订单与交付内容（fulfillment.payload 是给买家的纯文本）。",
		},
		{
			Method: "POST", Path: "/api/v1/upstream/orders/{id}/cancel",
			Summary: "取消订单（固定 409：下单即开通，无中间态）。",
		},
		callbackDocs(),
	}
}

// callbackDocs 说明回调方向（不属于入站端点，单独列在文档里）。
func callbackDocs() Endpoint {
	return Endpoint{
		Method: "POST", Path: "{你的 callback_url}",
		Summary: "开通完成后我们主动通知你的地址。",
		Request: `{"ok":true,"order_id":10,"order_no":"20261130120000123456",
 "status":"delivered","amount":"10.00","currency":"CNY",
 "delivery":{"email":"buyer@example.com","login_url":"https://panel.example.com","expired_at":"2026-12-30"}}`,
		Note: "签名用的 path 固定是 /api/v1/upstream/callback（不管你实际回调地址是什么），" +
			"请求头与入站一致：Dujiao-Next-Api-Key / -Timestamp / -Signature。",
	}
}
