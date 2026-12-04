package services

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// fakeHomeStore is an in-memory stand-in for store.HomeStore. The service now
// supplies the (randomly allocated) home number on CreateHome; the fake stores
// it, enforcing the real UNIQUE-constraint semantics by returning
// store.ErrHomeNumberTaken when a number is already present — exactly the
// collision the service's retry loop handles.
//
// takenOnce lets a test script a FORCED collision: when non-zero, the next
// insert of that number is rejected once (then the entry is cleared) so a
// retry succeeds. failNow forces a generic (non-collision) insert failure.
type fakeHomeStore struct {
	mu        sync.Mutex
	homes     map[models.HomeNumber]models.Home
	failNow   bool                      // when true, CreateHome returns errCreate
	takenOnce map[models.HomeNumber]int // number -> remaining forced collisions
	// rekeyKeep records the keepTokenHash of the last RekeyHome call so a test
	// can assert which session the service asked the store to keep.
	rekeyKeep []byte
	rekeys    int
}

var errCreate = errors.New("boom: insert failed")

func newFakeHomeStore() *fakeHomeStore {
	return &fakeHomeStore{
		homes:     map[models.HomeNumber]models.Home{},
		takenOnce: map[models.HomeNumber]int{},
	}
}

func (f *fakeHomeStore) CreateHome(_ context.Context, number models.HomeNumber, name string, keyHash []byte) error {
	if f.failNow {
		return errCreate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// Scripted forced collision: reject this number once, then let the next
	// attempt through. Combined with randomHomeNumber this proves the retry
	// loop re-allocates and eventually succeeds.
	if n := f.takenOnce[number]; n > 0 {
		f.takenOnce[number] = n - 1
		return store.ErrHomeNumberTaken
	}
	if _, exists := f.homes[number]; exists {
		return store.ErrHomeNumberTaken
	}
	f.homes[number] = models.Home{Number: number, Name: name, KeyHash: keyHash}
	return nil
}

func (f *fakeHomeStore) GetHome(_ context.Context, number models.HomeNumber) (models.Home, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.homes[number]
	if !ok {
		return models.Home{}, store.ErrNotFound
	}
	return h, nil
}

func (f *fakeHomeStore) RenameHome(_ context.Context, number models.HomeNumber, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.homes[number]
	if !ok {
		return store.ErrNotFound
	}
	h.Name = name
	f.homes[number] = h
	return nil
}

func (f *fakeHomeStore) RekeyHome(_ context.Context, number models.HomeNumber, keyHash, keepTokenHash []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.homes[number]
	if !ok {
		return store.ErrNotFound
	}
	h.KeyHash = keyHash
	f.homes[number] = h
	f.rekeyKeep = keepTokenHash
	f.rekeys++
	return nil
}

// alwaysTakenHomeStore satisfies store.HomeStore and rejects EVERY insert with
// store.ErrHomeNumberTaken, so the service's bounded retry loop can be driven to
// exhaustion. GetHome is never expected to be hit on this path.
type alwaysTakenHomeStore struct{}

func (alwaysTakenHomeStore) CreateHome(context.Context, models.HomeNumber, string, []byte) error {
	return store.ErrHomeNumberTaken
}
func (alwaysTakenHomeStore) GetHome(context.Context, models.HomeNumber) (models.Home, error) {
	return models.Home{}, store.ErrNotFound
}

func (alwaysTakenHomeStore) RenameHome(context.Context, models.HomeNumber, string) error {
	return store.ErrNotFound
}

func (alwaysTakenHomeStore) RekeyHome(context.Context, models.HomeNumber, []byte, []byte) error {
	return store.ErrNotFound
}

// fakeMemberStore satisfies store.MemberStore; unused by CreateHome but required
// to construct the HomeService.
type fakeMemberStore struct{}

func (fakeMemberStore) UpsertMember(context.Context, models.HomeNumber, string) (models.Member, error) {
	return models.Member{}, errors.New("unused")
}
func (fakeMemberStore) ListMembers(context.Context, models.HomeNumber) ([]models.Member, error) {
	return nil, errors.New("unused")
}

// noopPhonebookStore satisfies store.PhonebookStore for tests that construct a
// HomeService but never touch the phonebook. Phonebook-specific behavior is
// exercised with the stateful inMemoryPhonebookStore in phonebook_test.go.
type noopPhonebookStore struct{}

func (noopPhonebookStore) AddContact(context.Context, models.HomeNumber, string, models.HomeNumber) (models.Contact, error) {
	return models.Contact{}, errors.New("unused")
}
func (noopPhonebookStore) ListContacts(context.Context, models.HomeNumber) ([]models.Contact, error) {
	return nil, errors.New("unused")
}
func (noopPhonebookStore) UpdateContact(context.Context, models.HomeNumber, string, string, models.HomeNumber) (models.Contact, error) {
	return models.Contact{}, errors.New("unused")
}
func (noopPhonebookStore) DeleteContact(context.Context, models.HomeNumber, string) error {
	return errors.New("unused")
}

// TestCreateHome asserts a successful create allocates a valid random Home
// Number in range, returns the one-time plaintext key, and persists only its
// hash — and that a non-collision store failure is surfaced (PR-2).
func TestCreateHome(t *testing.T) {
	tests := []struct {
		name    string
		fail    bool
		wantErr error
	}{
		{
			name: "create allocates a valid in-range home number",
		},
		{
			name:    "store failure is surfaced",
			fail:    true,
			wantErr: errCreate,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := newFakeHomeStore()
			fs.failNow = tt.fail
			svc := NewHomeService(fs, fakeMemberStore{}, noopPhonebookStore{})

			got, err := svc.CreateHome(context.Background(), "", "", "")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("CreateHome err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("CreateHome unexpected err: %v", err)
			}
			// PR-2: the allocated number is a valid 5-digit number in
			// [MinHomeNumber, MaxHomeNumber]. It is random, so we assert the
			// range/validity rather than a specific value.
			if !got.Number.Valid() {
				t.Fatalf("allocated number %d is not Valid() (want %d..%d)", got.Number, models.MinHomeNumber, models.MaxHomeNumber)
			}
			// The 8-char alphanumeric house key is returned exactly once, well
			// formed, and only its hash is persisted (never the plaintext).
			if !models.HouseKey(got.Key).Valid() {
				t.Fatalf("CreateHome returned key %q, want a valid 8-char house key", got.Key)
			}
			stored := fs.homes[got.Number]
			if len(stored.KeyHash) == 0 {
				t.Fatalf("CreateHome did not persist a key hash for home %d", got.Number)
			}
			if !verifyKey(models.HouseKey(got.Key), stored.KeyHash) {
				t.Fatalf("persisted hash does not verify against the returned plaintext key")
			}
		})
	}
}

