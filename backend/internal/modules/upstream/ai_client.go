package upstream

import (
	"regexp"
	"strings"

	"unicode/utf8"
)

// Only the dedicated client fields use this grammar. In particular, a slash
// doesn't turn an arbitrary opaque string or URL into a product/version.
const aiReleasePattern = `[0-9]{1,10}(?:\.[0-9]{1,10}){0,4}(?:[-.](?:alpha|beta|rc|preview|dev|canary|nightly|insider|stable|pre|build)[0-9]{0,4}(?:[.-][0-9]{1,10}){0,4})?(?:\+[0-9]{1,10})?`

var aiRelease = regexp.MustCompile(`(?i)^v?` + aiReleasePattern + `$`)
var aiProduct = regexp.MustCompile(`(?i)^(?:codex(?:[-_.](?:cli|rs|tui|desktop|app|vscode|exec|app.server)){0,3}|desktop|codex|openai|openai[-_.](?:node|python|go|java|dotnet|rust|sdk|js)|claude(?:[-_.](?:cli|code|desktop|ai|sdk)){0,2}|anthropic|anthropic[-_.](?:sdk|typescript|python)|go-http-client|python-(?:requests|urllib3|httpx|aiohttp)|httpx|httpcore|requests|node-fetch|undici|axios|curl|wget|okhttp|postmanruntime|insomnia|opencode|opencode-cli|kilo-code|kilocode|continue|cline|roo-code|codebuddy|cursor|windsurf|electron|vscode|visualstudiocode|code|zed|jetbrains|gemini-cli|aider|cc-switch|claude-code-router|cherry-studio|lobechat|litellm|new-api|one-api|sub2api|cli-proxy-api|openwebui|open-webui|ollama|mozilla|applewebkit|gecko|chrome|safari|edg|firefox|version|mobile|brave|chromium|webkit|opr|android|dalvik|darwin|cfnetwork|linux|ubuntu|macos|windows|windows_terminal|windowsterminal|apple_terminal|alacritty|wezterm|iterm2?|ghostty|kitty|xterm|tmux|zsh|bash|powershell|pwsh|mintty|conhost|terminal|node|nodejs|python|java|ruby|rust|go|bun|deno|caddy|nginx|envoy)$`)
var aiPlatformWord = regexp.MustCompile(`(?i)^(?:mac|os|macos|macintosh|osx|ios|iphone|ipad|cpu|intel|macintel|apple|m[1-9]|darwin|android|linux|gnu|x11|ubuntu|debian|fedora|windows|win32|win64|wow64|nt|x64|x86|i[3-6]86|x86_64|arm64|armv[67]l|aarch64|amd64|arm|64-bit|wsl2?|pc|unknown|unix|musl|(?:x86_64|aarch64)-(?:unknown-linux-(?:gnu|musl)|apple-darwin|pc-windows-msvc)|like|gecko|khtml,?|compatible|build|sdk|external,?|cli|app|server|desktop|code|webview|electron|vscode|en[-_]us|zh[-_]cn|[0-9]{1,5}(?:_[0-9]{1,5}){1,3})$`)

func AIClientVersion(v string) bool  { return len(v) <= 64 && aiRelease.MatchString(v) }
func AIClientProduct(v string) bool  { return aiProduct.MatchString(v) }
func AIClientPlatform(v string) bool { return aiPlatformWord.MatchString(v) }

// Keep the original separators and casing. Comments and product lists are
// parsed as untrusted input, including the text following a valid product.
func SafeAIUserAgent(raw string) string {
	if !utf8.ValidString(raw) || strings.ContainsAny(raw, "\r\n\x00") {
		return ""
	}
	value := strings.TrimSpace(raw)
	truncated := len(value) > 2048
	if truncated {
		value = value[:2048]
		if n := strings.LastIndexAny(value, " ;()"); n >= 0 {
			value = value[:n]
		} else {
			return ""
		}
	}
	// Stop at a credential marker before parsing subsequent words as products.
	clean := maskCredentials(stripInvisible(value), nil)
	if i := strings.Index(clean, maskedCredential); i >= 0 {
		clean = clean[:i]
		truncated = true
	}
	if m := aiCredentialShape.FindStringIndex(clean); m != nil {
		clean = clean[:m[0]]
		truncated = true
	}
	var out strings.Builder
	accepted := false
	redacted := false
	for len(clean) > 0 {
		n := strings.IndexAny(clean, " ();\t")
		if n < 0 {
			n = len(clean)
		}
		if n == 0 {
			out.WriteByte(clean[0])
			clean = clean[1:]
			continue
		}
		part := clean[:n]
		clean = clean[n:]
		name, version, slash := strings.Cut(part, "/")
		valid := AIClientProduct(name) && (!slash || AIClientVersion(version)) || !slash && (AIClientPlatform(part) || AIClientVersion(part))
		if !valid && slash && !AIClientProduct(name) && AIClientVersion(version) && SafeAIBusinessLabel(name) && plainClientProduct.MatchString(name) {
			valid = true
		}
		if valid {
			out.WriteString(part)
			accepted = true
			redacted = false
		} else if !redacted {
			out.WriteString("[已遮盖]")
			redacted = true
		}
	}
	if !accepted {
		return ""
	}
	if truncated {
		out.WriteString(" [已遮盖]")
	}
	return strings.TrimSpace(out.String())
}

// Unknown short names still need to be ordinary, bounded product identifiers.
var plainClientProduct = regexp.MustCompile(`^[A-Za-z][A-Za-z-]{0,14}$`)

// A business conversation id in a documented billing DTO has the same
// constraints as the session filter. Never apply this to authentication state.
var aiUsageBusinessID = regexp.MustCompile(`^(?i:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{16,64}|(?:session|sess|thread|conv|conversation|chat|turn|run|ws|request|req|response|trace|usage|team|task|local)[_.:-][0-9a-f-]{1,80}|[a-z]{1,16}[-_:][0-9]{1,16}|[0-9]{1,19})$|^[0-9A-HJKMNP-TV-Z]{26}$`)

func ValidAIUsageSessionID(id string) bool {
	return aiUsageBusinessID.MatchString(id) && !UnsafeAIQueryText(id)
}

func ProjectAIClient(out map[string]any, in map[string]any, key string) {
	value, exists := in[key]
	raw, isText := value.(string)
	switch {
	case !exists:
		out[key+"_state"] = "not_provided"
	case value == nil:
		out[key] = nil
		out[key+"_state"] = "null"
	case !isText:
		out[key+"_state"] = "invalid_type"
	case strings.TrimSpace(raw) == "":
		out[key] = ""
		out[key+"_state"] = "empty"
	default:
		safe := SafeAIUserAgent(raw)
		if safe != "" {
			out[key] = safe
		}
		if safe != strings.TrimSpace(raw) {
			out[key+"_state"] = "filtered"
		}
	}
}
