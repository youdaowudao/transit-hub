package questions

import (
	"regexp"
	"strings"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

// AstraVideo is an opt-in report item, outside the editable catalogue.
const AstraVideo = "astra_video"
const AstraVideoRevision = 1

var astraVideoModel = regexp.MustCompile(`^gpt-6\.3-astra(?:-(?:none|minimal|low|medium|high|xhigh))?$`)

// AppliesToModel covers checks that can be excluded before making a request.
// Capability decisions that depend on the upstream response remain in the probe.
func AppliesToModel(def Definition, model string) bool {
	if def.Judge.Type == ModelIdentityJudge {
		return ModelIdentityApplies(model)
	}
	switch def.Kind {
	case AstraVideo:
		name := strings.ToLower(strings.TrimSpace(model))
		return astraVideoModel.MatchString(name[strings.LastIndexByte(name, '/')+1:])
	case "thinking", "claude_deep", "cache_force":
		return gateway.IsClaude(model)
	case "deepseek_official":
		return gateway.IsDeepSeek(model)
	case "gpt_official":
		return gateway.IsGPTCacheModel(model)
	case "kimi_kvv":
		return gateway.IsKimi(model)
	default:
		return true
	}
}
