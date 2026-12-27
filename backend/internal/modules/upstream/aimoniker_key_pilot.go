package upstream

import (
	"context"
	"errors"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	aimonikerBatchSize   = 11
	aimonikerKeyInterval = 3500 * time.Millisecond
	aimonikerTimeout     = 2 * keyUsageCollectionTimeout
)

var errAimonikerKeyStatisticsPending = errors.New("上游还在统计今天各 Key 的费用")

func IsAimonikerKeyUsageOrigin(baseURL string) bool {
	u, err := url.Parse(baseURL)
	return err == nil && u.Scheme == "https" && u.User == nil && !u.ForceQuery && u.RawQuery == "" && !strings.Contains(baseURL, "#") &&
		(strings.EqualFold(u.Host, "aimoniker.top") || strings.EqualFold(u.Host, "aimoniker.top:443"))
}

func (s *PlatformService) requestNewAPIKeyPilotJSON(ctx context.Context, endpoint string, options requestOptions) (jsonResponse, error) {
	requestCtx, cancel := context.WithTimeout(ctx, keyUsageRequestTimeout)
	defer cancel()
	options.NoRedirect = true
	options.freshHTTP1Connection = true
	response, err := s.httpClient.requestJSONWithContext(requestCtx, endpoint, options)
	if ctxErr := requestCtx.Err(); ctxErr != nil {
		return jsonResponse{}, ctxErr
	}
	if newAPIStatisticsPending(err) {
		var requestErr *RequestError
		errors.As(err, &requestErr)
		detail := *requestErr
		detail.UpstreamMessage = errAimonikerKeyStatisticsPending.Error()
		detail.Cause = errAimonikerKeyStatisticsPending
		err = &detail
	}
	return response, err
}

func (s *PlatformService) fetchAimonikerKeyCollection(ctx context.Context, session Session, groups []GroupInfo, date string, startedAt time.Time, attemptGroups *map[string]string) ([]KeyUsageTodayStat, float64, *time.Time, error) {
	firstDeadline := time.Now().Add(keyUsageCollectionTimeout)
	if !session.IsAuthenticated() {
		return nil, 0, nil, newRequestError(ErrorAuth, PlatformNewAPI)
	}
	response, err := s.fetchNewAPIKeyPage(ctx, session, 1, true)
	if err != nil {
		return nil, 0, nil, err
	}
	directory := startNewAPIKeyDirectory()
	if err := directory.appendPage(response.Payload); err != nil {
		return nil, 0, nil, err
	}
	if directory.complete {
		byID := make(map[string]string)
		for _, record := range directory.records {
			for _, id := range record.ids {
				byID[id] = record.groupName
			}
		}
		*attemptGroups = byID
	}
	if !directory.complete || len(directory.records) > 2*aimonikerBatchSize {
		items, total, _, err := s.fetchDatedKeyCollectionWithDirectory(ctx, session, groups, date, directory)
		return items, total, nil, err
	}
	if len(directory.records) <= aimonikerBatchSize {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, firstDeadline)
		defer cancel()
	}

	start, _, err := businessDayUnixBounds(date)
	if err != nil {
		return nil, 0, nil, err
	}
	end := startedAt.Unix() - 60
	if end < start {
		return nil, 0, nil, datedCostError(PlatformNewAPI, "metrics", "今天开始尚不足一分钟，暂没有可核对的逐 Key 费用")
	}
	firstBatch := min(aimonikerBatchSize, len(directory.records))
	if err := waitForAimonikerKeyRequest(ctx, time.Time{}, firstBatch); err != nil {
		return nil, 0, nil, err
	}
	a, _, err := s.fetchAccountCost(ctx, session, date, nil, &end)
	if err != nil {
		return nil, 0, nil, err
	}
	var nextKey time.Time
	items := make([]KeyUsageTodayStat, 0, len(directory.records))
	for offset := 0; offset < len(directory.records); offset += aimonikerBatchSize {
		batch := directory.records[offset:min(offset+aimonikerBatchSize, len(directory.records))]
		batchCtx, cancel := context.WithTimeout(ctx, keyUsageCollectionTimeout)
		for i, record := range batch {
			if err := waitForAimonikerKeyRequest(batchCtx, nextKey, len(batch)-i); err != nil {
				cancel()
				return nil, 0, nil, err
			}
			item, wroteAt, err := s.fetchAimonikerKeyStat(batchCtx, session, record, start, end)
			if err != nil {
				cancel()
				return nil, 0, nil, err
			}
			items = append(items, item)
			nextKey = wroteAt.Add(aimonikerKeyInterval)
		}
		cancel()
	}
	b, _, err := s.fetchAccountCost(ctx, session, date, nil, &end)
	if err != nil {
		return nil, 0, nil, err
	}
	if err := validateDatedKeyCollection(date, a, b, items); err != nil {
		return nil, 0, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, nil, err
	}
	coverageEnd := time.Unix(end, 0).UTC()
	return items, b, &coverageEnd, nil
}

func waitForAimonikerKeyRequest(ctx context.Context, earliest time.Time, remaining int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	delay := max(earliest.Sub(now), 0)
	remainingWait := delay + time.Duration(max(remaining-1, 0))*aimonikerKeyInterval
	if deadline, ok := ctx.Deadline(); ok && deadline.Sub(now) <= remainingWait {
		return datedCostError(PlatformNewAPI, "metrics", "本轮剩余时间不足以按间隔读完各 Key 的费用")
	}
	if delay == 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *PlatformService) fetchAimonikerKeyStat(ctx context.Context, session Session, record newAPIKeyRecord, start, end int64) (KeyUsageTodayStat, time.Time, error) {
	var mu sync.Mutex
	var wroteAt time.Time
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			mu.Lock()
			wroteAt = time.Now()
			mu.Unlock()
		}
	}}
	stat, err := s.fetchNewAPIKeyStat(httptrace.WithClientTrace(ctx, trace), session, record, start, end, true)
	mu.Lock()
	defer mu.Unlock()
	if wroteAt.IsZero() {
		wroteAt = time.Now()
	}
	return stat, wroteAt, err
}
