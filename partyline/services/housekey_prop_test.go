package services

import (
	"testing"

	"pgregory.net/rapid"
)

// TestProp_GeneratedHouseKeyIsValid: every generated house key is already in
// canonical form (8 uppercase hex digits) and passes validation, so the key
// shown once at creation is always one the user can log in with.
//
// Design Property 3 (Key confidentiality) support. Requirements 2.2, PR-3.
func TestProp_GeneratedHouseKeyIsValid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		key, err := generateHouseKey()
		if err != nil {
			t.Fatalf("generateHouseKey: %v", err)
		}
		if !key.Valid() {
			t.Fatalf("generated key %q is not valid", key)
		}
		if key.Normalized() != key {
			t.Fatalf("generated key %q is not canonical (normalizes to %q)", key, key.Normalized())
		}
	})
}
