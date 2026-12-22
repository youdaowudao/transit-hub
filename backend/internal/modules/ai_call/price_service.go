package ai_call

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

type sitePriceReader struct {
	service     *upstreamReadService
	item        selectedSite
	ctx         context.Context
	baseKey     string
	user        bool
	prepared    bool
	prepareErr  error
	allowed     func(context.Context) bool
	groupKeys   []string
	directories map[string]priceDirectory
	failures    map[string]error
	histories   map[string]historyRead
}

func (r *sitePriceReader) directory(path string, user bool) (priceDirectory, error) {
	requestKey := priceKey(path, strconv.FormatBool(user))
	if item, ok := r.directories[requestKey]; ok {
		return item, nil
	}
	if err := r.failures[requestKey]; err != nil {
		return priceDirectory{}, err
	}
	key := priceKey(r.baseKey, requestKey)
	var directory priceDirectory
	if r.service.cache.get(key, &directory) && matchingLocalRates(directory.LocalRates, localPriceRates(r.item.site), r.groupKeys) {
		r.directories[requestKey] = directory
		return directory, nil
	}
	if user {
		if err := r.prepareUser(); err != nil {
			r.failures[requestKey] = err
			return directory, err
		}
	}
	raw, err := r.service.platform.AIReadGET(r.ctx, r.item.site, path, nil, user)
	if err != nil {
		r.failures[requestKey] = err
		return directory, err
	}
	if !recognizedDirectory(path, raw) {
		err = errors.New("本站目录返回了未确认的格式")
		r.failures[requestKey] = err
		return directory, err
	}
	directory = priceDirectory{ObtainedAt: time.Now().UTC(), User: user, Record: projectPriceDirectory(path, raw), LocalRates: localPriceRates(r.item.site)}
	if directory.Record == nil {
		return directory, errors.New("本站目录返回了未确认的格式")
	}
	r.directories[requestKey] = directory
	r.service.cache.put(key, directory, 30*time.Minute)
	return directory, nil
}

func (r *sitePriceReader) prepareUser() error {
	if !r.prepared {
		r.prepared = true
		if reader, ok := r.service.sites.(interface {
			PrepareAIReadSession(context.Context, *upstream.Site, func(context.Context) bool, *upstream.AIReadSlots) (*upstream.Site, error)
		}); ok {
			var site *upstream.Site
			site, r.prepareErr = reader.PrepareAIReadSession(r.ctx, r.item.site, r.allowed, r.service.slots)
			if r.prepareErr == nil {
				r.item.site = site
			}
		}
	}
	return r.prepareErr
}

func localPriceRates(site *upstream.Site) map[string]*float64 {
	rates := map[string]*float64{}
	for _, group := range site.Metrics.Groups {
		if upstream.SafeAIBusinessLabel(group.ID) {
			rates["id:"+group.ID] = group.Multiplier
		}
		if upstream.SafeAIBusinessLabel(group.Name) {
			rates["name:"+group.Name] = group.Multiplier
		}
	}
	return rates
}

func matchingLocalRates(before, current map[string]*float64, keys []string) bool {
	if len(keys) == 0 {
		if len(before) != len(current) {
			return false
		}
		for key := range before {
			keys = append(keys, key)
		}
	}
	for _, key := range keys {
		a, existsA := before[key]
		b, existsB := current[key]
		if existsA != existsB || (a == nil) != (b == nil) || a != nil && *a != *b {
			return false
		}
	}
	return true
}

func priceAdapter(site *upstream.Site) (adapter, hint string) {
	selection := site.Settings.PriceAdapter
	if selection == "off" {
		return selection, ""
	}
	if selection == "" || selection == "auto" {
		switch site.Platform {
		case upstream.PlatformNewAPI:
			selection = "newapi_pricing"
		case upstream.PlatformSub2API:
			selection = "sub_model_plaza"
		default:
			selection = "unknown"
		}
		if parsed, err := url.Parse(site.BaseURL); err == nil && parsed.Scheme == "https" {
			switch strings.ToLower(parsed.Hostname()) {
			case "api.chuangxiangai.asia", "vapi.chuangxiangai.asia":
				if site.Platform == upstream.PlatformSub2API {
					hint = "创想模型广场的旧版视频计费合同待确认"
				}
			case "laoliu.co":
				hint = "本站目录可能要求用户登录"
			}
		}
	}
	return selection, hint
}

