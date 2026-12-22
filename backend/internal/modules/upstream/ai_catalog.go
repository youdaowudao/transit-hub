package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"transithub/backend/internal/shared/businesstime"
)

// AISiteCatalogItem is a projection of ordinary persisted site data. It never
// selects or decodes a stored session.
type AISiteCatalogItem struct {
	ID                 string               `json:"siteId"`
	Name               string               `json:"siteName,omitempty"`
	Platform           Platform             `json:"platform"`
	Status             Status               `json:"status"`
	Enabled            bool                 `json:"enabled"`
	Origin             string               `json:"origin,omitempty"`
	RechargeRate       float64              `json:"rechargeRate"`
	PriceAdapter       string               `json:"priceAdapter,omitempty"`
	Balance            *float64             `json:"balance"`
	TodayConsume       *float64             `json:"todayConsume"`
	TotalConsume       *float64             `json:"totalConsume"`
	HistoryRecharge    *float64             `json:"historyRecharge"`
	TodayConsumeDate   string               `json:"todayConsumeDate,omitempty"`
	TodayConsumeAt     *time.Time           `json:"todayConsumeAt,omitempty"`
	TodayConsumeStatus string               `json:"todayConsumeStatus,omitempty"`
	LastSyncedAt       *int64               `json:"lastSyncedAt"`
	Groups             []AIGroupCatalogItem `json:"groups"`
}
type AIGroupCatalogItem struct {
	ID                  string   `json:"groupId"`
	Name                string   `json:"groupName,omitempty"`
	Platform            *string  `json:"platform,omitempty"`
	Multiplier          *float64 `json:"multiplier"`
	DefaultMultiplier   *float64 `json:"defaultMultiplier,omitempty"`
	DedicatedMultiplier *float64 `json:"dedicatedMultiplier,omitempty"`
	ModelAvailability   string   `json:"modelAvailability,omitempty"`
	DetectedPlatforms   []string `json:"detectedPlatforms,omitempty"`
}

func aiSiteCatalogItem(site Site, date string) AISiteCatalogItem {
	m := maskUnverifiedTodayCost(site.Metrics, date)
	item := AISiteCatalogItem{ID: site.ID, Name: site.Name, Platform: site.Platform, Status: site.Status, Enabled: site.IsEnabled(), Origin: StationSiteOrigin(site.BaseURL), RechargeRate: site.RechargeRate, PriceAdapter: site.Settings.PriceAdapter, Balance: m.Balance.Value, TodayConsume: m.TodayConsume.Value, TotalConsume: m.TotalConsume.Value, HistoryRecharge: m.HistoryRecharge.Value, TodayConsumeDate: m.TodayConsumeDate, TodayConsumeAt: m.TodayConsumeAt, TodayConsumeStatus: m.TodayConsumeStatus, LastSyncedAt: site.LastSyncedAt, Groups: []AIGroupCatalogItem{}}
	if !SafeAIBusinessLabel(item.Name) {
		item.Name = ""
	}
	if !SafeAIBusinessLabel(string(item.Status)) {
		item.Status = ""
	}
	if !SafeAIBusinessLabel(item.PriceAdapter) {
		item.PriceAdapter = ""
	}
	if !SafeAIBusinessLabel(item.TodayConsumeStatus) {
		item.TodayConsumeStatus = ""
	}
	if !SafeAIBusinessLabel(item.TodayConsumeDate) {
		item.TodayConsumeDate = ""
	}
	if item.Platform != PlatformSub2API && item.Platform != PlatformNewAPI {
		item.Platform = ""
	}
	for _, group := range m.Groups {
		if !SafeAIBusinessLabel(group.ID) && !SafeAIBusinessID(group.ID) {
			continue
		}
		g := AIGroupCatalogItem{ID: group.ID, Name: group.Name, Multiplier: group.Multiplier, DefaultMultiplier: group.DefaultMultiplier, DedicatedMultiplier: group.DedicatedMultiplier}
		if !SafeAIBusinessLabel(g.Name) {
			g.Name = ""
		}
		if group.Platform != nil && SafeAIBusinessLabel(*group.Platform) {
			g.Platform = group.Platform
		}
		if group.ModelAvailability == "available" || group.ModelAvailability == "unavailable" {
			g.ModelAvailability = group.ModelAvailability
		}
		for _, platform := range group.DetectedPlatforms {
			if SafeAIBusinessLabel(platform) {
				g.DetectedPlatforms = append(g.DetectedPlatforms, platform)
			}
		}
		item.Groups = append(item.Groups, g)
	}
	return item
}