// TestCreateHomeAllocatesInRange asserts every randomly-allocated Home Number
// is within [MinHomeNumber, MaxHomeNumber] across many creates (PR-2 range).
func TestCreateHomeAllocatesInRange(t *testing.T) {
	svc := NewHomeService(newFakeHomeStore(), fakeMemberStore{}, noopPhonebookStore{})
	ctx := context.Background()

	const n = 50
	for i := 0; i < n; i++ {
		got, err := svc.CreateHome(ctx, "", "", strconv.Itoa(i)) // one IP per create keeps the create-home limiter out of the way
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		if n := int(got.Number); n < models.MinHomeNumber || n > models.MaxHomeNumber {
			t.Fatalf("number %d out of range [%d, %d]", got.Number, models.MinHomeNumber, models.MaxHomeNumber)
		}
	}
}

// TestCreateHomeAllocatesUnique asserts repeated creates never duplicate a Home
// Number: the store's UNIQUE constraint (modeled by the fake) plus the service
// retry guarantee distinct numbers (PR-2 uniqueness). Monotonicity is NOT
// asserted — random allocation makes it neither required nor desirable.
func TestCreateHomeAllocatesUnique(t *testing.T) {
	svc := NewHomeService(newFakeHomeStore(), fakeMemberStore{}, noopPhonebookStore{})
	ctx := context.Background()

	const n = 50
	seen := map[models.HomeNumber]bool{}
	for i := 0; i < n; i++ {
		got, err := svc.CreateHome(ctx, "", "", strconv.Itoa(i)) // one IP per create keeps the create-home limiter out of the way
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		if seen[got.Number] {
			t.Fatalf("duplicate number allocated: %d", got.Number)
		}
		seen[got.Number] = true
	}
}

