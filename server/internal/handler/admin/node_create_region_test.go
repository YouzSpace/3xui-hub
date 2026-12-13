package admin

import (
	"context"
	"database/sql"
	"testing"
)

// TestCreateNodePersistsRegionAndCapacity 验证「新建服务器时选地区」必须一次落库：
// CreateNode 的 INSERT 直接写 region_id / capacity，不能再靠创建后调 NodeSetRegion。
func TestCreateNodePersistsRegionAndCapacity(t *testing.T) {
	db := newCh167DB(t, "ch_node_create_region")
	store := NewNodeSQLStore(db, []byte("0123456789abcdef0123456789abcdef"))

	regionID := uint64(7)
	capacity := int64(50)
	node, err := store.CreateNode(context.Background(), NodeCreateInput{
		Name:       "new-node",
		Host:       "new.example.com",
		Port:       443,
		Scheme:     "https",
		DriverType: "3x-ui",
		RegionID:   &regionID,
		Capacity:   &capacity,
	})
	if err != nil {
		t.Fatalf("CreateNode 失败: %v", err)
	}

	var gotRegion, gotCapacity sql.NullInt64
	if err := db.QueryRow("SELECT region_id, capacity FROM nodes WHERE id = ?", node.ID).
		Scan(&gotRegion, &gotCapacity); err != nil {
		t.Fatalf("回读节点失败: %v", err)
	}
	if !gotRegion.Valid || gotRegion.Int64 != int64(regionID) {
		t.Fatalf("region_id = %+v，期望 %d", gotRegion, regionID)
	}
	if !gotCapacity.Valid || gotCapacity.Int64 != capacity {
		t.Fatalf("capacity = %+v，期望 %d", gotCapacity, capacity)
	}
}