func (u *upstreamReadService) prices(ctx context.Context, owner chanshui.Owner, targets []readTarget, selected map[string]selectedSite, window historyWindow, allowed func(context.Context) bool, capacity int) []modelPrice {
	type siteTask struct {
		siteID  string
		targets []readTarget
	}
	jobs := map[string][]readTarget{}
	seen := map[string]bool{}
	results := []modelPrice{}
	for _, target := range targets {
		if target.Status != "ok" {
			continue
		}
		hint := target.UpstreamPlatform
		if hint == "" && target.SitePlatform == upstream.PlatformSub2API {
			hint = knownPricePlatform(target.AccountPlatform)
		}
		key := priceKey(target.SiteID, nonempty(target.UpstreamGroupID, target.UpstreamGroupName), hint, target.UpstreamModel)
		if seen[key] {
			continue
		}
		seen[key] = true
		jobs[target.SiteID] = append(jobs[target.SiteID], target)
	}
	work := make(chan siteTask, len(jobs))
	for id, targets := range jobs {
		work <- siteTask{id, targets}
	}
	close(work)
	var mu sync.Mutex
	remaining := capacity
	reserve := func(n int) bool {
		mu.Lock()
		defer mu.Unlock()
		if remaining <= 0 || n > remaining {
			return false
		}
		remaining -= n
		return true
	}
	var workers sync.WaitGroup
	for range min(3, len(jobs)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for job := range work {
				if ctx.Err() != nil {
					return
				}
				item := selected[job.siteID]
				if item.site == nil {
					continue
				}
				var entries []modelPrice
				if !reserve(0) {
					entries = []modelPrice{priceCapacityResult(job.siteID)}
				} else {
					entries = u.readSitePrices(ctx, owner, item, job.targets, window, allowed, reserve)
				}
				mu.Lock()
				results = append(results, entries...)
				mu.Unlock()
			}
		}()
	}
	workers.Wait()
	sort.SliceStable(results, func(i, j int) bool {
		a, b := results[i], results[j]
		return priceKey(a.SiteID, a.UpstreamGroupID, a.UpstreamGroupName, a.UpstreamModel, a.UpstreamPlatform) < priceKey(b.SiteID, b.UpstreamGroupID, b.UpstreamGroupName, b.UpstreamModel, b.UpstreamPlatform)
	})
	// A composite group's ordinary history is shared group/model evidence.
	unique := results[:0]
	seenResults := map[string]bool{}
	for _, p := range results {
		key := priceKey(p.SiteID, nonempty(p.UpstreamGroupID, p.UpstreamGroupName), p.UpstreamModel, p.UpstreamPlatform)
		if !seenResults[key] {
			unique = append(unique, p)
			seenResults[key] = true
		}
	}
	return unique
}

func priceCapacityResult(siteID string) modelPrice {
	return modelPrice{SiteID: siteID, Status: "partial", Reason: "本次报价组合超出读取容量，请缩小站点、分组或模型范围后继续", Retryable: true, Evidence: []priceEvidence{}, pending: true}
}

func (u *upstreamReadService) readSitePrices(ctx context.Context, owner chanshui.Owner, item selectedSite, targets []readTarget, window historyWindow, allowed func(context.Context) bool, reserve func(int) bool) []modelPrice {
	adapter, hint := priceAdapter(item.site)
	// Configuration and authorization are checked without invalidating prices on ordinary sync.
	check := func(ctx context.Context) bool {
		if !allowed(ctx) {
			return false
		}
		config, err := u.bindings.siteReadConfig(ctx, owner, item.site.ID)
		return err == nil && config == priceConfig(item.site) && config.Enabled && config.PriceAdapter != "off"
	}
	scope, err := upstream.WithAIRead(ctx, item.site.BaseURL, false, check, u.slots)
	reader := &sitePriceReader{service: u, item: item, ctx: scope, baseKey: sitePriceKey(owner, item), user: upstream.AIReadCanUseUserSession(item.site), allowed: check, directories: map[string]priceDirectory{}, failures: map[string]error{}, histories: map[string]historyRead{}}
	for _, target := range targets {
		if target.UpstreamGroupID != "" {
			reader.groupKeys = append(reader.groupKeys, "id:"+target.UpstreamGroupID)
		} else if target.UpstreamGroupName != "" {
			reader.groupKeys = append(reader.groupKeys, "name:"+target.UpstreamGroupName)
		}
	}
	result := []modelPrice{}
	configured := check(ctx)
	if configured && err == nil && (adapter == "sub_model_plaza" && item.site.Platform == upstream.PlatformSub2API || adapter == "newapi_pricing" && item.site.Platform == upstream.PlatformNewAPI) {
		var withinBudget bool
		targets, withinBudget = reader.expandPriceTargets(targets)
		if !withinBudget {
			return []modelPrice{priceCapacityResult(item.site.ID)}
		}
	}
	if !reserve(len(targets)) {
		return []modelPrice{priceCapacityResult(item.site.ID)}
	}
priceLoop:
	for _, target := range targets {
		platformHint := target.UpstreamPlatform
		if platformHint == "" && target.SitePlatform == upstream.PlatformSub2API {
			platformHint = knownPricePlatform(target.AccountPlatform)
		}
		base := modelPrice{SiteID: target.SiteID, UpstreamGroupID: target.UpstreamGroupID, UpstreamGroupName: target.UpstreamGroupName, UpstreamPlatform: platformHint, UpstreamModel: target.UpstreamModel, Status: "no_data", Reason: "本站目录没有对应模型和分组的已确认价格", Evidence: []priceEvidence{}}
		switch {
		case ctx.Err() != nil:
			base.Status, base.Reason, base.Retryable = "partial", "本次查询已达到时间上限，请缩小查询范围后重试", true
		case err != nil:
			base.Status, base.Reason = "not_supported", safeReadReason(err)
		case !configured:
			base.Status, base.Reason, base.Retryable = "partial", "站点资料或读取许可已变化，请重新查询", true
		case adapter == "off":
			base.Status, base.Reason = "disabled", "本站已停止价格读取，请在站点设置中开启"
		case adapter == "newapi_pricing" && item.site.Platform == upstream.PlatformNewAPI:
			base = reader.newAPIPrice(base, window)
		case adapter == "sub_model_plaza" && item.site.Platform == upstream.PlatformSub2API:
			parts := reader.subPrices(base, window, hint)
			if len(parts) > 1 && !reserve(len(parts)-1) {
				result = append(result, priceCapacityResult(item.site.ID))
				break priceLoop
			}
			result = append(result, parts...)
			continue
		default:
			base.Status, base.Reason = "not_supported", "已选读取方式与已确认站点平台不匹配，请选择自动或本站对应方式"
		}
		if hint != "" {
			for i := range base.Evidence {
				base.Evidence[i].Warnings = append(base.Evidence[i].Warnings, hint)
			}
		}
		result = append(result, base)
	}
	checkCtx := ctx
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		var cancel context.CancelFunc
		checkCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
	}
	current, currentErr := u.sites.GetAIReadSite(checkCtx, owner.UserID, owner.WorkspaceID, item.site.ID)
	if !check(checkCtx) || currentErr != nil || current == nil || upstream.SiteReadAuthError(current) != nil {
		for i := range result {
			result[i].Evidence = []priceEvidence{}
			result[i].Status, result[i].Reason, result[i].Retryable = "partial", "读取期间站点资料或许可已变化，请重新查询", true
		}
	}
	return result
}

