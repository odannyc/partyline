package services

import (
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

// TestProp_RandomHomeNumberInRange: every generated Home Number has 5 digits,
// is at least 10000, and passes HomeNumber.Valid.
//
// Design Property 4 (Sequential, collision-safe allocation) as revised by PR-2:
// numbers are now random rather than sequential, so this checks the range and
// validity part of Property 4. Uniqueness comes from the store's primary key,
// with CreateHome retrying on a collision. Requirements 1.1, PR-2.
func TestProp_RandomHomeNumberInRange(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := randomHomeNumber()
		if int(n) < 10000 || !n.Valid() {
			t.Fatalf("randomHomeNumber() = %d, want a valid number >= 10000", n)
		}
		if digits := len(strconv.Itoa(int(n))); digits != 5 {
			t.Fatalf("randomHomeNumber() = %d has %d digits, want 5", n, digits)
		}
	})
}