// TestCreateHomeConcurrentAllocation asserts collision-safe allocation under
// concurrent creates: every number is unique and in range. The fake enforces
// the UNIQUE constraint; the service's retry loop resolves any clash (PR-2).
func TestCreateHomeConcurrentAllocation(t *testing.T) {
	svc := NewHomeService(newFakeHomeStore(), fakeMemberStore{}, noopPhonebookStore{})
	ctx := context.Background()

	const n = 100
	var wg sync.WaitGroup
	var mu sync.Mutex
	numbers := make([]models.HomeNumber, 0, n)

	for i := 0; i < n; i++ {
		wg.Add(1)
		ip := strconv.Itoa(i)
		go func() {
			defer wg.Done()
			got, err := svc.CreateHome(ctx, "", "", ip) // one IP per create keeps the create-home limiter out of the way
			if err != nil {
				t.Errorf("concurrent create: %v", err)
				return
			}
			mu.Lock()
			numbers = append(numbers, got.Number)
			mu.Unlock()
		}()
	}
	wg.Wait()

	if len(numbers) != n {
		t.Fatalf("got %d numbers, want %d", len(numbers), n)
	}
	seen := map[models.HomeNumber]bool{}
	for _, num := range numbers {
		if !num.Valid() {
			t.Fatalf("number %d is not Valid()", num)
		}
		if seen[num] {
			t.Fatalf("duplicate number under concurrency: %d", num)
		}
		seen[num] = true
	}
}

// TestCreateHomeRetriesOnCollision asserts that when the store rejects an
// allocated number once as taken, the service regenerates and retries, still
// yielding a unique, valid home with its key persisted (PR-2 collision-retry).
// We script a forced collision on whatever number the first attempt draws by
// pre-seeding the first drawn number, so the second draw must differ.
func TestCreateHomeRetriesOnCollision(t *testing.T) {
	ctx := context.Background()

	// Pre-occupy a number, then make the fake reject the first distinct number
	// the service happens to draw exactly once. Simpler and deterministic:
	// occupy every number drawn until one differs by forcing a single
	// collision via takenOnce on the first draw. We discover the first draw by
	// running against a store that forces one collision for ANY first number.
	fs := newFakeHomeStore()
	// Force the next inserted number (whatever it is) to collide exactly once by
	// marking a sentinel: we don't know the random draw ahead of time, so we use
	// a wrapper that collides on the very first insert call then behaves normally.
	collider := &collideOnceStore{inner: fs}
	svc := NewHomeService(collider, fakeMemberStore{}, noopPhonebookStore{})

	got, err := svc.CreateHome(ctx, "", "", "")
	if err != nil {
		t.Fatalf("CreateHome with one forced collision: %v", err)
	}
	if !got.Number.Valid() {
		t.Fatalf("allocated number %d is not Valid()", got.Number)
	}
	if collider.collisions != 1 {
		t.Fatalf("expected exactly 1 forced collision, got %d", collider.collisions)
	}
	stored, err := fs.GetHome(ctx, got.Number)
	if err != nil {
		t.Fatalf("GetHome after retry: %v", err)
	}
	if !verifyKey(models.HouseKey(got.Key), stored.KeyHash) {
		t.Fatalf("persisted hash does not verify against the returned plaintext key")
	}
}

