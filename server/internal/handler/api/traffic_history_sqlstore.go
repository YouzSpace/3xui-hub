package api

import (
	"context"
	"database/sql"

	"controlhub-server/internal/trafficreport"
)

type trafficHistoryStore struct {
	db *sql.DB
}

var _ TrafficHistoryStore = (*trafficHistoryStore)(nil)

// NewTrafficHistorySQLStore 构造流量历史 SQL 查询实现。
func NewTrafficHistorySQLStore(db *sql.DB) TrafficHistoryStore {
	return &trafficHistoryStore{db: db}
}

func (s *trafficHistoryStore) Load(ctx context.Context, q trafficreport.Query) (trafficreport.Snapshot, error) {
	return trafficreport.Load(ctx, s.db, q)
}
