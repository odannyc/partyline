package main

import (
	"context"
	"testing"
	"time"

	"github.com/odannyc/partyline/config"
	"github.com/odannyc/partyline/partyline/models"
)

// cutoffRecorder is a SessionStore double that records the presence cutoff the
// service passes to ListPresentMembers, so the test can observe the configured
// timeout through the public PresenceService API.
type cutoffRecorder struct {
	scaffoldStore
	cutoff time.Time
}

func (c *cutoffRecorder) ListPresentMembers(_ context.Context, _ models.HomeNumber, cutoff time.Time) ([]models.Member, error) {
	c.cutoff = cutoff
	return nil, nil
}

// TestNewPresenceServiceAppliesConfiguredTimeout asserts the composition root
// wires PARTYLINE_PRESENCE_TIMEOUT (cfg.PresenceTimeout) into the presence
// service: "who's home" counts sessions whose heartbeat is within that window,
// so the cutoff is now minus the configured timeout.
func TestNewPresenceServiceAppliesConfiguredTimeout(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
	}{
		{name: "short timeout", timeout: 7 * time.Second},
		{name: "long timeout", timeout: 3 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &cutoffRecorder{}
			presence := newPresenceService(rec, config.Config{PresenceTimeout: tt.timeout})

			before := time.Now()
			if _, err := presence.WhosHome(context.Background(), models.HomeNumber(10001)); err != nil {
				t.Fatalf("WhosHome() error = %v", err)
			}
			after := time.Now()

			lo, hi := before.Add(-tt.timeout), after.Add(-tt.timeout)
			if rec.cutoff.Before(lo) || rec.cutoff.After(hi) {
				t.Fatalf("cutoff = %v, want within [%v, %v] (now - %v)", rec.cutoff, lo, hi, tt.timeout)
			}
		})
	}
}
