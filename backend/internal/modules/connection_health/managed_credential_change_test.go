package connection_health

import (
	"context"
	"errors"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

type credentialChangeFixture struct {
	fakePlatformGroupReader
	config                 upstream.Sub2APIImportConfiguration
	original, replacement  upstream.ProbeCredential
	writeErr, readErr      error
	reads, exports, writes int
	changed, badConfig     bool
}

func (f *credentialChangeFixture) ReadSub2APIImportConfigurationContext(ctx context.Context, s upstream.Session, id string) (upstream.Sub2APIImportConfiguration, error) {
	f.reads++
	c := f.config
	if f.reads > 1 {
		if f.readErr != nil {
			return c, f.readErr
		}
		if f.badConfig {
			c.Concurrency++
		}
	}
	return c, nil
}
func (f *credentialChangeFixture) ReadSub2APIImportAccountCredentialContext(ctx context.Context, s upstream.Session, c upstream.Sub2APIImportConfiguration) (upstream.ProbeCredential, error) {
	f.exports++
	if f.exports > 1 && f.changed {
		return f.replacement, nil
	}
	return f.original, nil
}
func (f *credentialChangeFixture) UpdateSub2APIAdminAccountCredentialContext(ctx context.Context, s upstream.Session, id, base, key string, other ...string) error {
	f.writes++
	if id != f.config.ID || base != f.replacement.BaseURL || key != f.replacement.Key || len(other) != 1 || other[0] != f.original.Key {
		return errors.New("wrong fixture target")
	}
	return f.writeErr
}

func TestManagedCredentialChangeRequiresReceiptAndExactReadback(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		changed, badConfig, blockGuard bool
		writeErr, readErr              error
		confirmed, unchanged           bool
		writes                         int
	}{
		{name: "confirmed", changed: true, confirmed: true, writes: 1},
		{name: "wrong actual credential", writes: 1},
		{name: "configured field changed", changed: true, badConfig: true, writes: 1},
		{name: "uncertain response desired readback", changed: true, writeErr: errors.New("response lost"), writes: 1},
		{name: "known rejected unchanged", writeErr: &upstream.RequestError{MessageKey: upstream.ErrorAuth, MutationOutcome: upstream.MutationConfirmedRejected}, unchanged: true, writes: 1},
		{name: "rejected but conflicting actual key", changed: true, writeErr: &upstream.RequestError{MessageKey: upstream.ErrorAuth, MutationOutcome: upstream.MutationConfirmedRejected}, writes: 1},
		{name: "readback failed", changed: true, readErr: context.DeadlineExceeded, writes: 1},
		{name: "guard blocks before send", blockGuard: true, unchanged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := schedulableActionServiceWithSurvivor(boolPointer(true), &fakeTargetSchedulableActioner{})
			f := &credentialChangeFixture{fakePlatformGroupReader: s.platformGroups.(fakePlatformGroupReader),
				config:   upstream.Sub2APIImportConfiguration{ID: "1515", Name: "existing", Type: "apikey", Platform: "openai", Priority: 4, Concurrency: 40, Groups: []upstream.Sub2APIImportGroup{{ID: "g1", Name: "original"}}, ModelMapping: map[string]string{"original": "mapped"}},
				original: upstream.ProbeCredential{BaseURL: "https://old.invalid", Key: "synthetic-old"}, replacement: upstream.ProbeCredential{BaseURL: "https://new.invalid", Key: "synthetic-new"},
				changed: tc.changed, badConfig: tc.badConfig, writeErr: tc.writeErr, readErr: tc.readErr}
			s.platformGroups = f
			got, err := s.ChangeManagedSub2APIAccountCredential(t.Context(), "user1", "ws1", upstream.Session{Platform: upstream.PlatformSub2API}, f.config, f.original, f.replacement, func(context.Context) error {
				if tc.blockGuard {
					return errors.New("source changed")
				}
				return nil
			})
			if got.Confirmed != tc.confirmed || got.OriginalUnchanged != tc.unchanged || f.writes != tc.writes || (err == nil) != tc.confirmed {
				t.Fatalf("credential change result=%v / %v, writes=%d err=%v", got.Confirmed, got.OriginalUnchanged, f.writes, err)
			}
			if got.Confirmed && (got.Configuration.Concurrency != 40 || got.Configuration.Priority != 4 || len(got.Configuration.Groups) != 1 || got.Configuration.ModelMapping["original"] != "mapped") {
				t.Fatal("unchanged configuration lost")
			}
		})
	}
}