// Expand group/model selections from the projected native directory. Directory
// reads are still coalesced by site, path and visibility.
func (r *sitePriceReader) expandPriceTargets(targets []readTarget) ([]readTarget, bool) {
	var expanded []readTarget
	for _, target := range targets {
		if target.UpstreamModel != "" && (target.UpstreamGroupID != "" || target.UpstreamGroupName != "") {
			if len(expanded) >= maxPriceTargets {
				return nil, false
			}
			expanded = append(expanded, target)
			continue
		}
		added := false
		if r.item.site.Platform == upstream.PlatformSub2API {
			dir, err := r.preferredDirectory("/api/v1/model-plaza")
			if err == nil {
				groups := array(dir.Record["groups"])
				if target.UpstreamGroupID == "" && target.UpstreamGroupName != "" {
					matched := 0
					for _, value := range groups {
						if textValue(record(value)["name"]) == target.UpstreamGroupName {
							matched++
						}
					}
					if matched != 1 {
						if len(expanded) >= maxPriceTargets {
							return nil, false
						}
						expanded = append(expanded, target)
						continue
					}
				}
				for _, value := range groups {
					group := record(value)
					if target.UpstreamGroupID != "" || target.UpstreamGroupName != "" {
						if !groupMatches(group, modelPrice{UpstreamGroupID: target.UpstreamGroupID, UpstreamGroupName: target.UpstreamGroupName}) {
							continue
						}
					}
					row := target
					if id := num(group, "id"); id != nil {
						row.UpstreamGroupID = strconv.FormatFloat(*id, 'f', -1, 64)
					}
					row.UpstreamGroupName = textValue(group["name"])
					if row.UpstreamModel != "" {
						if len(expanded) >= maxPriceTargets {
							return nil, false
						}
						expanded = append(expanded, row)
						added = true
						continue
					}
					for _, value := range array(group["models"]) {
						if name := textValue(record(value)["name"]); name != "" {
							model := row
							model.UpstreamModel, model.RequestedModel = name, name
							if len(expanded) >= maxPriceTargets {
								return nil, false
							}
							expanded = append(expanded, model)
							added = true
						}
					}
				}
			}
		} else {
			dir, err := r.preferredDirectory("/api/pricing")
			if err == nil {
				groups := []string{nonempty(target.UpstreamGroupID, target.UpstreamGroupName)}
				if groups[0] == "" {
					groups = nil
					for group := range record(dir.Record["usable_group"]) {
						groups = append(groups, group)
					}
					sort.Strings(groups)
				}
				for _, group := range groups {
					row := target
					row.UpstreamGroupID, row.UpstreamGroupName = group, group
					if row.UpstreamModel != "" {
						if len(expanded) >= maxPriceTargets {
							return nil, false
						}
						expanded = append(expanded, row)
						added = true
						continue
					}
					for _, value := range array(dir.Record["data"]) {
						entry := record(value)
						if name := textValue(entry["model_name"]); name != "" && (hasText(array(entry["enable_groups"]), group) || hasText(array(entry["enable_groups"]), "all")) {
							model := row
							model.UpstreamModel, model.RequestedModel = name, name
							if len(expanded) >= maxPriceTargets {
								return nil, false
							}
							expanded = append(expanded, model)
							added = true
						}
					}
				}
			}
		}
		if !added {
			if len(expanded) >= maxPriceTargets {
				return nil, false
			}
			expanded = append(expanded, target)
		}
	}
	return expanded, true
}

