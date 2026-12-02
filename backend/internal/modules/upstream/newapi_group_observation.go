package upstream

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Sub2APIAccountGroupObservation holds only eligible identity and group fields
// from the existing account-list response, for internal conditional writes.
type Sub2APIAccountGroupObservation struct {
	AccountID, Platform, BaseURL, Group string `json:"-"`
	GroupPresent                        bool   `json:"-"`
}

// ValidNewAPIGroupValue distinguishes an explicitly empty group from an
// ambiguous or invalid string. Non-empty groups keep their exact spelling.
func ValidNewAPIGroupValue(value string) bool {
	return validGroupObservationText(value) && (value == "" || strings.TrimSpace(value) != "")
}

func validGroupObservationText(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsRune(value, utf8.RuneError) &&
		strings.IndexFunc(value, unicode.IsControl) < 0
}

// Decode a single raw JSON document with exact number spelling and unique
// object keys at every depth. The tree is transient within the projection;
// it is never stored in a response, snapshot, or error.
func strictGroupObservationJSON(data []byte) (any, bool) {
	if !utf8.Valid(data) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, ok := readGroupObservationJSON(decoder, 0)
	if !ok {
		return nil, false
	}
	_, err := decoder.Token()
	return value, err == io.EOF
}

func readGroupObservationJSON(decoder *json.Decoder, depth int) (any, bool) {
	if depth > 10000 {
		return nil, false
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, false
	}
	switch token {
	case json.Delim('{'):
		object := map[string]any{}
		for decoder.More() {
			rawKey, err := decoder.Token()
			key, ok := rawKey.(string)
			if err != nil || !ok {
				return nil, false
			}
			if _, duplicate := object[key]; duplicate {
				return nil, false
			}
			value, ok := readGroupObservationJSON(decoder, depth+1)
			if !ok {
				return nil, false
			}
			object[key] = value
		}
		end, err := decoder.Token()
		return object, err == nil && end == json.Delim('}')
	case json.Delim('['):
		array := []any{}
		for decoder.More() {
			value, ok := readGroupObservationJSON(decoder, depth+1)
			if !ok {
				return nil, false
			}
			array = append(array, value)
		}
		end, err := decoder.Token()
		return array, err == nil && end == json.Delim(']')
	case json.Delim('}'), json.Delim(']'):
		return nil, false
	default:
		return token, true
	}
}

// A missing/null extra is unregistered, but a malformed value is not evidence.
func strictNewAPIRegisteredGroup(record map[string]any) (group string, present, valid bool) {
	raw := record["extra"]
	if raw == nil {
		return "", false, true
	}
	extra, ok := raw.(map[string]any)
	if !ok {
		return "", false, false
	}
	value, present := extra["upstream_newapi_group"]
	if !present {
		return "", false, true
	}
	group, ok = value.(string)
	return group, true, ok && group != "auto" && ValidNewAPIGroupValue(group)
}

func parseSub2APIAccountGroupObservation(record map[string]any, id string) (Sub2APIAccountGroupObservation, bool) {
	observation := Sub2APIAccountGroupObservation{AccountID: id}
	if record["type"] != "apikey" {
		return observation, false
	}
	platform, ok := record["platform"].(string)
	switch platform {
	// This observation handles already-linked ordinary API Key accounts, not
	// account creation. Match Sub2API's current concrete-platform contract.
	case "openai", "anthropic", "gemini", "antigravity", "grok", "kimi", "zhipu", "deepseek", "minimax", "opencode_go", "typesafe", "command_code", "cline":
	default:
		return observation, false
	}
	if !ok {
		return observation, false
	}
	credentials, ok := record["credentials"].(map[string]any)
	if !ok {
		return observation, false
	}
	baseURL, ok := credentials["base_url"].(string)
	if !ok || strings.TrimSpace(baseURL) == "" || !validGroupObservationText(baseURL) {
		return observation, false
	}
	if name, exists := record["name"]; exists {
		if text, ok := name.(string); !ok || strings.ContainsRune(text, utf8.RuneError) {
			return observation, false
		}
	}
	group, present, valid := strictNewAPIRegisteredGroup(record)
	observation.Platform, observation.BaseURL, observation.Group, observation.GroupPresent = platform, baseURL, group, present
	return observation, valid
}

// Page observations extend the old inventory readers without changing their
// success criteria. Any page-level failure discards the whole new observation;
// an invalid account's metadata merely excludes that account.
type accountGroupInventoryObservation struct {
	accounts map[string]Sub2APIAccountGroupObservation
	seen     map[string]struct{}
	total    int
	finished bool
	pageIDs  []string
}

