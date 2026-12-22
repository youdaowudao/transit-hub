package ai_call

import (
	"context"
	"transithub/backend/internal/modules/upstream"
)

type stationPerformanceReader interface {
	ReadAIStationPerformance(context.Context, string, string, upstream.StationPerformanceTarget, func(context.Context) bool, *upstream.AIReadSlots) upstream.StationPerformance
}