func (r *Repository) AISiteCatalog(ctx context.Context, user, workspace, date string) ([]AISiteCatalogItem, error) {
	rows, err := r.db.Query(ctx, `SELECT id,name,platform,status,COALESCE(enabled,true),base_url,recharge_rate,COALESCE(settings->>'priceAdapter',''),metrics,last_synced_at FROM upstream_sites WHERE user_id=$1 AND admin_account_id=$2 ORDER BY name,id`, user, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AISiteCatalogItem{}
	for rows.Next() {
		var site Site
		var enabled bool
		var raw []byte
		if err := rows.Scan(&site.ID, &site.Name, &site.Platform, &site.Status, &enabled, &site.BaseURL, &site.RechargeRate, &site.Settings.PriceAdapter, &raw, &site.LastSyncedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &site.Metrics); err != nil {
			return nil, err
		}
		if !SafeAIBusinessID(site.ID) {
			continue
		}
		site.Enabled = &enabled
		items = append(items, aiSiteCatalogItem(site, date))
	}
	return items, rows.Err()
}

func (s *Service) AISiteCatalog(ctx context.Context, user, workspace string) ([]AISiteCatalogItem, error) {
	reader, ok := s.repository.(interface {
		AISiteCatalog(context.Context, string, string, string) ([]AISiteCatalogItem, error)
	})
	if !ok {
		return nil, errors.New("站点目录不可用")
	}
	return reader.AISiteCatalog(ctx, user, workspace, s.keyUsageDate())
}

type AIKeyCatalogBinding struct {
	ConnectionID string `json:"connectionId"`
	AccountID    string `json:"accountId"`
	AccountName  string `json:"accountName,omitempty"`
	SiteID       string `json:"-"`
	KeyID        string `json:"-"`
}
type AIKeyCatalogItem struct {
	KeyID            string                `json:"keyId,omitempty"`
	KeyIDs           []string              `json:"keyIds,omitempty"`
	Name             string                `json:"name,omitempty"`
	GroupName        string                `json:"groupName,omitempty"`
	Merged           bool                  `json:"merged"`
	RawAmount        float64               `json:"rawAmount"`
	AccountingAmount float64               `json:"accountingAmount"`
	Bindings         []AIKeyCatalogBinding `json:"bindings,omitempty"`
}
type AIKeyCatalogSite struct {
	SiteID      string             `json:"siteId"`
	Status      string             `json:"status"`
	Date        string             `json:"date,omitempty"`
	CollectedAt *time.Time         `json:"collectedAt,omitempty"`
	Items       []AIKeyCatalogItem `json:"items"`
}

func (r *Repository) AIKeyCatalogBindings(ctx context.Context, user, workspace string, sites []string) ([]AIKeyCatalogBinding, error) {
	rows, err := r.db.Query(ctx, `SELECT id,admin_account_id,admin_account_name,upstream_site_id,upstream_key_id FROM real_connections WHERE user_id=$1 AND workspace_admin_account_id=$2 AND upstream_site_id=ANY($3) AND (status='' OR status='active') ORDER BY id`, user, workspace, sites)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []AIKeyCatalogBinding
	for rows.Next() {
		var row AIKeyCatalogBinding
		if err := rows.Scan(&row.ConnectionID, &row.AccountID, &row.AccountName, &row.SiteID, &row.KeyID); err != nil {
			return nil, err
		}
		if !SafeAIBusinessID(row.ConnectionID) || !SafeAIBusinessID(row.AccountID) {
			continue
		}
		if !SafeAIBusinessLabel(row.AccountName) {
			row.AccountName = ""
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Service) AIKeyCatalog(ctx context.Context, user, workspace string, sites []AISiteCatalogItem) ([]AIKeyCatalogSite, error) {
	reader, ok := s.repository.(interface {
		AIKeyCatalogBindings(context.Context, string, string, []string) ([]AIKeyCatalogBinding, error)
	})
	if !ok {
		return nil, errors.New("Key 业务目录不可用")
	}
	ids := []string{}
	for _, site := range sites {
		if site.Enabled {
			ids = append(ids, site.ID)
		}
	}
	bindings, err := reader.AIKeyCatalogBindings(ctx, user, workspace, ids)
	if err != nil {
		return nil, err
	}
	byKey := map[string][]AIKeyCatalogBinding{}
	for _, row := range bindings {
		byKey[row.SiteID+"\x00"+row.KeyID] = append(byKey[row.SiteID+"\x00"+row.KeyID], row)
	}
	result := []AIKeyCatalogSite{}
	store := s.keyUsageStore()
	for _, site := range sites {
		part := AIKeyCatalogSite{SiteID: site.ID, Status: "no_data", Items: []AIKeyCatalogItem{}}
		if !site.Enabled {
			part.Status = "disabled"
			result = append(result, part)
			continue
		}
		if store == nil || site.Status == StatusConnecting {
			result = append(result, part)
			continue
		}
		snapshot, err := store.GetKeyUsageSnapshot(ctx, site.ID)
		if err != nil {
			return nil, err
		}
		if snapshot == nil || !snapshot.Complete || snapshot.BusinessDate != s.keyUsageDate() || snapshot.Timezone != businesstime.Timezone {
			result = append(result, part)
			continue
		}
		part.Status = "ok"
		part.Date = snapshot.BusinessDate
		part.CollectedAt = &snapshot.CollectedAt
		if snapshot.FailureAt != nil {
			part.Status = "retained"
		}
		for _, stat := range snapshot.Items {
			row := AIKeyCatalogItem{Merged: stat.Merged, RawAmount: stat.TodayAmount, AccountingAmount: stat.TodayAmount * site.RechargeRate}
			if !finiteNonnegative(row.RawAmount) || !finiteNonnegative(row.AccountingAmount) {
				continue
			}
			for _, id := range billingKeyIDs(stat) {
				if billingPositiveID(id) == "" {
					continue
				}
				row.KeyIDs = append(row.KeyIDs, id)
				row.Bindings = append(row.Bindings, byKey[site.ID+"\x00"+id]...)
			}
			if billingPositiveID(stat.KeyID) != "" {
				row.KeyID = stat.KeyID
			}
			if len(row.KeyIDs) == 0 && row.KeyID == "" {
				continue
			}
			bindingID := ""
			if len(row.Bindings) == 1 {
				bindingID = row.Bindings[0].ConnectionID
			}
			if SafeAIKeyBusinessName(stat.KeyName, bindingID) {
				row.Name = stat.KeyName
			}
			if SafeAIBusinessLabel(stat.GroupName) {
				row.GroupName = stat.GroupName
			}
			part.Items = append(part.Items, row)
		}
		result = append(result, part)
	}
	return result, nil
}

type AICostDailyItem struct {
	SiteID       string     `json:"siteId"`
	Date         string     `json:"date"`
	RawCost      *float64   `json:"rawCost"`
	RechargeRate *float64   `json:"rechargeRate"`
	AdjustedCost *float64   `json:"adjustedCost"`
	Status       string     `json:"status"`
	Source       string     `json:"source"`
	ObservedAt   *time.Time `json:"observedAt"`
}

func (r *Repository) AICostDaily(ctx context.Context, user, workspace string, ids []string, start, end string) ([]AICostDailyItem, error) {
	rows, err := r.db.Query(ctx, `SELECT site_id,date::text,raw_cost,recharge_rate,adjusted_cost,status,source,observed_at FROM upstream_site_daily_costs WHERE user_id=$1 AND admin_account_id=$2 AND site_id=ANY($3) AND date BETWEEN $4::date AND $5::date ORDER BY date DESC,site_id`, user, workspace, ids, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []AICostDailyItem{}
	for rows.Next() {
		var row AICostDailyItem
		if err := rows.Scan(&row.SiteID, &row.Date, &row.RawCost, &row.RechargeRate, &row.AdjustedCost, &row.Status, &row.Source, &row.ObservedAt); err != nil {
			return nil, err
		}
		if !SafeAIBusinessID(row.SiteID) {
			continue
		}
		if !SafeAIBusinessLabel(row.Status) {
			row.Status = ""
		}
		if !SafeAIBusinessLabel(row.Source) {
			row.Source = ""
		}
		result = append(result, row)
	}
	return result, rows.Err()
}
func (s *Service) AICostDaily(ctx context.Context, user, workspace string, ids []string, start, end string) ([]AICostDailyItem, error) {
	reader, ok := s.repository.(interface {
		AICostDaily(context.Context, string, string, []string, string, string) ([]AICostDailyItem, error)
	})
	if !ok {
		return nil, errors.New("历史费用目录不可用")
	}
	if len(ids) == 0 || strings.TrimSpace(start) == "" || strings.TrimSpace(end) == "" {
		return nil, errors.New("请指定站点和日期")
	}
	return reader.AICostDaily(ctx, user, workspace, ids, start, end)
}
