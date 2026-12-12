package my_sites

import (
	"context"
	"errors"
	"net/http"
	"reflect"

	"transithub/backend/internal/modules/upstream"
)

func mappingConflict(detail string) error {
	return &scopedRequestError{Status: http.StatusConflict, Message: ErrorMappingConflict, Detail: detail, Next: "请刷新后核对主站分组和已保存的配置原名"}
}

// Sub2API 的规范键只用于发现冲突。没有同键项时，单条保存仍可新增。
func resolveMapping(mappings []GroupMapping, name string, exact bool) (int, error) {
	key := normalizedOwnGroupKey(name)
	index := -1
	for i, m := range mappings {
		if normalizedOwnGroupKey(m.OwnGroup) != key {
			continue
		}
		if !exact {
			return i, nil
		}
		if index >= 0 || m.OwnGroup != name || key == "" {
			return -1, mappingConflict("调价配置有重名或与指定的原名不一致，未更新配置")
		}
		index = i
	}
	return index, nil
}

func mappingToRemove(state *State, name string) (int, error) {
	if state.Session.Platform != upstream.PlatformSub2API {
		return resolveMapping(state.Mappings, name, false)
	}
	key, index := normalizedOwnGroupKey(name), -1
	remaining, enabled := 0, false
	for i, m := range state.Mappings {
		if m.OwnGroup == name {
			if index >= 0 {
				return -1, mappingConflict("有多份完全同名的配置，没有删除")
			}
			index = i
		} else if normalizedOwnGroupKey(m.OwnGroup) == key {
			remaining++
			enabled = m.EnableAutoPricing
		}
	}
	if index < 0 {
		return -1, mappingConflict("已找不到指定原名的配置，本次没有删除")
	}
	if remaining == 1 && enabled {
		return -1, mappingConflict("清理后有旧策略可能恢复改价，本次不删除，请先核对自动调价")
	}
	return index, nil
}

// 只索引本次已经取回的主站清单。同键重复用 nil 标记，与不存在分开处理。
func pricingGroupLookup(groups []upstream.AdminGroupInfo, exact bool) func(string) (*upstream.AdminGroupInfo, error) {
	byName := make(map[string]*upstream.AdminGroupInfo, len(groups))
	for i := range groups {
		key := groups[i].Name
		if exact {
			key = normalizedOwnGroupKey(key)
			if _, exists := byName[key]; exists {
				byName[key] = nil
				continue
			}
		}
		byName[key] = &groups[i]
	}
	return func(name string) (*upstream.AdminGroupInfo, error) {
		if !exact {
			return byName[name], nil
		}
		group, exists := byName[normalizedOwnGroupKey(name)]
		if exists && (group == nil || group.Name != name) {
			return nil, mappingConflict("主站有同名分组或与配置原名不一致，本次没有改价")
		}
		return group, nil
	}
}

func updateCachedGroupRate(state *State, name string, rate float64) {
	key, index := normalizedOwnGroupKey(name), -1
	for i, g := range state.OwnGroups {
		if normalizedOwnGroupKey(g.Name) != key {
			continue
		}
		if state.Session.Platform != upstream.PlatformSub2API {
			state.OwnGroups[i].Multiplier = rate
			return
		}
		if index >= 0 || g.Name != name {
			return
		}
		index = i
	}
	if index >= 0 {
		state.OwnGroups[index].Multiplier = rate
	}
}

func pricingRecordFailure(err error) *scopedRequestError {
	reason := safeLocalStorageCause(err)
	var conflict *scopedRequestError
	if errors.As(err, &conflict) {
		reason = conflict.Detail
	} else if errors.Is(err, requestError(ErrorRequest)) {
		reason = "未找到原来的调价配置"
	}
	return &scopedRequestError{Status: http.StatusInternalServerError, Message: ErrorPricingRecordFailed, Detail: "主站已改价，但运行记录保存失败，" + reason, Next: "请核对主站当前售价，不要重复运行", Cause: err}
}

// 刷新在事务外完成。只替换发起刷新时的同一份登录资料，沿用锁内最新配置。
func (s *Service) mergeRefreshedSession(ctx context.Context, original *State, refreshed upstream.Session) (*State, error) {
	if original.Session.Platform != upstream.PlatformSub2API {
		if original.Session.AccessToken == refreshed.AccessToken && original.Session.RefreshToken == refreshed.RefreshToken && original.Session.Cookie == refreshed.Cookie {
			return original, nil
		}
		original.Session = refreshed
		return original, s.repository.Save(ctx, *original)
	}
	if reflect.DeepEqual(original.Session, refreshed) {
		return original, nil
	}
	latest, err := s.mutateState(ctx, original.UserID, original.AdminAccountID, func(current *State) error {
		if current.UserID != original.UserID || current.AdminAccountID != original.AdminAccountID || current.BaseURL != original.BaseURL || current.Email != original.Email || !reflect.DeepEqual(current.Session, original.Session) {
			return &scopedRequestError{Status: http.StatusConflict, Message: "登录资料刷新未完成，本次未继续执行，请重新加载后核对。", Detail: "主站登录资料已变化，已放弃这次刷新结果"}
		}
		current.Session = refreshed
		return nil
	})
	if err == nil && latest != nil {
		return latest, nil
	}
	var conflict *scopedRequestError
	if errors.As(err, &conflict) {
		return nil, conflict
	}
	reason := "登录资料已不存在"
	if err != nil {
		reason = safeLocalStorageCause(err)
	}
	return nil, &scopedRequestError{Status: http.StatusInternalServerError, Message: "登录资料刷新未完成，本次未继续执行，请重新加载后核对。", Detail: reason, Cause: err}
}
