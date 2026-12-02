package services

import (
	"crypto/rand"
	"fmt"

	"golang.org/x/crypto/bcrypt"

	"github.com/odannyc/partyline/partyline/models"
)

// houseKeyHexDigits is the uppercase-hex alphabet a generated house key is
// drawn from. Reading random bytes and mapping each nibble to a hex digit is an
// unbiased selection over this 16-character alphabet (16 divides 256 evenly).
const houseKeyHexDigits = "0123456789ABCDEF"

// dummyLoginKeyHash is a precomputed bcrypt hash of a fixed throwaway string,
// used on the login not-found branch (PR-4) to run a comparison of the same
// cost as a real verification. This keeps the unknown-home path from skipping
// the ~bcrypt work, so it takes similar time to the wrong-key path and does not
// leak Home existence via a timing side-channel. It is never a valid key hash
// for any real home; it exists only to spend time. Generated once with
// bcrypt.DefaultCost over "partyline/services: dummy login key".
var dummyLoginKeyHash = []byte("$2a$10$bJj.o0x/QQolkg867a/6h.jVe54NO8VihbSrxUbJb3WcQjqxCRrHC")

// generateHouseKey returns a fresh 8-character alphanumeric house key over the
// uppercase-hex alphabet [0-9A-F] (e.g. "13A4B82F"), drawn from a
// cryptographically secure source so keys are unpredictable. It reads 4 random
// bytes and maps each byte's hi/lo nibble to a hex digit, which is unbiased
// over the 16-char alphabet. Grouped formatting ("13A4-B82F") is a frontend
// display concern; the returned value is the canonical uppercase string.
func generateHouseKey() (models.HouseKey, error) {
	buf := make([]byte, models.HouseKeyLength/2)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("partyline/services: generate house key: %w", err)
	}
	out := make([]byte, 0, models.HouseKeyLength)
	for _, b := range buf {
		out = append(out, houseKeyHexDigits[b>>4], houseKeyHexDigits[b&0x0F])
	}
	return models.HouseKey(out), nil
}

// hashKey returns a bcrypt hash of the plaintext house key. Only this hash is
// ever persisted; the plaintext is never stored or logged. The key is hashed by
// its canonical string form so verification round-trips exactly regardless of
// how the user grouped or cased the key they typed.
func hashKey(key models.HouseKey) ([]byte, error) {
	hash, err := bcrypt.GenerateFromPassword(houseKeyBytes(key), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("partyline/services: hash house key: %w", err)
	}
	return hash, nil
}

// verifyKey reports whether the plaintext key matches the stored hash. The key
// is normalized before comparison so a user typing "13a4-b82f" verifies against
// the hash of "13A4B82F". It returns false for any mismatch (including a
// nil/empty or malformed hash) rather than an error, so callers treat
// verification as a simple predicate.
func verifyKey(key models.HouseKey, hash []byte) bool {
	return bcrypt.CompareHashAndPassword(hash, houseKeyBytes(key)) == nil
}

// houseKeyBytes renders a house key as the canonical-string bytes used for
// hashing and comparison (uppercased, hyphens and whitespace stripped).
// Centralizing the encoding keeps hashKey and verifyKey in lockstep and makes
// grouping/case a pure display concern.
func houseKeyBytes(key models.HouseKey) []byte {
	return []byte(models.NormalizeHouseKey(string(key)))
}
