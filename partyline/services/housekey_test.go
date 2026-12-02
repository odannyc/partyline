package services

import (
	"strings"
	"testing"

	"github.com/odannyc/partyline/partyline/models"
)

// TestHashKeyVerifyKeyRoundTrip is the key-confidentiality unit for the hash
// primitives: a hash never equals the plaintext, the correct key verifies true,
// a wrong key verifies false, and nil/empty/malformed hashes verify false
// rather than erroring (covers Req 2.2, 2.3, 2.4).
func TestHashKeyVerifyKeyRoundTrip(t *testing.T) {
	const key = models.HouseKey("13A4B82F")

	hash, err := hashKey(key)
	if err != nil {
		t.Fatalf("hashKey: %v", err)
	}
	if len(hash) == 0 {
		t.Fatalf("hashKey returned an empty hash")
	}
	// The hash must not be the plaintext key bytes.
	if string(hash) == string(key) {
		t.Fatalf("hash equals the plaintext key; plaintext must never be stored")
	}

	tests := []struct {
		name string
		key  models.HouseKey
		hash []byte
		want bool
	}{
		{
			name: "correct key verifies against its hash",
			key:  key,
			hash: hash,
			want: true,
		},
		{
			name: "wrong key does not verify",
			key:  models.HouseKey("C0FFEE42"),
			hash: hash,
			want: false,
		},
		{
			name: "nil hash never verifies",
			key:  key,
			hash: nil,
			want: false,
		},
		{
			name: "empty hash never verifies",
			key:  key,
			hash: []byte{},
			want: false,
		},
		{
			name: "malformed hash never verifies",
			key:  key,
			hash: []byte("not-a-bcrypt-hash"),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := verifyKey(tt.key, tt.hash); got != tt.want {
				t.Fatalf("verifyKey(%q, %q) = %v, want %v", tt.key, tt.hash, got, tt.want)
			}
		})
	}
}

// TestGenerateHouseKeyFormat asserts a generated key is always the canonical
// 8-character uppercase-hex string: exactly HouseKeyLength chars, every char in
// the [0-9A-F] alphabet, already uppercased, and model-valid. It samples many
// draws so a biased or short generator is caught (PR-3 / D-PR-3).
func TestGenerateHouseKeyFormat(t *testing.T) {
	for i := 0; i < 256; i++ {
		key, err := generateHouseKey()
		if err != nil {
			t.Fatalf("generateHouseKey: %v", err)
		}
		s := string(key)
		if len(s) != models.HouseKeyLength {
			t.Fatalf("generated key %q length = %d, want %d", s, len(s), models.HouseKeyLength)
		}
		if s != strings.ToUpper(s) {
			t.Fatalf("generated key %q is not uppercase/canonical", s)
		}
		for _, r := range s {
			if !strings.ContainsRune("0123456789ABCDEF", r) {
				t.Fatalf("generated key %q contains out-of-alphabet char %q", s, r)
			}
		}
		if !key.Valid() {
			t.Fatalf("generated key %q is not model-valid", s)
		}
	}
}

// TestVerifyKeyNormalizesInput asserts the key is normalized before
// verification, so a user who types the key hyphenated or in lowercase still
// verifies against the hash of the canonical form (PR-3: grouping/case is a
// display concern only).
func TestVerifyKeyNormalizesInput(t *testing.T) {
	const canonical = models.HouseKey("13A4B82F")
	hash, err := hashKey(canonical)
	if err != nil {
		t.Fatalf("hashKey: %v", err)
	}

	tests := []struct {
		name  string
		input models.HouseKey
		want  bool
	}{
		{name: "canonical uppercase", input: "13A4B82F", want: true},
		{name: "hyphenated", input: "13A4-B82F", want: true},
		{name: "lowercase", input: "13a4b82f", want: true},
		{name: "lowercase hyphenated", input: "13a4-b82f", want: true},
		{name: "surrounding whitespace", input: " 13A4 B82F ", want: true},
		{name: "wrong key", input: "C0FFEE42", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := verifyKey(tt.input, hash); got != tt.want {
				t.Fatalf("verifyKey(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}
