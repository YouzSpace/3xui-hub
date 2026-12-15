package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestAccessLoggerSkipsQueryString(t *testing.T) {
	gin.SetMode(gin.TestMode)
	old := gin.DefaultWriter
	var buf bytes.Buffer
	gin.DefaultWriter = &buf
	defer func() { gin.DefaultWriter = old }()

	r := gin.New()
	r.Use(accessLogger())
	r.GET("/api/ws", func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	req := httptest.NewRequest(http.MethodGet, "/api/ws?access_token=super-secret-token", nil)
	req.RemoteAddr = "203.0.113.7:12345"
	r.ServeHTTP(httptest.NewRecorder(), req)

	logged := buf.String()
	if strings.Contains(logged, "super-secret-token") {
		t.Fatalf("访问日志不应包含 query 中的 access_token: %s", logged)
	}
	if !strings.Contains(logged, "/api/ws") {
		t.Fatalf("访问日志应仍记录路径，实际: %s", logged)
	}
}