// collideOnceStore wraps a HomeStore and rejects the FIRST insert with
// store.ErrHomeNumberTaken, then delegates every later call. It drives the
// service's retry loop deterministically without needing to know the random
// number drawn.
type collideOnceStore struct {
	inner      store.HomeStore
	collisions int
	tripped    bool
}

func (c *collideOnceStore) CreateHome(ctx context.Context, number models.HomeNumber, name string, keyHash []byte) error {
	if !c.tripped {
		c.tripped = true
		c.collisions++
		return store.ErrHomeNumberTaken
	}
	return c.inner.CreateHome(ctx, number, name, keyHash)
}

func (c *collideOnceStore) GetHome(ctx context.Context, number models.HomeNumber) (models.Home, error) {
	return c.inner.GetHome(ctx, number)
}

func (c *collideOnceStore) RenameHome(ctx context.Context, number models.HomeNumber, name string) error {
	return c.inner.RenameHome(ctx, number, name)
}

func (c *collideOnceStore) RekeyHome(ctx context.Context, number models.HomeNumber, keyHash, keepTokenHash []byte) error {
	return c.inner.RekeyHome(ctx, number, keyHash, keepTokenHash)
}

// TestCreateHomeExhaustsRetries asserts that when the store never accepts a
// number (every attempt collides), the bounded retry loop gives up with
// ErrHomeNumberUnavailable rather than spinning forever (PR-2 bounded retry).
func TestCreateHomeExhaustsRetries(t *testing.T) {
	svc := NewHomeService(alwaysTakenHomeStore{}, fakeMemberStore{}, noopPhonebookStore{})

	_, err := svc.CreateHome(context.Background(), "", "", "")
	if !errors.Is(err, ErrHomeNumberUnavailable) {
		t.Fatalf("CreateHome err = %v, want ErrHomeNumberUnavailable", err)
	}
}

// seedHome inserts a home at a fixed, valid Home Number whose stored hash
// corresponds to key, returning its number. It mirrors the CreateHome
// persistence path (hash-only storage) so Login tests exercise real verifyKey
// behavior against a real bcrypt hash. A fixed number keeps Login tests
// deterministic (CreateHome's randomness is exercised by the allocation tests).
func seedHome(t *testing.T, fs *fakeHomeStore, key models.HouseKey) models.HomeNumber {
	t.Helper()
	hash, err := hashKey(key)
	if err != nil {
		t.Fatalf("hashKey: %v", err)
	}
	const n = models.HomeNumber(models.MinHomeNumber)
	if err := fs.CreateHome(context.Background(), n, "", hash); err != nil {
		t.Fatalf("seed CreateHome: %v", err)
	}
	return n
}

