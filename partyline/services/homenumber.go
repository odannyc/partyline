package services

import (
	"math/rand/v2"

	"github.com/odannyc/partyline/partyline/models"
)

// homeNumberSpan is the count of distinct 5-digit Home Numbers, i.e. the size
// of the inclusive range [MinHomeNumber, MaxHomeNumber].
const homeNumberSpan = models.MaxHomeNumber - models.MinHomeNumber + 1

// maxHomeNumberAttempts bounds the regenerate-and-retry loop in CreateHome. A
// Home Number only needs to be unpredictable, not unique on the first try, so a
// collision just means we pick again. With far fewer than ~90k homes this
// almost never retries; the bound simply guarantees CreateHome terminates (and
// surfaces an error) rather than spinning forever if the keyspace fills up.
const maxHomeNumberAttempts = 10

// randomHomeNumber returns a non-sequential, non-guessable Home Number in the
// inclusive range [MinHomeNumber, MaxHomeNumber] (PR-2). It uses math/rand/v2:
// a Home Number is a public address, not a secret (the House Key is the secret,
// generated with crypto/rand), so it only needs to be non-enumerable, not
// cryptographically strong. The caller persists it and retries on a collision.
func randomHomeNumber() models.HomeNumber {
	return models.HomeNumber(models.MinHomeNumber + rand.IntN(homeNumberSpan))
}
