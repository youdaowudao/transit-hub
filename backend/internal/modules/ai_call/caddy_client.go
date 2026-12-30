package ai_call

import (
	"regexp"
	"sort"
	"strings"
	"transithub/backend/internal/modules/upstream"
)

// Never enumerate incoming headers. Only corroborate explicit business
// identifiers, independently of auth headers, cookies or the raw turn state.
const caddyConversationHeaders = "session-id session_id conversation_id x-session-affinity x-session-id x-opencode-session x-conversation-id x-claude-code-session-id x-grok-conv-id"
const caddyThreadHeaders = "thread-id thread_id x-codex-parent-thread-id x-codex-window-id x-client-request-id"
const caddyProtocolSignals = "x-codex-exclude x-codex-turn-metadata x-codex-beta-features openai-beta x-codex-subagent x-codex-turn-state"
const clientBuildFields = "originator version x-stainless-lang x-stainless-package-version x-stainless-os x-stainless-arch x-stainless-runtime x-stainless-runtime-version x-stainless-retry-count"

func knownClientAttribute(name, v string) bool {
	switch name {
	case "originator":
		return upstream.AIClientProduct(v) || mainHas("codex_cli_rs codex_app_server codex_desktop codex_vscode codex_exec codex-tui codex-mcp codex_sdk_ts codex_sdk_py claude-code opencode", v)
	case "version", "client_version", "x-stainless-package-version", "x-stainless-runtime-version":
		return upstream.AIClientVersion(v)
	case "x-stainless-lang", "x-stainless-runtime":
		return mainHas("go golang js javascript typescript python java kotlin scala dotnet csharp ruby rust node nodejs deno bun edge browser jvm php unknown", strings.ToLower(v))
	case "x-stainless-os", "x-stainless-arch":
		return upstream.AIClientPlatform(v)
	case "x-stainless-retry-count":
		return len(v) <= 3 && v != "" && strings.Trim(v, "0123456789") == ""
	}
	return false
}

// Some log writers emit differently cased copies. Never merge hyphen and
// underscore forms or invent an order across separate JSON keys.
func clientHeaderValues(headers mainObject) map[string][]any {
	selected := make(map[string][]any)
	names := []string{}
	for k := range headers {
		if mainHas(caddyConversationHeaders+" "+caddyThreadHeaders+" "+caddyProtocolSignals+" "+clientBuildFields+" user-agent sec-websocket-extensions", strings.ToLower(k)) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	for _, key := range names {
		name := strings.ToLower(key)
		list, ok := headers[key].([]any)
		if !ok {
			list = []any{headers[key]}
		}
		selected[name] = append(selected[name], list...)
	}
	return selected
}

var businessCorrelation = regexp.MustCompile(`^(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9A-HJKMNP-TV-Z]{26}|[a-zA-Z]{1,16}[-_:][0-9]{1,16})$`)

func clientBusinessID(v string) bool {
	return businessCorrelation.MatchString(v) && mainSessionID(v)
}

// Present-but-unusable observations are distinct from an unrecorded field.
// Evidence from request.headers never populates a gateway or billing ID.
func caddyClientSignals(out mainObject, raw any) {
	headers, ok := raw.(mainObject)
	if !ok {
		out["client_headers_state"] = "not_observed"
		return
	}
	fields := clientHeaderValues(headers)
	evidence := mainObject{}
	if _, observed := fields["user-agent"]; !observed {
		evidence["user-agent"] = mainObject{"state": "not_observed", "count": 0}
	}
	business := map[string]string{}
	for name, entries := range fields {
		info := mainObject{"count": len(entries)}
		evidence[name] = info
		if mainHas(caddyProtocolSignals, name) {
			continue
		}
		values := []any{}
		for _, entry := range entries {
			if name == "user-agent" {
				projected := mainObject{}
				upstream.ProjectAIClient(projected, mainObject{"user_agent": entry}, "user_agent")
				state := projected["user_agent_state"]
				if state == nil {
					state = "observed"
				}
				if len(entries) == 1 {
					info["state"] = state
				} else {
					info["state"] = "multiple"
					states, _ := info["states"].([]any)
					info["states"] = append(states, state)
				}
				if safe, ok := projected["user_agent"].(string); ok && safe != "" {
					values = append(values, safe)
				}
				if state == "filtered" {
					info["filtered"] = true
				}
				continue
			}
			v, valid := entry.(string)
			if !valid || !plainReadText(v, 2048) {
				continue
			}
			switch {
			case mainHas(clientBuildFields, name):
				if knownClientAttribute(name, v) {
					values = append(values, v)
				}
			case name == "sec-websocket-extensions":
				for _, ext := range strings.Split(v, ",") {
					token, _, _ := strings.Cut(ext, ";")
					if strings.EqualFold(strings.TrimSpace(token), "permessage-deflate") {
						info["permessage_deflate"] = true
					}
				}
				continue
			case clientBusinessID(v):
				if len(entries) == 1 {
					business[name] = v
				}
			}
		}
		if name == "sec-websocket-extensions" {
			continue
		}
		if mainHas(caddyConversationHeaders+" "+caddyThreadHeaders, name) {
			if len(entries) > 1 {
				info["state"] = "multiple"
			} else if business[name] != "" {
				info["state"] = "business_id"
			} else {
				info["state"] = "unverified"
			}
			continue
		}
		if len(values) > 0 {
			info["values"] = values
		}
		if name != "user-agent" && len(values) < len(entries) {
			info["filtered"] = true
		}
	}
	// Give relation evidence without exposing unverified raw identifiers.
	for _, pair := range [][2]string{{"session-id", "session_id"}, {"session-id", "conversation_id"}, {"session_id", "conversation_id"}, {"thread-id", "thread_id"}, {"thread-id", "x-client-request-id"}, {"thread-id", "session-id"}, {"thread-id", "session_id"}, {"thread-id", "x-codex-window-id"}} {
		left, right := business[pair[0]], business[pair[1]]
		if left != "" && right != "" {
			evidence[pair[0]+"_vs_"+pair[1]] = mainObject{"same_value": left == right}
		}
	}
	out["client_headers"] = evidence
	out["client_headers_source"] = "caddy.request.headers"
}