func newAccountGroupInventoryObservation() *accountGroupInventoryObservation {
	return &accountGroupInventoryObservation{
		accounts: make(map[string]Sub2APIAccountGroupObservation),
		seen:     make(map[string]struct{}),
		total:    -1,
	}
}

func (o *accountGroupInventoryObservation) invalidate() {
	o.accounts = nil
	o.seen = nil
	o.pageIDs = nil
}

func (o *accountGroupInventoryObservation) project(page, pageSize, maxPages int, data []byte) {
	if o.accounts == nil {
		return
	}
	o.pageIDs = nil
	payload, ok := strictGroupObservationJSON(data)
	root, rootOK := payload.(map[string]any)
	code, codeOK := strictInventoryNonnegative(root["code"])
	if !ok || !rootOK || !codeOK || code != 0 {
		o.invalidate()
		return
	}
	if success, exists := root["success"]; exists && success != true {
		o.invalidate()
		return
	}
	items, valid := sub2APIAccountPageItems(payload)
	meta, validMeta := sub2APIInventoryMetadata(payload, page, pageSize)
	total, hasTotal, totalsValid := sub2APIAccountPaginationTotal(payload)
	if !valid || !validMeta || !meta.hasTotal || !hasTotal || !totalsValid ||
		total != meta.total || meta.total > pageSize*maxPages || len(items) > pageSize ||
		(o.total >= 0 && o.total != meta.total) {
		o.invalidate()
		return
	}
	o.total = meta.total
	for _, raw := range items {
		record, ok := raw.(map[string]any)
		id, idOK := strictSub2APIInventoryID(record["id"])
		if !ok || !idOK {
			o.invalidate()
			return
		}
		if _, exists := o.seen[id]; exists {
			o.invalidate()
			return
		}
		o.seen[id] = struct{}{}
		o.pageIDs = append(o.pageIDs, id)
		if obs, valid := parseSub2APIAccountGroupObservation(record, id); valid {
			o.accounts[id] = obs
		}
	}
	finished, validPage := sub2APIInventoryPageFinished(payload, page, pageSize, len(items), len(o.seen))
	if !validPage {
		o.invalidate()
		return
	}
	o.finished = finished
}

// Check the strict page against the page used by the old reader, not against a
// second request or permissively normalized account IDs.
func (o *accountGroupInventoryObservation) confirm(items []any, finished bool) {
	if o.accounts == nil {
		return
	}
	if len(items) != len(o.pageIDs) || o.finished != finished {
		o.invalidate()
		return
	}
	for i, item := range items {
		record, _ := item.(map[string]any)
		id, ok := strictSub2APIInventoryID(record["id"])
		if !ok || id != o.pageIDs[i] {
			o.invalidate()
			return
		}
	}
}

type newAPITokenGroupObservation struct {
	groups  map[string]string
	seen    map[string]struct{}
	pageIDs []string
	valid   bool
}

func newTokenGroupObservation() *newAPITokenGroupObservation {
	return &newAPITokenGroupObservation{
		groups: make(map[string]string),
		seen:   make(map[string]struct{}),
		valid:  true,
	}
}

func (o *newAPITokenGroupObservation) project(data []byte) {
	if !o.valid {
		return
	}
	o.pageIDs = nil
	payload, valid := strictGroupObservationJSON(data)
	if !valid || !strictImportNewAPISuccess(payload) {
		o.valid = false
		return
	}
	items, valid := sub2APIAccountPageItems(payload)
	if !valid {
		o.valid = false
		return
	}
	for _, item := range items {
		record, ok := item.(map[string]any)
		id, idOK := strictSub2APIInventoryID(record["id"])
		if !ok || !idOK {
			o.valid = false
			return
		}
		if _, duplicate := o.seen[id]; duplicate {
			o.valid = false
			return
		}
		o.seen[id] = struct{}{}
		o.pageIDs = append(o.pageIDs, id)
		group, ok := record["group"].(string)
		if !ok || !ValidNewAPIGroupValue(group) {
			continue
		}
		if name, exists := record["name"]; exists {
			if text, ok := name.(string); !ok || strings.ContainsRune(text, utf8.RuneError) {
				continue
			}
		}
		o.groups[id] = group
	}
}

func (o *newAPITokenGroupObservation) confirm(items []any) {
	if !o.valid {
		return
	}
	if len(items) != len(o.pageIDs) {
		o.valid = false
		return
	}
	for i, item := range items {
		record, ok := item.(map[string]any)
		if !ok || groupID2(record) != o.pageIDs[i] {
			o.valid = false
			return
		}
	}
}
