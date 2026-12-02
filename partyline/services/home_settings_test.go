package services

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/odannyc/partyline/partyline/models"
)

// TestRenameHome covers PR-H4 rename: the name is trimmed and stored, a blank
// or over-long name is rejected without touching the store, and an unknown
// home maps to ErrNumberNotInService.
func TestRenameHome(t *testing.T) {
	ctx := context.Background()
	fs := newFakeHomeStore()
	home := seedHome(t, fs, "13A4B82F")
	svc := NewHomeService(fs, fakeMemberStore{}, noopPhonebookStore{})

	got, err := svc.RenameHome(ctx, home, "  The Smiths  ")
	if err != nil {
		t.Fatalf("RenameHome: %v", err)
	}
	if got != "The Smiths" {
		t.Fatalf("RenameHome name = %q, want %q", got, "The Smiths")
	}
	if name, _ := svc.HomeName(ctx, home); name != "The Smiths" {
		t.Fatalf("stored name = %q, want %q", name, "The Smiths")
	}

	for _, bad := range []string{"", "   ", strings.Repeat("x", models.MaxHomeNameLen+1)} {
		if _, err := svc.RenameHome(ctx, home, bad); !errors.Is(err, ErrInvalidHomeName) {
			t.Fatalf("RenameHome(%q) err = %v, want ErrInvalidHomeName", bad, err)
		}
	}
	if name, _ := svc.HomeName(ctx, home); name != "The Smiths" {
		t.Fatalf("a rejected rename changed the name to %q", name)
	}

	if _, err := svc.RenameHome(ctx, home+1, "Elsewhere"); !errors.Is(err, ErrNumberNotInService) {
		t.Fatalf("RenameHome(unknown) err = %v, want ErrNumberNotInService", err)
	}
}

// TestRekeyHome covers PR-H4 rekey outcomes: success stores only the new key's
// hash and asks the store to keep the presenting session; a bad new key and a
// wrong current key change nothing; the same key is allowed.
func TestRekeyHome(t *testing.T) {
	const oldKey = models.HouseKey("13A4B82F")
	const newKey = models.HouseKey("c0ff-ee42") // grouped, lower case: normalized
	ctx := context.Background()

	newSvc := func() (*fakeHomeStore, models.HomeNumber, *homeService) {
		fs := newFakeHomeStore()
		home := seedHome(t, fs, oldKey)
		limiter := newLoginRateLimiter(1000, time.Minute, func() time.Time { return time.Unix(0, 0) })
		return fs, home, newHomeServiceWithLimiter(fs, fakeMemberStore{}, noopPhonebookStore{}, limiter)
	}
	storedHash := func(fs *fakeHomeStore, home models.HomeNumber) []byte {
		h, _ := fs.GetHome(ctx, home)
		return h.KeyHash
	}

	t.Run("success keeps the presenting session", func(t *testing.T) {
		fs, home, svc := newSvc()
		if err := svc.RekeyHome(ctx, home, "13a4-b82f", newKey, "my-token", "1.2.3.4"); err != nil {
			t.Fatalf("RekeyHome: %v", err)
		}
		hash := storedHash(fs, home)
		if !verifyKey("C0FFEE42", hash) {
			t.Fatal("new key does not verify against the stored hash")
		}
		if verifyKey(oldKey, hash) {
			t.Fatal("old key still verifies after rekey")
		}
		if bytes.Contains(hash, []byte("C0FFEE42")) {
			t.Fatal("stored hash contains the plaintext key")
		}
		if !bytes.Equal(fs.rekeyKeep, hashToken("my-token")) {
			t.Fatal("store was not asked to keep the presenting session's hash")
		}
		if _, err := svc.Login(ctx, home, "C0FFEE42", "5.6.7.8"); err != nil {
			t.Fatalf("Login with the new key: %v", err)
		}
		if _, err := svc.Login(ctx, home, oldKey, "5.6.7.8"); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("Login with the old key err = %v, want ErrInvalidKey", err)
		}
	})

	t.Run("bad new key", func(t *testing.T) {
		fs, home, svc := newSvc()
		before := storedHash(fs, home)
		for _, bad := range []models.HouseKey{"", "1234", "GHIJKLMN", "13A4B82F0"} {
			if err := svc.RekeyHome(ctx, home, oldKey, bad, "t", "ip"); !errors.Is(err, ErrInvalidHouseKey) {
				t.Fatalf("RekeyHome(new=%q) err = %v, want ErrInvalidHouseKey", bad, err)
			}
		}
		if fs.rekeys != 0 || !bytes.Equal(storedHash(fs, home), before) {
			t.Fatal("a rejected new key changed the store")
		}
	})

	t.Run("wrong current key", func(t *testing.T) {
		fs, home, svc := newSvc()
		before := storedHash(fs, home)
		if err := svc.RekeyHome(ctx, home, "DEADBEEF", newKey, "t", "ip"); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("RekeyHome(wrong current) err = %v, want ErrInvalidKey", err)
		}
		if fs.rekeys != 0 || !bytes.Equal(storedHash(fs, home), before) {
			t.Fatal("a wrong current key changed the store")
		}
	})

	t.Run("same key is allowed", func(t *testing.T) {
		fs, home, svc := newSvc()
		if err := svc.RekeyHome(ctx, home, oldKey, oldKey, "t", "ip"); err != nil {
			t.Fatalf("RekeyHome(same key): %v", err)
		}
		if fs.rekeys != 1 || !verifyKey(oldKey, storedHash(fs, home)) {
			t.Fatal("same-key rekey did not store a hash of the same key")
		}
	})

	t.Run("unknown home", func(t *testing.T) {
		_, home, svc := newSvc()
		if err := svc.RekeyHome(ctx, home+1, oldKey, newKey, "t", "ip"); !errors.Is(err, ErrNumberNotInService) {
			t.Fatalf("RekeyHome(unknown) err = %v, want ErrNumberNotInService", err)
		}
	})
}

