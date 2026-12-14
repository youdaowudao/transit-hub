package deepseekcheck

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type v15DeepSeekFixture struct {
	calls  atomic.Int32
	reason string
}

func (f *v15DeepSeekFixture) PostChatRaw(ctx context.Context, _ string, _ map[string]any, _ int) (RawResponse, error) {
	return gateway.RetryRawRequest(ctx, false, func(ctx context.Context) (RawResponse, int, error) {
		gateway.RecordLogicalAttempt(ctx)
		f.calls.Add(1)
		return RawResponse{Status: 400, Err: f.reason, Body: []byte(f.reason)}, 400, nil
	}, func(res RawResponse) string { return res.Err })
}

func TestHubV15DeepSeekRejectionEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, fault := range []bool{false, true} {
			c := &v15DeepSeekFixture{reason: "invalid temperature, top_p, invalid n, max_tokens"}
			want := int32(4)
			if fault {
				c.reason = "upstream_error"
				want = 16
			}
			got, _ := runParamStrictness(gateway.WithHubV15RetryPolicy(t.Context(), 3, nil), c, "deepseek", 1)
			if c.calls.Load() != want || got.Pass == fault || got.Skipped != fault || strings.Contains(got.Detail, "第4次") != fault {
				t.Fatal(got, c.calls.Load())
			}
		}
	})
}
