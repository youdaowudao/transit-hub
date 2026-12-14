package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/shared/businesstime"
)

// TodayNetConsume is a display value for the upstream sites page. Existing
// dashboard, account and group calculations continue to use TodayConsume.
type TodayNetConsume struct {
	Date      string   `json:"date"`
	CheckedAt int64    `json:"checkedAt,omitempty"`
	Value     *float64 `json:"value"`
	Gross     *float64 `json:"gross,omitempty"`
	Error     string   `json:"error,omitempty"`
}

func isSuanliaiCostSite(platform Platform, baseURL string) bool {
	if platform != PlatformNewAPI {
		return false
	}
	base, err := url.Parse(baseURL)
	return err == nil && base.Scheme == "https" && strings.EqualFold(base.Hostname(), "suanliai.top") &&
		(base.Port() == "" || base.Port() == "443") && strings.TrimRight(base.EscapedPath(), "/") == "" &&
		base.User == nil && base.RawQuery == "" && !base.ForceQuery && base.Fragment == ""
}

func effectiveVideoSite(site *Site) bool {
	if site.Platform != PlatformNewAPI {
		return false
	}
	if site.Settings.VideoSite != nil {
		return *site.Settings.VideoSite
	}
	return isSuanliaiCostSite(site.Platform, site.BaseURL)
}

func sameNewAPIWebsite(site *Site) bool {
	return site.Platform == PlatformNewAPI && site.Session != nil && site.Session.Platform == site.Platform && site.BaseURL != "" &&
		strings.TrimRight(site.Session.BaseURL, "/") == strings.TrimRight(site.BaseURL, "/")
}

func canReadVideoCost(site *Site) bool {
	return effectiveVideoSite(site) && site.IsEnabled() && sameNewAPIWebsite(site) && site.Session.UserID != ""
}

func unsupportedVideoSite() error {
	return &FieldValidationError{Fields: []string{"videoSite"}, Detail: "视频站只支持 New-API，本次没有保存。请核对平台后重试，不会修改主站。"}
}

// Only the site-page callers wait for the net display value. The shared flight
// already published the original metrics and released group and Key callers.
func (s *Service) syncForSitePage(ctx context.Context, id string, scope refreshWorkspaceKey) (Response, error) {
	response, err := s.syncForRefresh(ctx, id, scope)
	if err != nil || response.netCostSyncStartedAt.IsZero() || response.Status != StatusConnected {
		return response, err
	}
	started := response.netCostSyncStartedAt
	date := businesstime.DateAt(started)
	unavailable := &TodayNetConsume{Date: date, CheckedAt: started.UnixMilli(),
		Error: "同步期间本站指标已变化，本次没有更新净成本。请同步这个站点重试。不会修改主站。"}
	response.Metrics.TodayNetConsume = unavailable
	// A completed shared sync no longer owns the bill read. A site can be
	// disabled and re-enabled without either snapshot timestamp changing.
	s.mu.Lock()
	if s.activeBillReads == nil {
		s.activeBillReads = make(map[*TodayNetConsume]string)
	}
	s.activeBillReads[unavailable] = id
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.activeBillReads, unavailable)
		s.mu.Unlock()
	}()
	// An edit can disable video reads before, or while, the bills are read.
	// Do not send the superseded switch back to the page in either case.
	superseded := func(latest *Site) Response {
		if latest != nil && latest.ID == id && siteRefreshWorkspace(latest) == scope && !canReadVideoCost(latest) {
			return toResponseForDate(latest, s.keyUsageDate())
		}
		return response
	}
	original, readErr := s.readCurrentSite(ctx, id)
	if readErr != nil {
		unavailable.Error = siteSnapshotReadError(readErr).UpstreamMessage
		return response, nil
	}
	if date != s.keyUsageDate() || !matchesNetCostSite(original, response, scope) {
		return superseded(original), nil
	}
	loginChanged := !reflect.DeepEqual(original.Session, response.netCostSession)
	if previous := reusableNetCost(original, unavailable, loginChanged); previous != nil {
		response.Metrics.TodayNetConsume = previous
		return response, nil
	}
	if loginChanged || !matchesNetCostSync(original, response) {
		return response, nil
	}
	netCost := s.platformService.readSuanliaiTodayCost(ctx, *original.Session, date, started, response.Metrics, response.netCostSummaryDirect)
	if ctx.Err() != nil {
		return response, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, readErr := s.readCurrentSite(ctx, id)
	if readErr != nil {
		unavailable.Error = siteSnapshotReadError(readErr).UpstreamMessage
		return response, nil
	}
	_, deleted := s.deletedSites[id]
	if deleted {
		return response, nil
	}
	if _, active := s.activeBillReads[unavailable]; !active && current != nil && current.ID == id && siteRefreshWorkspace(current) == scope {
		return toResponseForDate(current, s.keyUsageDate()), nil
	}
	if !matchesNetCostSite(current, response, scope) || date != s.keyUsageDate() {
		return superseded(current), nil
	}
	loginChanged = !reflect.DeepEqual(current.Session, response.netCostSession)
	if previous := reusableNetCost(current, netCost, loginChanged); previous != nil {
		response.Metrics.TodayNetConsume = previous
		return response, nil
	}
	if loginChanged || !matchesNetCostSync(current, response) {
		return response, nil
	}
	// This additional read only supplements the live display cache. A second
	// durable site save could replace newer original metrics after a cache failure.
	candidate := *current
	candidate.Metrics.TodayNetConsume = netCost
	cacheCtx, cancel := context.WithTimeout(ctx, persistenceTimeout)
	defer cancel()
	if err := s.cache.Set(cacheCtx, &candidate); err != nil {
		response.Metrics.TodayNetConsume = &TodayNetConsume{Date: date, CheckedAt: netCost.CheckedAt,
			Error: "保存本站净成本失败：" + safePersistenceCause(err) + "。本次净额未更新，请检查 Hub 缓存连接后同步这个站点重试。不会修改主站。"}
		return response, nil
	}
	response.Metrics.TodayNetConsume = netCost
	return response, nil
}