func (r *sitePriceReader) preferredDirectory(path string) (priceDirectory, error) {
	if r.user {
		if directory, err := r.directory(path, true); err == nil {
			return directory, nil
		} else {
			var refusal *upstream.RequestError
			if !errors.As(err, &refusal) || refusal.StatusCode != 401 && refusal.StatusCode != 403 {
				return directory, err
			}
		}
	}
	return r.directory(path, false)
}

func (r *sitePriceReader) quotaUnit() *float64 {
	site := r.item.site
	if d := site.Metrics.DisplayCurrency; d != nil && d.VerifiedAt > 0 && d.Error == "" && site.Session != nil && site.Session.QuotaPerUnit > 0 &&
		businesstime.DateAt(time.UnixMilli(d.VerifiedAt)) == businesstime.Today() {
		return number(site.Session.QuotaPerUnit)
	}
	dir, err := r.directory("/api/status", false)
	if err != nil {
		return nil
	}
	return num(dir.Record, "quota_per_unit")
}

func newAPIGroupName(result modelPrice) string {
	return nonempty(result.UpstreamGroupID, result.UpstreamGroupName)
}
func (r *sitePriceReader) newAPIPrice(result modelPrice, window historyWindow) modelPrice {
	result.UpstreamPlatform = ""
	group := newAPIGroupName(result)
	dir, err := r.preferredDirectory("/api/pricing")
	if err != nil {
		result.Status, result.Retryable = readErrorStatus(err)
		result.Reason = safeReadReason(err)
	}
	valid := false
	if err == nil {
		publicRate := num(record(dir.Record["group_ratio"]), group)
		groupAvailable := record(dir.Record["usable_group"])[group] == true
		var rate *float64
		if dir.User && groupAvailable {
			// User-directory rates override the authenticated pricing rate except auto.
			groups, e := r.directory("/api/user/self/groups", true)
			if e == nil {
				item := record(groups.Record[group])
				var userRate *float64
				for _, k := range []string{"ratio", "rate", "multiplier"} {
					if userRate = num(item, k); userRate != nil {
						break
					}
				}
				if item != nil {
					rate = upstream.AIReadGroupRate(group, userRate, publicRate)
				}
			}
		}
		for _, v := range array(dir.Record["data"]) {
			entry := record(v)
			if entry["model_name"] != result.UpstreamModel || !groupAvailable || (!hasText(array(entry["enable_groups"]), group) && !hasText(array(entry["enable_groups"]), "all")) {
				continue
			}
			unit := r.quotaUnit()
			evidence, hasPrice := newAPIEvidence(entry, dir, publicRate, rate, unit)
			if hasPrice {
				valid = true
			}
			applyCurrentConversions(&evidence, r.item.site)
			result.Evidence = append(result.Evidence, evidence)
		}
	}
	if valid {
		result.Status, result.Reason = "ok", ""
		if !dir.User || !hasEffectivePrice(result.Evidence) {
			result.Status, result.Reason = "partial", "已取得目录价或计价条件，本站用户实际价格尚未全部确认"
		}
		return result
	}
	return r.addHistory(result, window, "newapi_pricing", group, true)
}