// TestLogin exercises the HomeService.Login outcomes with a generous budget so
// the rate limiter never interferes: unknown number, bad key, and success.
// Per PR-4 an unknown number and a wrong key are INDISTINGUISHABLE — both
// return ErrInvalidKey so an attacker cannot enumerate which Homes exist
// (Req 3.1, 3.2 revised, 3.3).
func TestLogin(t *testing.T) {
	const goodKey = models.HouseKey("13A4B82F")
	const wrongKey = models.HouseKey("C0FFEE42")

	tests := []struct {
		name     string
		key      func(home models.HomeNumber) models.HouseKey // key to present at login
		home     func(known models.HomeNumber) models.HomeNumber
		wantErr  error
		wantHome bool // assert returned Session.Home == the known home
	}{
		{
			// PR-4: an unknown Home Number must NOT reveal that it does not
			// exist — it is rejected with the SAME ErrInvalidKey a wrong key
			// returns, so the two outcomes are indistinguishable (no existence
			// leak). The "number not in service" tone lives only on the dial path.
			name:    "unknown number is rejected as invalid key (no existence leak)",
			key:     func(models.HomeNumber) models.HouseKey { return goodKey },
			home:    func(known models.HomeNumber) models.HomeNumber { return known + 999 },
			wantErr: ErrInvalidKey,
		},
		{
			name:    "known home with wrong key is rejected",
			key:     func(models.HomeNumber) models.HouseKey { return wrongKey },
			home:    func(known models.HomeNumber) models.HomeNumber { return known },
			wantErr: ErrInvalidKey,
		},
		{
			name:     "known home with correct key succeeds",
			key:      func(models.HomeNumber) models.HouseKey { return goodKey },
			home:     func(known models.HomeNumber) models.HomeNumber { return known },
			wantHome: true,
		},
		{
			name:     "correct key typed hyphenated and lowercase still succeeds",
			key:      func(models.HomeNumber) models.HouseKey { return "13a4-b82f" },
			home:     func(known models.HomeNumber) models.HomeNumber { return known },
			wantHome: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := newFakeHomeStore()
			known := seedHome(t, fs, goodKey)
			// Large budget so the limiter never throttles these cases.
			limiter := newLoginRateLimiter(1000, time.Minute, func() time.Time { return time.Unix(0, 0) })
			svc := newHomeServiceWithLimiter(fs, fakeMemberStore{}, noopPhonebookStore{}, limiter)

			home := tt.home(known)
			sess, err := svc.Login(context.Background(), home, tt.key(known), "203.0.113.7")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Login err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Login unexpected err: %v", err)
			}
			if tt.wantHome && sess.Home != home {
				t.Fatalf("Login Session.Home = %d, want %d", sess.Home, home)
			}
		})
	}
}

// TestLoginUnknownHomeIndistinguishableFromWrongKey proves PR-4 directly: a
// login against an UNKNOWN Home Number and a login against a KNOWN home with the
// WRONG key return the exact same error (ErrInvalidKey), so the client cannot
// tell a non-existent Home from an existing one with a bad key — no existence
// leak. The two attempts use different IPs so the rate limiter never conflates
// them.
func TestLoginUnknownHomeIndistinguishableFromWrongKey(t *testing.T) {
	const goodKey = models.HouseKey("13A4B82F")
	const wrongKey = models.HouseKey("C0FFEE42")

	fs := newFakeHomeStore()
	known := seedHome(t, fs, goodKey)
	limiter := newLoginRateLimiter(1000, time.Minute, func() time.Time { return time.Unix(0, 0) })
	svc := newHomeServiceWithLimiter(fs, fakeMemberStore{}, noopPhonebookStore{}, limiter)

	_, unknownErr := svc.Login(context.Background(), known+999, goodKey, "203.0.113.1")
	_, wrongKeyErr := svc.Login(context.Background(), known, wrongKey, "203.0.113.2")

	if !errors.Is(unknownErr, ErrInvalidKey) {
		t.Fatalf("unknown-home err = %v, want ErrInvalidKey", unknownErr)
	}
	if !errors.Is(wrongKeyErr, ErrInvalidKey) {
		t.Fatalf("wrong-key err = %v, want ErrInvalidKey", wrongKeyErr)
	}
	// Indistinguishable: the sentinel is identical for both paths.
	if unknownErr != wrongKeyErr {
		t.Fatalf("unknown-home err (%v) and wrong-key err (%v) differ; they must be indistinguishable", unknownErr, wrongKeyErr)
	}
}

