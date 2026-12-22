package ai_call

import (
	"context"
	"slices"
	"sort"
	"time"
)

type caddyPlannedQuery struct {
	item    caddyQueryItem
	filters caddyFilters
	prior   *caddyCursor
	result  caddyQueryResult
	valid   bool
}

// The optimization is deliberately limited to small, first-page request
// lookups. Larger scans, grouped results and stable continuations use the
// existing single-query memory and cursor contract.
func (plan caddyPlannedQuery) shareable() bool {
	return plan.valid && plan.item.View == "request" && plan.prior == nil && plan.filters.GroupBy == "" && plan.filters.ExplicitWindow && plan.filters.End.Sub(plan.filters.Start) <= 10*time.Minute
}

type caddyPreparedRead struct {
	result  caddyQueryResult
	current caddyCursor
	scan    *caddyAccumulator
	sources []caddySelectedSource
	prior   *caddyCursor
}

func (read caddyPreparedRead) finish(budget int) caddyQueryResult {
	if read.scan == nil {
		return read.result
	}
	return finishCaddyRead(read.result, read.current, read.scan, read.prior, budget)
}

func (service *caddyService) prepareNarrowRequests(ctx context.Context, workspace string, plans []caddyPlannedQuery, mainBatch *mainQueryBatch) []caddyPreparedRead {
	reads := make([]caddyPreparedRead, len(plans))
	for i, plan := range plans {
		reads[i] = service.prepareRead(ctx, workspace, plan.item, plan.filters, nil, mainBatch)
	}
	for _, source := range service.sources {
		var selected []*caddyPreparedRead
		var grant caddyGrant
		for i := range reads {
			read := &reads[i]
			for _, candidate := range read.sources {
				if candidate.source.ID == source.ID {
					selected = append(selected, read)
					grant = candidate.grant
					break
				}
			}
		}
		if len(selected) == 0 {
			continue
		}
		service.readNarrowSource(ctx, source, grant, selected)
	}
	return reads
}

func (service *caddyService) readNarrowSource(ctx context.Context, source caddySource, grant caddyGrant, reads []*caddyPreparedRead) {
	started := time.Now()
	info := source.info(grant)
	snapshotCoverage := caddyCoverage{SourceID: source.ID, Complete: true, RotationConfigured: source.RotationGlob != ""}
	var files []caddyFile
	acquired := false
	select {
	case source.slot <- struct{}{}:
		acquired = true
		var err error
		files, err = openSnapshot(source, nil, &snapshotCoverage)
		if err != nil {
			snapshotCoverage.incomplete("无法打开固定访问日志或轮转文件，请由运维检查文件与服务读取权限")
		}
	case <-ctx.Done():
		snapshotCoverage.incomplete(caddyScanInterrupted)
	}
	if acquired {
		defer func() { closeCaddyFiles(files); <-source.slot }()
	}
	coverages := make([]caddyCoverage, len(reads))
	windows := make([]caddyAccessScan, len(reads))
	boundaries := make([]caddyFileBoundary, 0, len(files))
	for _, file := range files {
		boundaries = append(boundaries, file.boundary)
	}
	sort.Slice(boundaries, func(i, j int) bool { return boundaries[i].ID < boundaries[j].ID })
	for i, read := range reads {
		read.result.Sources = append(read.result.Sources, info)
		coverages[i] = snapshotCoverage
		coverages[i].Reasons = slices.Clone(snapshotCoverage.Reasons)
		read.current.Files[source.ID] = boundaries
		coverage := &coverages[i]
		scan := read.scan
		windows[i] = caddyAccessScan{start: scan.filters.Start, end: scan.filters.End, coverage: coverage, visit: func(record caddyRecord) { scan.add(record, coverage) }}
	}
	if len(files) > 0 {
		scanAccessWindows(ctx, source, grant, files, service.ranges, windows)
	}
	elapsed := float64(time.Since(started)) / float64(time.Millisecond)
	for i, read := range reads {
		coverage := &coverages[i]
		coverage.ElapsedMS = elapsed
		if coverage.Start == nil || coverage.Start.After(read.scan.filters.Start) {
			coverage.note("查询起点之前的历史留存范围无法确认；计数仅覆盖源中实际存在并已扫描的记录")
		}
		if !coverage.RotationConfigured {
			coverage.note("此来源未配置轮转日志，统计仅覆盖当前访问文件")
		}
		read.result.Coverage = append(read.result.Coverage, *coverage)
	}
}