func newAPIEvidence(entry priceRecord, dir priceDirectory, pricingRate, rate, unit *float64) (priceEvidence, bool) {
	mode := textValue(entry["billing_mode"])
	e := evidenceFor("newapi_pricing", "newapi_pricing", mode, dir)
	e.GroupRates = priceRecord{"pricingRate": pricingRate, "effectiveUserRate": rate, "quotaPerUnit": unit}
	e.ModelRates = priceRecord{}
	copyNumbers(e.ModelRates, entry, newRatioFields...)
	e.Conditions = priceRecord{"supportedEndpointTypes": entry["supported_endpoint_types"], "modelVendor": entry["owner_by"]}
	for _, key := range []string{"billing_mode", "pricing_version", "ordinary_pricing", "billing_expr", "billing_usage_schema", "billing_plugin_variants"} {
		if value, ok := entry[key]; ok {
			e.Conditions[key] = value
		}
	}
	if mode != "" && mode != "ratio" && mode != "token" && mode != "per_request" {
		e.Warnings = append(e.Warnings, "按站方公开计价条件展示，未执行表达式，实际请求价格取决于适用档位")
		expr := textValue(entry["billing_expr"])
		valid := expr != ""
		for _, variant := range array(entry["billing_plugin_variants"]) {
			valid = valid || textValue(record(variant)["billing_expr"]) != ""
		}
		return e, valid
	}
	if variants := array(entry["billing_plugin_variants"]); len(variants) > 0 && entry["ordinary_pricing"] != true {
		valid := false
		for _, v := range variants {
			variant := record(v)
			if textValue(variant["billing_expr"]) != "" {
				valid = true
			}
			if variant["billing_mode"] == "ratio" && num(entry, "quota_type") != nil && *num(entry, "quota_type") == 1 {
				price := num(entry, "model_price")
				var base *float64
				if unit != nil && *unit == 500000 {
					base = price
				}
				e.Prices = append(e.Prices, itemPrice("request", price, base, rate, "station_price/request", "station_USD/request", "directory_base", priceRecord{"plugin": variant["plugin_key"]}))
				valid = valid || price != nil
			}
		}
		e.BillingMode = "plugin"
		e.Warnings = append(e.Warnings, "模型存在独立任务计费方式，按各插件公开条件展示")
		return e, valid
	}

	quotaType := num(entry, "quota_type")
	if quotaType == nil {
		return e, false
	}
	switch *quotaType {
	case 1:
		e.BillingMode = "per_request"
		price := num(entry, "model_price")
		effectiveBase := price
		if unit == nil || *unit != 500000 {
			effectiveBase = nil
		}
		e.Prices = append(e.Prices, itemPrice("request", price, effectiveBase, rate, "station_price/request", "station_USD/request", "directory_base", nil))
		return e, price != nil
	case 0:
		e.BillingMode = "token"
		modelRatio := num(entry, "model_ratio")
		baseValue := (*float64)(nil)
		if unit != nil && *unit == 500000 {
			baseValue = scale(modelRatio, 2)
		}
		values := []struct {
			component, ratio string
			raw, base        *float64
		}{
			{"input", "model_ratio", modelRatio, baseValue},
			{"output", "completion_ratio", num(entry, "completion_ratio"), mul(baseValue, num(entry, "completion_ratio"))},
			{"cache_read", "cache_ratio", num(entry, "cache_ratio"), mul(baseValue, num(entry, "cache_ratio"))},
			{"cache_write", "create_cache_ratio", num(entry, "create_cache_ratio"), mul(baseValue, num(entry, "create_cache_ratio"))},
			{"image_input", "image_ratio", num(entry, "image_ratio"), mul(baseValue, num(entry, "image_ratio"))},
			{"audio_input", "audio_ratio", num(entry, "audio_ratio"), nil},
			{"audio_output", "audio_completion_ratio", num(entry, "audio_completion_ratio"), nil},
		}
		for _, v := range values {
			e.Prices = append(e.Prices, itemPrice(v.component, v.raw, v.base, rate, "ratio", "station_USD/million_tokens", "directory_base", nil))
		}
		if unit == nil || *unit != 500000 {
			e.Warnings = append(e.Warnings, "站方额度兑换单位或适用版本公式尚未确认，保留原倍率")
		}
		return e, modelRatio != nil
	default:
		e.Warnings = append(e.Warnings, "站方计费模式尚未确认")
		return e, false
	}
}

func groupMatches(group priceRecord, result modelPrice) bool {
	id := num(group, "id")
	if result.UpstreamGroupID != "" {
		return id != nil && strconv.FormatFloat(*id, 'f', -1, 64) == result.UpstreamGroupID
	}
	return group["name"] == result.UpstreamGroupName
}

func (r *sitePriceReader) subGroupRate(group priceRecord, dir priceDirectory) (*float64, priceRecord) {
	defaultRate := num(group, "rate_multiplier")
	override := num(group, "user_rate_multiplier")
	rates := priceRecord{"defaultRate": defaultRate, "userRate": override}
	if !dir.User {
		return nil, rates
	}
	if override != nil {
		rates["effectiveUserRate"] = override
		return override, rates
	}
	available, e1 := r.directory("/api/v1/groups/available", true)
	user, e2 := r.directory("/api/v1/groups/rates", true)
	if e1 != nil || e2 != nil {
		return nil, rates
	}
	id := num(group, "id")
	if id == nil {
		return nil, rates
	}
	idText := strconv.FormatFloat(*id, 'f', -1, 64)
	for _, item := range array(available.Record["groups"]) {
		g := record(item)
		if gid := num(g, "id"); gid != nil && *gid == *id {
			effective := num(user.Record, idText)
			if effective == nil {
				effective = num(g, "rate_multiplier")
			}
			rates["effectiveUserRate"] = effective
			return effective, rates
		}
	}
	return nil, rates
}

func subModelMatches(entry priceRecord, result modelPrice) bool {
	return entry["name"] == result.UpstreamModel && (result.UpstreamPlatform == "" || entry["platform"] == result.UpstreamPlatform)
}
func groupPlatform(group priceRecord) string { return knownPricePlatform(textValue(group["platform"])) }