// TestLoginRateLimitThrottlesAfterBudget asserts that once a CLIENT IP exhausts
// its per-IP attempt budget within the window, the next attempt is throttled
// BEFORE any key verification — proving the short-circuit: a throttled request
// returns ErrThrottled even when the presented key is correct. It also proves
// the scope is PER-IP, not per-home: the budget is exhausted across DIFFERENT
// homes from the same IP, yet still throttles (PR-5, Req 3.4 revised).
func TestLoginRateLimitThrottlesAfterBudget(t *testing.T) {
	const goodKey = models.HouseKey("13A4B82F")
	const budget = 3
	const ip = "203.0.113.7"

	fs := newFakeHomeStore()
	home := seedHome(t, fs, goodKey)
	// Frozen clock: every call sees the same instant, so all attempts fall in
	// one window and none roll over.
	frozen := time.Unix(1_700_000_000, 0)
	limiter := newLoginRateLimiter(budget, time.Minute, func() time.Time { return frozen })
	svc := newHomeServiceWithLimiter(fs, fakeMemberStore{}, noopPhonebookStore{}, limiter)

	// Exhaust the budget from ONE IP but across DIFFERENT (unknown) home
	// numbers. Each attempt is permitted (not throttled) and fails as an
	// invalid key (PR-4: unknown home -> ErrInvalidKey). Because the limiter is
	// keyed on the IP, spreading the attempts over distinct homes still drains
	// the same bucket.
	for i := 0; i < budget; i++ {
		target := home + models.HomeNumber(i+1) // distinct, unknown homes
		_, err := svc.Login(context.Background(), target, models.HouseKey("C0FFEE42"), ip)
		if !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("attempt %d err = %v, want ErrInvalidKey", i+1, err)
		}
	}

	// The next attempt from the SAME IP is throttled even against the known
	// home with the correct key, proving the per-IP limiter short-circuits
	// before verifyKey.
	_, err := svc.Login(context.Background(), home, goodKey, ip)
	if !errors.Is(err, ErrThrottled) {
		t.Fatalf("over-budget attempt with correct key err = %v, want ErrThrottled", err)
	}

	// A DIFFERENT IP is NOT throttled: its bucket is untouched, so the correct
	// key against the known home succeeds. This pins the scope to per-IP.
	sess, err := svc.Login(context.Background(), home, goodKey, "198.51.100.9")
	if err != nil {
		t.Fatalf("different-IP Login err = %v, want success (not throttled)", err)
	}
	if sess.Home != home {
		t.Fatalf("different-IP Session.Home = %d, want %d", sess.Home, home)
	}
}

// TestLoginRateLimitResetsAfterWindow asserts that after the fixed window
// elapses the per-IP budget refreshes and attempts are permitted again. Time
// is advanced via the injected clock; the test never sleeps (PR-5, Req 3.5
// revised).
func TestLoginRateLimitResetsAfterWindow(t *testing.T) {
	const goodKey = models.HouseKey("13A4B82F")
	const budget = 3
	const window = time.Minute
	const ip = "203.0.113.7"

	fs := newFakeHomeStore()
	home := seedHome(t, fs, goodKey)

	start := time.Unix(1_700_000_000, 0)
	now := start
	limiter := newLoginRateLimiter(budget, window, func() time.Time { return now })
	svc := newHomeServiceWithLimiter(fs, fakeMemberStore{}, noopPhonebookStore{}, limiter)

	// Exhaust the budget within the first window (same IP).
	for i := 0; i < budget; i++ {
		if _, err := svc.Login(context.Background(), home, models.HouseKey("C0FFEE42"), ip); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("attempt %d err = %v, want ErrInvalidKey", i+1, err)
		}
	}
	// Still within the window: throttled.
	if _, err := svc.Login(context.Background(), home, goodKey, ip); !errors.Is(err, ErrThrottled) {
		t.Fatalf("in-window over-budget err = %v, want ErrThrottled", err)
	}

	// Advance past the window; the budget refreshes and a correct key now
	// succeeds.
	now = start.Add(window)
	sess, err := svc.Login(context.Background(), home, goodKey, ip)
	if err != nil {
		t.Fatalf("post-window Login err = %v, want success", err)
	}
	if sess.Home != home {
		t.Fatalf("post-window Session.Home = %d, want %d", sess.Home, home)
	}
}

