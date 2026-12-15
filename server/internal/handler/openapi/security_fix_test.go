package openapi

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"controlhub-server/internal/httpx"
)

func TestAdminIDReadsHttpxIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set("httpx.admin", &httpx.AdminIdentity{ID: 42, Username: "ops"})

	if got := adminID(c); got != 42 {
		t.Fatalf("adminID = %d, want 42（应从 httpx.admin 取管理员身份）", got)
	}
}

func TestDujiaoPaginationClampsNegativeAndOversize(t *testing.T) {
	cases := []struct {
		name             string
		pageRaw, sizeRaw string
		wantPage         int
		wantSize         int
	}{
		{"负数 page 归 1", "-5", "50", 1, 50},
		{"0 page 归 1", "0", "50", 1, 50},
		{"非法 page 归 1", "abc", "50", 1, 50},
		{"page_size=0 归 1", "1", "0", 1, 1},
		{"page_size 负数归 1", "1", "-10", 1, 1},
		{"page_size 超上限归 200", "1", "999", 1, 200},
		{"正常值保持", "3", "20", 3, 20},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page, size := dujiaoPagination(tc.pageRaw, tc.sizeRaw)
			if page != tc.wantPage || size != tc.wantSize {
				t.Fatalf("dujiaoPagination(%q,%q) = (%d,%d), want (%d,%d)",
					tc.pageRaw, tc.sizeRaw, page, size, tc.wantPage, tc.wantSize)
			}
		})
	}
}

func TestDujiaoPageRangeSafe(t *testing.T) {
	cases := []struct {
		name               string
		total, page, size  int
		wantStart, wantEnd int
	}{
		{"普通分页", 10, 2, 3, 3, 6},
		{"超出总页数", 10, 5, 3, 10, 10},
		{"page 极大不溢出", 10, int(^uint(0) >> 1), 200, 10, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start, end := dujiaoPageRange(tc.total, tc.page, tc.size)
			if start != tc.wantStart || end != tc.wantEnd || start < 0 || end < start || end > tc.total {
				t.Fatalf("dujiaoPageRange(%d,%d,%d) = (%d,%d), want (%d,%d)",
					tc.total, tc.page, tc.size, start, end, tc.wantStart, tc.wantEnd)
			}
		})
	}
}