func (r *sitePriceReader) subPrices(result modelPrice, window historyWindow, hint string) []modelPrice {
	dir, err := r.preferredDirectory("/api/v1/model-plaza")
	out := []modelPrice{}
	matchedGroup := priceRecord(nil)
	if err == nil {
		for _, v := range array(dir.Record["groups"]) {
			group := record(v)
			if !groupMatches(group, result) {
				continue
			}
			if matchedGroup != nil {
				matchedGroup = nil
				break
			}
			matchedGroup = group
		}
		if matchedGroup != nil {
			g := matchedGroup
			if result.UpstreamGroupID == "" {
				if id := num(g, "id"); id != nil && *id > 0 {
					result.UpstreamGroupID = strconv.FormatFloat(*id, 'f', -1, 64)
				}
			}
			rate, rates := r.subGroupRate(g, dir)
			selection := result
			if actual := groupPlatform(g); actual != "" {
				selection.UpstreamPlatform = actual
			}
			candidates := []priceRecord{}
			for _, v := range array(g["models"]) {
				entry := record(v)
				if subModelMatches(entry, selection) {
					candidates = append(candidates, entry)
				}
			}
			ambiguity := false
			if len(candidates) == 0 && groupPlatform(g) == "" && selection.UpstreamPlatform != "" {
				selection.UpstreamPlatform = ""
				for _, v := range array(g["models"]) {
					entry := record(v)
					if subModelMatches(entry, selection) {
						candidates = append(candidates, entry)
					}
				}
				ambiguity = len(candidates) > 0
			}
			if len(candidates) > 1 {
				ambiguity = true
			}
			for _, entry := range candidates {
				candidate := result
				candidate.UpstreamPlatform = textValue(entry["platform"])
				evidence, valid := subModelEvidence(entry, g, dir, rate, rates, hint)
				for i := range evidence {
					applyCurrentConversions(&evidence[i], r.item.site)
				}
				candidate.Evidence = evidence
				if ambiguity {
					for i := range candidate.Evidence {
						candidate.Evidence[i].Warnings = append(candidate.Evidence[i].Warnings, "主站账号到上游平台的对应关系尚未确认，分别保留本站同名模型价格")
					}
				}

				if valid {
					candidate.Status, candidate.Reason = "ok", ""
					if ambiguity {
						candidate.Status, candidate.Reason = "partial", "上游实际平台尚未唯一确认，保留对应模型的各平台价格"
					} else if !dir.User || !hasEffectivePrice(candidate.Evidence) {
						candidate.Status, candidate.Reason = "partial", "已取得站方目录，实际用户组倍率或生效价仍待确认"
					}
				} else {
					candidate.Reason = "所选模型未取得站方有效目录价"
				}
				out = append(out, candidate)
			}
		}
	} else {
		result.Status, result.Retryable = readErrorStatus(err)
		result.Reason = safeReadReason(err)
	}
	if result.UpstreamGroupID == "" && result.UpstreamGroupName != "" && matchedGroup == nil {
		result.Status, result.Reason = "not_mapped", "本站目录未能唯一确认所选分组名称，请使用站内分组编号"
		return []modelPrice{result}
	}
	if len(out) == 0 {
		result.UpstreamPlatform = groupPlatform(matchedGroup)
		out = append(out, result)
	}
	for i := range out {
		candidate := &out[i]
		if candidate.Status == "ok" || (candidate.Status == "partial" && hasDirectoryPrice(candidate.Evidence)) {
			continue
		}
		if r.user {
			channel, e := r.directory("/api/v1/channels/available", true)
			if e == nil {
				candidate.Evidence = append(candidate.Evidence, channelEvidence(channel, *candidate)...)
			}
		}
		// Ordinary usage contains no platform. Only the known single-platform group
		// can be associated with that platform. Otherwise the history is group/model evidence.
		historyPlatform := groupPlatform(matchedGroup)
		if historyPlatform == "" && r.user {
			available, e := r.directory("/api/v1/groups/available", true)
			if e == nil {
				for _, v := range array(available.Record["groups"]) {
					g := record(v)
					if groupMatches(g, *candidate) {
						historyPlatform = groupPlatform(g)
						break
					}
				}
			}
		}
		if candidate.UpstreamPlatform == "" && historyPlatform != "" {
			candidate.UpstreamPlatform = historyPlatform
		}
		attribute := historyPlatform != "" && (candidate.UpstreamPlatform == "" || candidate.UpstreamPlatform == historyPlatform)
		history := r.addHistory(*candidate, window, "sub_model_plaza", candidate.UpstreamGroupID, attribute)
		if !attribute {
			// Do not attach group-level history to an individual platform quote.
			if len(history.Evidence) > len(candidate.Evidence) {
				h := history
				h.UpstreamPlatform = ""
				h.Evidence = history.Evidence[len(candidate.Evidence):]
				if history.Status == "not_authorized" {
					candidate.Status, candidate.Reason, candidate.Retryable = history.Status, history.Reason, history.Retryable
				}
				if candidate.UpstreamPlatform != "" {
					out = append(out, h)
				} else {
					*candidate = history
				}
			} else {
				candidate.Status, candidate.Reason, candidate.Retryable = history.Status, history.Reason, history.Retryable
			}
		} else {
			*candidate = history
		}
	}
	return out
}

func hasEffectivePrice(evidence []priceEvidence) bool {
	for _, e := range evidence {
		if e.Source == "official_reference" || e.Source == "sub_channel_catalog" {
			continue
		}
		for _, p := range e.Prices {
			if p.EffectiveAmount != nil {
				return true
			}
		}
	}
	return false
}

func hasDirectoryPrice(evidence []priceEvidence) bool {
	for _, e := range evidence {
		if e.Source == "sub_model_plaza" && len(e.Prices) > 0 {
			return true
		}
	}
	return false
}