// TestCreateHomePersistsOnlyHash is a focused key-confidentiality check: the
// plaintext key is returned to the caller exactly once but never persisted —
// the stored hash is non-empty, is not the plaintext bytes/string, and verifies
// against the plaintext (round-trip). (Req 2.2, 2.3, 2.4).
func TestCreateHomePersistsOnlyHash(t *testing.T) {
	fs := newFakeHomeStore()
	svc := NewHomeService(fs, fakeMemberStore{}, noopPhonebookStore{})

	created, err := svc.CreateHome(context.Background(), "", "", "")
	if err != nil {
		t.Fatalf("CreateHome: %v", err)
	}

	stored, err := fs.GetHome(context.Background(), created.Number)
	if err != nil {
		t.Fatalf("GetHome: %v", err)
	}

	if len(stored.KeyHash) == 0 {
		t.Fatalf("no key hash persisted for home %d", created.Number)
	}

	plaintext := []byte(created.Key)
	// The persisted hash must not be the plaintext in any obvious encoding.
	if bytes.Equal(stored.KeyHash, plaintext) {
		t.Fatalf("persisted hash equals plaintext key bytes; plaintext must never be stored")
	}
	if string(stored.KeyHash) == created.Key {
		t.Fatalf("persisted hash equals plaintext key string; plaintext must never be stored")
	}
	// Belt and suspenders: the plaintext key must not appear anywhere in the
	// stored hash bytes.
	if bytes.Contains(stored.KeyHash, plaintext) {
		t.Fatalf("plaintext key appears inside the persisted hash")
	}

	// The hash still verifies against the plaintext (round-trip).
	if !verifyKey(models.HouseKey(created.Key), stored.KeyHash) {
		t.Fatalf("persisted hash does not verify against the returned plaintext key")
	}
}

// TestCreateHomeNameAndKey covers the PR-G7 create-home inputs: the optional
// name (trimmed, 1..50 characters, "" = unnamed) and the optional member-chosen
// key (normalized to 8 uppercase hex characters, "" = generated). A rejected
// name or key persists nothing.
func TestCreateHomeNameAndKey(t *testing.T) {
	tests := []struct {
		name     string
		homeName string
		key      models.HouseKey
		wantErr  error
		wantName string
		wantKey  string // "" means "any valid generated key"
	}{
		{name: "no name and no key: unnamed home, generated key"},
		{name: "name is trimmed and stored", homeName: "  The Addams  ", wantName: "The Addams"},
		{name: "whitespace-only name is an unnamed home", homeName: "   ", wantName: ""},
		{name: "50-character name is accepted", homeName: strings.Repeat("a", models.MaxHomeNameLen), wantName: strings.Repeat("a", models.MaxHomeNameLen)},
		{name: "51-character name is rejected", homeName: strings.Repeat("a", models.MaxHomeNameLen+1), wantErr: ErrInvalidHomeName},
		{name: "chosen key is used as-is", key: "13A4B82F", wantKey: "13A4B82F"},
		{name: "chosen key is normalized (hyphen, case)", key: "13a4-b82f", wantKey: "13A4B82F"},
		{name: "non-hex key is rejected", key: "13A4B82G", wantErr: ErrInvalidHouseKey},
		{name: "short key is rejected", key: "13A4", wantErr: ErrInvalidHouseKey},
		{name: "long key is rejected", key: "13A4B82F0", wantErr: ErrInvalidHouseKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := newFakeHomeStore()
			svc := NewHomeService(fs, fakeMemberStore{}, noopPhonebookStore{})

			got, err := svc.CreateHome(context.Background(), tt.homeName, tt.key, "")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("CreateHome err = %v, want %v", err, tt.wantErr)
				}
				if len(fs.homes) != 0 {
					t.Fatalf("rejected create persisted %d homes, want 0", len(fs.homes))
				}
				return
			}
			if err != nil {
				t.Fatalf("CreateHome: %v", err)
			}
			if got.Name != tt.wantName {
				t.Fatalf("returned name = %q, want %q", got.Name, tt.wantName)
			}
			stored := fs.homes[got.Number]
			if stored.Name != tt.wantName {
				t.Fatalf("stored name = %q, want %q", stored.Name, tt.wantName)
			}
			if tt.wantKey != "" && got.Key != tt.wantKey {
				t.Fatalf("returned key = %q, want %q", got.Key, tt.wantKey)
			}
			if !models.HouseKey(got.Key).Valid() {
				t.Fatalf("returned key %q is not a valid house key", got.Key)
			}
			// Only the hash is stored, and the member logs in with the key in
			// any grouping/case (the hash is of the canonical form).
			if bytes.Contains(stored.KeyHash, []byte(got.Key)) {
				t.Fatal("plaintext key appears in the stored hash")
			}
			if !verifyKey(models.HouseKey(strings.ToLower(got.Key[:4])+"-"+got.Key[4:]), stored.KeyHash) {
				t.Fatal("stored hash does not verify the grouped, lowercased key")
			}
		})
	}
}

