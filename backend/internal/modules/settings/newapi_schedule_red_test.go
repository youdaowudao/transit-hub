package settings

import "testing"

func TestNewAPIGroupScheduleIndependent(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		enabled bool
		at      string
		invalid bool
	}{
		{``, true, "05:30", false},
		{`{"enabled":true,"time":"23:50"}`, true, "23:50", false},
		{`{"enabled":false,"time":"00:00"}`, false, "00:00", false},
		{`{"enabled":true,"time":"24:00"}`, false, "", true},
		{`null`, false, "", true},
	} {
		c, problem := decodeNewAPIGroupRegistrationConfig([]byte(tc.raw))
		if (problem != "") != tc.invalid || c.Enabled != tc.enabled || (!tc.invalid && c.Time != tc.at) {
			t.Errorf("decode %s = %+v (%s)", tc.raw, c, problem)
		}
	}
}