func subModelEvidence(entry, group priceRecord, dir priceDirectory, rate *float64, rates priceRecord, hint string) ([]priceEvidence, bool) {
	result := []priceEvidence{}
	groupConditions := priceRecord{}
	for _, key := range []string{"long_context_pricing_enabled", "peak_rate_enabled", "peak_start", "peak_end", "peak_rate_multiplier", "subscription_type", "image_rate_independent", "image_rate_multiplier", "video_rate_independent", "video_rate_multiplier"} {
		if v, ok := group[key]; ok {
			groupConditions[key] = v
		}
	}
	for _, key := range []string{"long_context_basis", "time_pricing"} {
		if v, ok := entry[key]; ok {
			groupConditions[key] = v
		}
	}
	valid := false
	if p := record(entry["pricing"]); p != nil {
		e := evidenceFor("sub_model_plaza", "sub_model_plaza", textValue(p["billing_mode"]), dir)
		e.GroupRates, e.Conditions = rates, groupConditions
		if groupConditions["time_pricing"] != nil || (group["peak_rate_enabled"] == true && group["subscription_type"] == "subscription") {
			e.Warnings = append(e.Warnings, "所列单价为标准时段价格，分时和订阅峰值倍率依条件适用")
		}
		useRate := rate
		if e.BillingMode == "image" && group["image_rate_independent"] == true && dir.User {
			useRate = num(group, "image_rate_multiplier")
		}
		e.ModelRates = priceRecord{"reasoningEffortMultipliers": p["reasoning_effort_multipliers"], "intervals": p["intervals"]}
		copyNumbers(e.ModelRates, p, subPriceFields...)
		e.Prices = subPriceItems(p, e.BillingMode, useRate, "directory_base", group["long_context_pricing_enabled"] == true)
		if e.BillingMode == "token" && group["long_context_pricing_enabled"] == nil && len(array(p["intervals"])) > 0 {
			e.Warnings = append(e.Warnings, "本站未返回长上下文阶梯开关；原始档位保留，适用条件尚未确认")
			for i := range e.Prices {
				e.Prices[i].Conditions = priceRecord{"contextTierApplicability": "unknown"}
				e.Prices[i].EffectiveAmount = nil
				e.Prices[i].Basis = "directory_base"
				e.Prices[i].Reason = "长上下文档位生效条件未确认"
			}
		}
		valid = len(e.Prices) > 0
		if !valid {
			e.Warnings = append(e.Warnings, "目录计费方式或金额尚未确认，保留已知字段")
		}
		result = append(result, e)
	}
	if p := record(entry["official_pricing"]); p != nil {
		e := evidenceFor("official_reference", "sub_model_plaza", "token", dir)
		e.CurrencyBasis = "official_reference"
		one := 1.0
		e.Prices = subPriceItems(p, "token", &one, "official_reference", true)
		if len(e.Prices) > 0 {
			result = append(result, e)
		}
	}
	if video := record(entry["video"]); video != nil {
		e := evidenceFor("sub_model_plaza", "sub_model_plaza", "video", dir)
		e.CurrencyBasis = "station_video_CNY"
		if hint != "" {
			e.CurrencyBasis = "unknown"
		}
		e.GroupRates = rates
		// Video directory amounts have already been multiplied by the group's
		// configured video multiplier, or by the user's effective group multiplier.
		verified := dir.User && hint == "" && (group["video_rate_independent"] == true && num(group, "video_rate_multiplier") != nil || rate != nil && (num(group, "user_rate_multiplier") != nil || sameRate(rate, num(group, "rate_multiplier"))))
		videoValid := false
		for _, v := range array(video["combinations"]) {
			row := record(v)
			p := record(row["price"])
			unit := textValue(p["unit"])
			amount := num(p, "amount")
			if amount == nil || unit == "" {
				continue
			}
			base := (*float64)(nil)
			one := 1.0
			knownUnit := unit == "per_item" || unit == "per_output_second"
			if verified && knownUnit {
				base = amount
			}
			videoValid = videoValid || knownUnit
			condition := priceRecord{"resolution": row["resolution"], "seconds": row["seconds"], "references": row["references"], "referenceBillingMode": p["reference_billing_mode"]}
			priceUnit := "station_CNY/" + unit
			if hint != "" || !knownUnit {
				priceUnit = unit
			}
			videoPrice := itemPrice("video", amount, base, &one, priceUnit, priceUnit, "station_quote", condition)
			videoPrice.BaseAmount = amount
			e.Prices = append(e.Prices, videoPrice)
			if ref := num(p, "reference_price_per_second"); ref != nil {
				var effective *float64
				if verified && p["reference_billing_mode"] == "reference_seconds" {
					effective = ref
				}
				e.Prices = append(e.Prices, itemPrice("reference_video", ref, effective, &one, "station_CNY/second", "station_CNY/second", "station_quote", condition))
			}
		}
		if len(e.Prices) > 0 {
			valid = valid || videoValid
			result = append(result, e)
		}
	}
	return result, valid
}
func sameRate(a, b *float64) bool { return a != nil && b != nil && *a == *b }