func matchesNetCostSite(site *Site, response Response, scope refreshWorkspaceKey) bool {
	return site != nil && site.ID == response.ID && canReadVideoCost(site) && siteRefreshWorkspace(site) == scope &&
		site.BaseURL == response.BaseURL && site.Platform == response.Platform && site.Account == response.Account &&
		response.netCostSession != nil && site.Session.UserID == response.netCostSession.UserID
}

func matchesNetCostSync(site *Site, response Response) bool {
	return reflect.DeepEqual(site.LastSyncedAt, response.LastSyncedAt) &&
		reflect.DeepEqual(site.Metrics.TodayConsumeAt, response.Metrics.TodayConsumeAt)
}

func reusableNetCost(site *Site, attempt *TodayNetConsume, loginChanged bool) *TodayNetConsume {
	previous := site.Metrics.TodayNetConsume
	if previous == nil || previous.Date != attempt.Date {
		return nil
	}
	// A query started before a credential change cannot replace the
	// confirmed amount retained for the same account.
	// For the same snapshot, a verified amount wins over a simultaneous error.
	if previous.CheckedAt > attempt.CheckedAt ||
		(previous.Value != nil && (loginChanged || previous.CheckedAt == attempt.CheckedAt)) {
		return previous
	}
	return nil
}

func (s *Service) retainNetCostAfterSiteSave(netCost *TodayNetConsume, before, after *Site) *TodayNetConsume {
	if netCost == nil || before.ID != after.ID || siteRefreshWorkspace(before) != siteRefreshWorkspace(after) ||
		before.BaseURL != after.BaseURL || before.Platform != after.Platform || before.Account != after.Account ||
		!canReadVideoCost(before) || !canReadVideoCost(after) ||
		before.Session.Platform != after.Session.Platform || before.Session.BaseURL != after.Session.BaseURL ||
		before.Session.UserID == "" || before.Session.UserID != after.Session.UserID || netCost.Date != s.keyUsageDate() {
		return nil
	}
	// A failed read describes the previous login. Only verified amounts
	// carry over to replacement credentials for the same account.
	if reflect.DeepEqual(before.Session, after.Session) || (after.Session.UserIDConfirmed && netCost.Value != nil) {
		return netCost
	}
	return nil
}

func (s *PlatformService) readSuanliaiTodayCost(ctx context.Context, session Session, date string, syncStartedAt time.Time, gross Metrics, direct bool) *TodayNetConsume {
	result := &TodayNetConsume{Date: date, CheckedAt: syncStartedAt.UnixMilli()}
	if !UsableSingaporeTodayCost(gross, date) || gross.TodayConsumeStatus != "ok" ||
		gross.TodayConsumeAt == nil || gross.TodayConsumeAt.Before(syncStartedAt) {
		result.Error = "本次未读取到可供核对的今日消费总额，暂无法确认今日净成本。请核查上游消费后同步本站重试。不会修改主站。"
		if gross.TodayConsumeErrorDetail != "" {
			result.Error += " " + gross.TodayConsumeErrorDetail
		}
		return result
	}
	if !direct {
		result.Error = "上游消费汇总未能确认来自本站原查询，暂无法确认今日净成本。请核查账单接口地址后同步这个站点重试。不会修改主站。"
		return result
	}
	amount, err := s.fetchSuanliaiNetCost(ctx, session, date, syncStartedAt.Unix()-1, *gross.TodayConsume.Value)
	if err != nil {
		result.Error = "读取本站扣退款失败：" + costFailureCause(err) + "。今日净成本暂无法确认，请核查上游账单后同步这个站点重试。不会修改主站。"
		return result
	}
	result.Value = &amount
	result.Gross = gross.TodayConsume.Value
	return result
}