// TestRekeyHomeThrottledLikeLogin asserts current-key guesses on rekey share
// the login limiter (PR-H4): once an IP spends its budget, rekey is throttled
// even with the right key, and so is login from that IP. A bad new key is
// rejected before the limiter and costs no budget.
func TestRekeyHomeThrottledLikeLogin(t *testing.T) {
	const key = models.HouseKey("13A4B82F")
	const budget = 2
	ctx := context.Background()
	fs := newFakeHomeStore()
	home := seedHome(t, fs, key)
	limiter := newLoginRateLimiter(budget, time.Minute, func() time.Time { return time.Unix(0, 0) })
	svc := newHomeServiceWithLimiter(fs, fakeMemberStore{}, noopPhonebookStore{}, limiter)

	// Invalid new keys do not count toward the budget.
	for i := 0; i < budget+2; i++ {
		if err := svc.RekeyHome(ctx, home, key, "nope", "t", "ip-a"); !errors.Is(err, ErrInvalidHouseKey) {
			t.Fatalf("bad new key err = %v, want ErrInvalidHouseKey", err)
		}
	}
	for i := 0; i < budget; i++ {
		if err := svc.RekeyHome(ctx, home, "DEADBEEF", "C0FFEE42", "t", "ip-a"); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("attempt %d err = %v, want ErrInvalidKey", i+1, err)
		}
	}
	if err := svc.RekeyHome(ctx, home, key, "C0FFEE42", "t", "ip-a"); !errors.Is(err, ErrThrottled) {
		t.Fatalf("over-budget rekey err = %v, want ErrThrottled", err)
	}
	if _, err := svc.Login(ctx, home, key, "ip-a"); !errors.Is(err, ErrThrottled) {
		t.Fatalf("login after spent budget err = %v, want ErrThrottled", err)
	}
	if fs.rekeys != 0 {
		t.Fatal("a throttled rekey changed the key")
	}
	// Another IP is unaffected.
	if err := svc.RekeyHome(ctx, home, key, "C0FFEE42", "t", "ip-b"); err != nil {
		t.Fatalf("rekey from another IP: %v", err)
	}
}