// SUB channel pricing publishes either absolute tier prices or multipliers
// over its base prices. Preserve explicit zero and the cache duration fallbacks
// defined by the existing pricing resolver.
func resolveSubIntervalPrices(row, base priceRecord) priceRecord {
	result := priceRecord{}
	resolve := func(key, multiplier string) *float64 {
		if value := num(row, key); value != nil {
			return value
		}
		ratio := num(row, multiplier)
		if ratio == nil {
			ratio = number(1.0)
		}
		return mul(num(base, key), ratio)
	}
	set := func(key string, value *float64) {
		if value != nil {
			result[key] = *value
		}
	}
	set("input_price", resolve("input_price", "input_multiplier"))
	set("output_price", resolve("output_price", "output_multiplier"))
	set("cache_write_price", resolve("cache_write_price", "cache_write_multiplier"))
	set("cache_read_price", resolve("cache_read_price", "cache_read_multiplier"))
	oneHour := num(row, "cache_write_1h_price")
	if oneHour == nil {
		oneHour = num(row, "cache_write_price")
	}
	if oneHour == nil {
		oneHour = resolve("cache_write_1h_price", "cache_write_multiplier")
	}
	set("cache_write_1h_price", oneHour)
	twelveHour := num(row, "cache_write_12h_price")
	if twelveHour == nil && num(base, "cache_write_12h_price") != nil {
		twelveHour = num(row, "cache_write_price")
		if twelveHour == nil {
			twelveHour = resolve("cache_write_12h_price", "cache_write_multiplier")
		}
	}
	set("cache_write_12h_price", twelveHour)
	return result
}

func subPriceItems(p priceRecord, mode string, rate *float64, basis string, intervalsEnabled bool) []priceItem {
	result := []priceItem{}
	if mode != "token" && mode != "per_request" && mode != "image" {
		return result
	}
	add := func(row priceRecord, conditions priceRecord) {
		if mode == "per_request" || mode == "image" {
			if amount := num(row, "per_request_price"); amount != nil {
				unit := "station_USD/request"
				component := "request"
				if mode == "image" {
					unit = "station_USD/image"
					component = "image"
				}
				result = append(result, itemPrice(component, amount, amount, rate, unit, unit, basis, conditions))
				return
			}
		}
		if mode == "token" {
			for _, key := range subPriceFields {
				if key == "per_request_price" {
					continue
				}
				if amount := num(row, key); amount != nil {
					result = append(result, itemPrice(strings.TrimSuffix(key, "_price"), amount, scale(amount, 1e6), rate, "station_USD/token", "station_USD/million_tokens", basis, conditions))
				}
			}
		}
	}
	if len(array(p["intervals"])) == 0 || !intervalsEnabled && mode == "token" {
		add(p, nil)
		return result
	}
	if intervalsEnabled || mode != "token" {
		for _, v := range array(p["intervals"]) {
			row := record(v)
			condition := priceRecord{}
			for _, key := range []string{"min_tokens", "max_tokens", "tier_label", "input_multiplier", "output_multiplier", "cache_write_multiplier", "cache_read_multiplier"} {
				if v, ok := row[key]; ok {
					condition[key] = v
				}
			}
			if mode == "token" {
				row = resolveSubIntervalPrices(row, p)
			}
			add(row, condition)
		}
	}
	if len(result) == 0 {
		add(p, nil)
	}
	return result
}

func channelEvidence(dir priceDirectory, target modelPrice) []priceEvidence {
	out := []priceEvidence{}
	for _, v := range array(dir.Record["channels"]) {
		channel := record(v)
		for _, v := range array(channel["platforms"]) {
			section := record(v)
			var matchedGroup priceRecord
			for _, g := range array(section["groups"]) {
				if groupMatches(record(g), target) {
					matchedGroup = record(g)
					break
				}
			}
			if matchedGroup == nil {
				continue
			}
			for _, v := range array(section["supported_models"]) {
				entry := record(v)
				if !subModelMatches(entry, target) {
					continue
				}
				p := record(entry["pricing"])
				e := evidenceFor("sub_channel_catalog", "sub_model_plaza", textValue(p["billing_mode"]), dir)
				e.Scope = "public_group"
				e.Conditions = priceRecord{"channel": channel["name"], "platform": entry["platform"]}
				e.GroupRates = priceRecord{"defaultRate": num(matchedGroup, "rate_multiplier")}
				for _, key := range []string{"subscription_type", "peak_rate_enabled", "peak_start", "peak_end", "peak_rate_multiplier"} {
					if value, ok := matchedGroup[key]; ok {
						e.Conditions[key] = value
					}
				}
				e.ModelRates = priceRecord{"intervals": p["intervals"], "reasoningEffortMultipliers": p["reasoning_effort_multipliers"]}
				copyNumbers(e.ModelRates, p, subPriceFields...)
				e.Prices = subPriceItems(p, e.BillingMode, nil, "channel_base", true)
				if len(e.Prices) > 0 || len(array(p["intervals"])) > 0 || p["reasoning_effort_multipliers"] != nil {
					e.Warnings = []string{"渠道基础价格，实际分组覆盖和用户倍率未确认"}
					out = append(out, e)
				}
			}
		}
	}
	return out
}
