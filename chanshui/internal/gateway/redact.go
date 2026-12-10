package gateway

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Redact hides upstream hosts, IPs and bare domains in error text so reports
// never reveal someone else's gateway address.
var (
	urlHost  = regexp.MustCompile(`(?i)\b(https?://)[^\s/"'<>]+`)
	bareHost = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:com|net|org|io|ai|dev|xyz|cn|co|me|app|cloud|top|cc|info|site|online|tech|pro|link|live|fun|space|store|shop|vip|work|asia|us|uk|de|jp|hk|sg|ru|fr|nl|ca|au|in|br|eu|moe|pw|tv)\b`)
	ipv4Host = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
)

// Redact replaces every host with *****.*** and keeps scheme, path and reason.
func Redact(text string) string {
	text = urlHost.ReplaceAllString(text, "${1}*****.***")
	text = bareHost.ReplaceAllString(text, "*****.***")
	return ipv4Host.ReplaceAllString(text, "*****.***")
}

func redactKey(text, key string) string {
	if key == "" {
		return text
	}
	return strings.ReplaceAll(text, key, "[密钥已隐藏]")
}

// RedactSecret masks a credential in diagnostic text, including nested JSON escapes.
func RedactSecret(text, key string) string {
	if key == "" {
		return text
	}
	text = redactKey(text, key)
	decoded := text
	for range 3 {
		if !strings.Contains(decoded, `\`) {
			break
		}
		next := decodeDiagnosticEscapes(decoded)
		if next == decoded {
			break
		}
		decoded = next
		if strings.Contains(decoded, key) {
			decoded = redactKey(decoded, key)
			text = decoded
		}
	}
	return text
}

// An error message can contain a JSON-escaped credential inside its decoded text.
func decodeDiagnosticEscapes(text string) string {
	var out strings.Builder
	for {
		prefix, _, found := strings.Cut(text, `\`)
		out.WriteString(prefix)
		if !found {
			return out.String()
		}
		text = text[len(prefix):]
		width := 2
		if len(text) > 1 && text[1] == 'u' {
			width = 6
			// Let encoding/json decode paired UTF-16 code units together.
			if len(text) >= 12 && text[6:8] == `\u` {
				if pair, ok := decodeDiagnosticEscape(text[:12]); ok {
					out.WriteString(pair)
					text = text[12:]
					continue
				}
			}
		}
		if len(text) >= width {
			if char, ok := decodeDiagnosticEscape(text[:width]); ok {
				out.WriteString(char)
				text = text[width:]
				continue
			}
		}
		out.WriteByte('\\')
		text = text[1:]
	}
}

func decodeDiagnosticEscape(escape string) (string, bool) {
	var quoted [14]byte
	quoted[0] = '"'
	copy(quoted[1:], escape)
	quoted[len(escape)+1] = '"'
	var decoded string
	err := json.Unmarshal(quoted[:len(escape)+2], &decoded)
	return decoded, err == nil
}