func (s *PlatformService) fetchSuanliaiNetCost(ctx context.Context, session Session, date string, cutoff int64, gross float64) (float64, error) {
	start, end, err := businessDayUnixBounds(date)
	if err != nil || cutoff < start {
		return 0, datedCostError(PlatformNewAPI, "metrics", "当前还没有可确认的当日账单时间范围")
	}
	end = min(end, cutoff)
	session.BaseURL = strings.TrimRight(session.BaseURL, "/")
	options := newAPIAuthOptions(session)
	options.PreserveJSONNumbers = true
	options.NoRedirect = true
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	remainingByTask := make(map[string]int64)
	seenCharges := make(map[string]bool)
	type chargeEntry struct {
		task, token, group string
		at, quota          int64
	}
	seenAnonymousCharges := make(map[chargeEntry]bool)
	type refundEntry struct {
		task      string
		at, quota int64
	}
	seenRefunds := make(map[refundEntry]bool)
	var netQuota int64
	for _, logType := range []string{"2", "6"} {
		label := "扣费"
		if logType == "6" {
			label = "退款"
		}
		readError := func(reason string) error {
			return datedCostError(PlatformNewAPI, "metrics", strings.ReplaceAll(reason, "消费记录", "账单记录"))
		}
		err := s.readNewAPICostLog(ctx, session.BaseURL, options, start, end, logType, readError, func(row map[string]any) error {
			kind, _ := costLogNumericID(row["type"], false)
			timestamp, timestampOK := costLogNumericID(row["created_at"], false)
			at, _ := strconv.ParseInt(timestamp, 10, 64)
			amount, amountOK := costLogNumericID(row["quota"], true)
			quota, _ := strconv.ParseInt(amount, 10, 64)
			if kind != logType || !timestampOK || at < start || at > end || !amountOK {
				return errors.New("存在类型、时间或额度不正确的记录")
			}
			task := suanliaiLogTask(row)
			if logType == "2" {
				requestID, _ := row["request_id"].(string)
				requestID = strings.TrimSpace(requestID)
				if requestID != "" {
					if seenCharges[requestID] {
						return errors.New("扣费请求编号重复")
					}
					seenCharges[requestID] = true
				} else {
					token, _ := costLogNumericID(row["token_id"], true)
					group, _ := row["group"].(string)
					entry := chargeEntry{task: task, token: token, group: group, at: at, quota: quota}
					if seenAnonymousCharges[entry] {
						return errors.New("发现两条没有请求编号且无法区分的扣费记录")
					}
					seenAnonymousCharges[entry] = true
				}
				if quota > maxNewAPILogQuota-netQuota {
					return errors.New("扣费额度总和超过可确认范围")
				}
				netQuota += quota
				if task != "" {
					remainingByTask[task] += quota
				}
				return nil
			}
			entry := refundEntry{task: task, at: at, quota: quota}
			if task == "" || seenRefunds[entry] {
				return errors.New("退款任务编号缺失或出现无法区分的重复退款")
			}
			seenRefunds[entry] = true
			remaining, matched := remainingByTask[task]
			if !matched {
				return nil // The page only nets refunds against charges in this day.
			}
			if quota > remaining {
				return errors.New("同任务的退款超过当天扣费")
			}
			remainingByTask[task] -= quota
			netQuota -= quota
			return nil
		})
		if err != nil {
			return 0, datedCostError(PlatformNewAPI, "metrics", label+"明细："+costFailureCause(err))
		}
		if logType == "2" {
			// The original total was read after the cutoff. It can include
			// newer charges, so disagreement leaves the net cost unconfirmed.
			amount, err := rawLogAmount(netQuota, session)
			if err != nil {
				return 0, err
			}
			if amount != gross {
				return 0, datedCostError(PlatformNewAPI, "metrics", "扣费明细与今日消费总额不一致，可能有新扣费或明细不全")
			}
		}
	}
	return rawLogAmount(netQuota, session)
}

func suanliaiLogTask(row map[string]any) string {
	if task := suanliaiTaskID(row["task_id"]); task != "" {
		return task
	}
	other, _ := row["other"].(map[string]any)
	if value, ok := row["other"].(string); ok && value != "" {
		var decoded any
		if err := decodeJSONResponse([]byte(value), &decoded, true); err != nil {
			return ""
		}
		other, _ = decoded.(map[string]any)
	}
	return suanliaiTaskID(other["task_id"])
}

func suanliaiTaskID(value any) string {
	if id, ok := value.(string); ok {
		return strings.TrimSpace(id)
	}
	if number, ok := value.(json.Number); ok {
		id := number.String()
		if id != "0" && !strings.ContainsAny(id, "-+.eE") {
			return id
		}
	}
	return ""
}
