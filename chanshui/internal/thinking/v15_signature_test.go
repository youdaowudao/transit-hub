package thinking

import (
	"encoding/base64"
	"testing"
	"time"
)

func TestV15EnvelopeChecksOnlyRejectMalformedV4(t *testing.T) {
	header := append(pbInt(1, 20), pbInt(3, 2)...)
	header = append(header, pbBytes(8, []byte("thinking"))...)
	cipher := make([]byte, 600)
	for i := range cipher {
		cipher[i] = byte(0x80 + i%64)
	}
	for _, tc := range []struct {
		name      string
		hdr, data []byte
		nonce     int
		genuine   bool
	}{
		{"valid", header, cipher, 12, true},
		{"no role", pbInt(1, 20), cipher, 12, false},
		{"single byte repeated", header, make([]byte, 600), 12, false},
		{"wrong nonce", header, cipher, 16, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := pbBytes(1, tc.hdr)
			payload = append(payload, pbBytes(2, make([]byte, tc.nonce))...)
			payload = append(payload, pbBytes(3, make([]byte, 12))...)
			payload = append(payload, pbBytes(4, make([]byte, 48))...)
			payload = append(payload, pbBytes(5, tc.data)...)
			outer := append(pbInt(1, 4), pbBytes(2, payload)...)
			outer = append(outer, pbInt(3, 1)...)
			sig := base64.StdEncoding.EncodeToString(outer)
			now := time.Now()
			old := InspectSignatureWithRules(sig, now, true)
			got := InspectSignatureForProbe(sig, now, true, true)
			if !old.Authentic || got.Authentic != tc.genuine || got.Forged == tc.genuine {
				t.Fatalf("legacy=%+v V15=%+v", old, got)
			}
			if tc.genuine {
				truncated := base64.StdEncoding.EncodeToString(append(outer, 0x80))
				if got := InspectSignatureForProbe(truncated, now, true, true); got.Authentic {
					t.Fatal("truncated signature accepted")
				}
			}
		})
	}
}

type v15ProbeCaller struct{ *fakeCaller }

func (v15ProbeCaller) UseV15SignatureRules() bool { return true }
func (v15ProbeCaller) UseV12SignatureRules() bool { return true }

func TestV15TemperatureUsesActiveRejectionOnlyOnNewReport(t *testing.T) {
	for _, tc := range []struct {
		msg      string
		rejected bool
	}{
		{"This model doesn't support temperature", true},
		{"The model does not support temperature", true},
		{"unsupported temperature", true},
		{"unsupported metadata", false},
	} {
		c := &fakeCaller{first: Metrics{Status: 200}, replay: func(req CallRequest) (Metrics, error) { return Metrics{Status: 400, Err: tc.msg}, nil }}
		legacy, err := Check(t.Context(), c, "claude-opus-5-5")
		if err != nil || legacy.TemperatureRejected {
			t.Fatal(legacy, err)
		}
		cur, err := Check(t.Context(), v15ProbeCaller{c}, "claude-opus-5-5")
		if err != nil || cur.TemperatureRejected != tc.rejected {
			t.Fatal(cur, err)
		}
	}
}
