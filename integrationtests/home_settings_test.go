//go:build docker

package integrationtests

import (
	"net/http"
	"strconv"
	"testing"
)

// TestHomeSettingsRenameAndRekey covers PR-H4 over the public surface against
// the real Postgres store: a rename is echoed and shows up on session restore;
// a rekey with the wrong current key is 401; a correct rekey is 204, after
// which the old key no longer logs in and the new one does; and the home's
// other login session is revoked while the caller's session keeps working.
func TestHomeSettingsRenameAndRekey(t *testing.T) {
	requireServer(t)

	h, caller := createHomeAutoLogin(t)
	other := loginHome(t, h, "housemate")
	homePath := "/api/homes/" + strconv.Itoa(h.HomeNumber)

	type sessionView struct {
		HomeNumber int    `json:"homeNumber"`
		HomeName   string `json:"homeName"`
	}

	// Rename: the response carries the trimmed name and session restore shows it.
	var renamed struct {
		HomeNumber int    `json:"homeNumber"`
		HomeName   string `json:"homeName"`
	}
	caller.doJSON(http.MethodPatch, homePath, map[string]any{"name": "  The Review House  "}, http.StatusOK, &renamed)
	if renamed.HomeNumber != h.HomeNumber || renamed.HomeName != "The Review House" {
		t.Fatalf("rename response = %+v, want home %d named %q", renamed, h.HomeNumber, "The Review House")
	}
	var who sessionView
	caller.doJSON(http.MethodGet, "/api/session", nil, http.StatusOK, &who)
	if who.HomeName != "The Review House" {
		t.Fatalf("session homeName after rename = %q, want %q", who.HomeName, "The Review House")
	}

	// Rekey with the wrong current key is refused and changes nothing.
	newKey := wrongKey(h.Key)
	if st, raw := caller.do(http.MethodPost, homePath+"/rekey", jsonBody(t, map[string]any{
		"currentKey": newKey,
		"newKey":     newKey,
	}), "application/json"); st != http.StatusUnauthorized {
		t.Fatalf("rekey with wrong current key = %d, want 401 (body: %s)", st, raw)
	}

	// Rekey with the right current key succeeds.
	caller.doJSON(http.MethodPost, homePath+"/rekey", map[string]any{
		"currentKey": h.Key,
		"newKey":     newKey,
	}, http.StatusNoContent, nil)

	// The old key no longer logs in; the new key does.
	if st, raw := newClient(t).do(http.MethodPost, "/api/login", jsonBody(t, map[string]any{
		"homeNumber": h.HomeNumber,
		"key":        h.Key,
	}), "application/json"); st != http.StatusUnauthorized {
		t.Fatalf("login with old key after rekey = %d, want 401 (body: %s)", st, raw)
	}
	loginHome(t, createHomeResult{HomeNumber: h.HomeNumber, Key: newKey}, "newcomer")

	// The other login of the home is revoked; the caller's session still works.
	if st, raw := other.do(http.MethodGet, "/api/session", nil, ""); st != http.StatusUnauthorized {
		t.Fatalf("other session after rekey = %d, want 401 (body: %s)", st, raw)
	}
	caller.doJSON(http.MethodGet, "/api/session", nil, http.StatusOK, &who)
	if who.HomeNumber != h.HomeNumber {
		t.Fatalf("caller session after rekey home = %d, want %d", who.HomeNumber, h.HomeNumber)
	}
}
