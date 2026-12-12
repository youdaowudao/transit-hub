package upstream

// NewAPIGroupRegistrationSummary is independent of inventory presence and
// multiplier refresh results. It carries only a safe, request-local report.
type NewAPIGroupRegistrationSummary struct {
	Updated     int                            `json:"updated"`
	Unchanged   int                            `json:"unchanged"`
	Unconfirmed int                            `json:"unconfirmed"`
	Issues      []NewAPIGroupRegistrationIssue `json:"issues,omitempty"`
}

type NewAPIGroupRegistrationIssue struct {
	AccountID   string `json:"accountId,omitempty"`
	AccountName string `json:"accountName,omitempty"`
	Detail      string `json:"detail"`
	Next        string `json:"next"`
}

func (s *NewAPIGroupRegistrationSummary) Clone() *NewAPIGroupRegistrationSummary {
	if s == nil {
		return nil
	}
	out := *s
	out.Issues = append([]NewAPIGroupRegistrationIssue(nil), s.Issues...)
	return &out
}

// ScheduledSummary retains only the counts and first safe explanation. Account
// identifiers and names belong to the current interactive check, not Redis.
func (s *NewAPIGroupRegistrationSummary) ScheduledSummary() *NewAPIGroupRegistrationSummary {
	if s == nil {
		return nil
	}
	out := *s
	out.Issues = nil
	if s.Unconfirmed > 0 && len(s.Issues) > 0 {
		out.Issues = []NewAPIGroupRegistrationIssue{{Detail: s.Issues[0].Detail, Next: s.Issues[0].Next}}
	}
	return &out
}