// TestHomeNameAndLoginCarryName asserts the stored home name reaches the
// header/caller-ID paths: HomeName returns it (ErrNumberNotInService for an
// unknown home) and Login carries it on the Session (PR-G7).
func TestHomeNameAndLoginCarryName(t *testing.T) {
	fs := newFakeHomeStore()
	svc := NewHomeService(fs, fakeMemberStore{}, noopPhonebookStore{})
	ctx := context.Background()

	created, err := svc.CreateHome(ctx, "The Addams", "13A4B82F", "")
	if err != nil {
		t.Fatalf("CreateHome: %v", err)
	}
	name, err := svc.HomeName(ctx, created.Number)
	if err != nil || name != "The Addams" {
		t.Fatalf("HomeName = (%q, %v), want (\"The Addams\", nil)", name, err)
	}
	sess, err := svc.Login(ctx, created.Number, "13A4-B82F", "203.0.113.9")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if sess.HomeName != "The Addams" {
		t.Fatalf("Session.HomeName = %q, want \"The Addams\"", sess.HomeName)
	}

	unknown := models.HomeNumber(models.MaxHomeNumber)
	if created.Number == unknown {
		unknown--
	}
	if _, err := svc.HomeName(ctx, unknown); !errors.Is(err, ErrNumberNotInService) {
		t.Fatalf("HomeName(unknown) err = %v, want ErrNumberNotInService", err)
	}
}

// TestCreateHomeRateLimit asserts create home has its own per-IP budget (task
// 25.2, PR-5): once an IP spends it, further creates are ErrThrottled and write
// nothing, other IPs and the login budget are unaffected, and the budget
// refreshes after the window. A rejected body costs no budget.
func TestCreateHomeRateLimit(t *testing.T) {
	const budget = 2
	const window = 10 * time.Minute
	const ip = "203.0.113.9"
	ctx := context.Background()
	start := time.Unix(1_700_000_000, 0)
	now := start
	clock := func() time.Time { return now }

	fs := newFakeHomeStore()
	svc := newHomeServiceWithLimiter(fs, fakeMemberStore{}, noopPhonebookStore{}, newLoginRateLimiter(1000, time.Minute, clock))
	svc.createLimiter = newLoginRateLimiter(budget, window, clock)

	if _, err := svc.CreateHome(ctx, "", "BAD", ip); !errors.Is(err, ErrInvalidHouseKey) {
		t.Fatalf("invalid key err = %v, want ErrInvalidHouseKey", err)
	}
	for i := 0; i < budget; i++ {
		if _, err := svc.CreateHome(ctx, "", "", ip); err != nil {
			t.Fatalf("create %d: %v", i+1, err)
		}
	}
	if _, err := svc.CreateHome(ctx, "", "", ip); !errors.Is(err, ErrThrottled) {
		t.Fatalf("over-budget err = %v, want ErrThrottled", err)
	}
	if got := len(fs.homes); got != budget {
		t.Fatalf("homes stored = %d, want %d (throttled create writes nothing)", got, budget)
	}
	if _, err := svc.CreateHome(ctx, "", "", "203.0.113.10"); err != nil {
		t.Fatalf("other IP create: %v", err)
	}

	now = start.Add(window)
	if _, err := svc.CreateHome(ctx, "", "", ip); err != nil {
		t.Fatalf("post-window create: %v", err)
	}
}
