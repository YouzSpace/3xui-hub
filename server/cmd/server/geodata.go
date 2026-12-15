package main

import (
	"context"

	"controlhub-server/internal/handler/admin"
	"controlhub-server/internal/task"
)

// geodataAdapter 把 admin.GeodataService 适配到 task.GeodataUpdater 接口。
type geodataAdapter struct {
	inner admin.GeodataService
}

func (a *geodataAdapter) Update(ctx context.Context) (map[string]task.GeodataUpdateResult, error) {
	results, err := a.inner.Update(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]task.GeodataUpdateResult, len(results))
	for _, r := range results {
		out[r.Name] = task.GeodataUpdateResult{
			Name:    r.Name,
			Status:  r.Status,
			Size:    r.Size,
			Message: r.Message,
		}
	}
	return out, nil
}

func (a *geodataAdapter) DispatchToNodes(ctx context.Context) (queued, skipped int, missing bool, err error) {
	return a.inner.DispatchToNodes(ctx)
}
