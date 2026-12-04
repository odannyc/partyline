package services

import (
	"context"
	"errors"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// homeService is the default HomeService implementation. Its dependencies are
// injected via NewHomeService from the composition root.
type homeService struct {
	homes     store.HomeStore
	members   store.MemberStore
	phonebook store.PhonebookStore
	// limiter is the per-IP budget shared by Login and RekeyHome.
	limiter *loginRateLimiter
	// createLimiter is the separate per-IP budget for CreateHome.
	createLimiter *loginRateLimiter
}

// NewHomeService constructs a HomeService over the given stores, using the
// default per-home login rate-limit policy (see defaultLoginBudget /
// defaultLoginWindow). The composition root uses this; tests that need to
// drive the limiter deterministically use newHomeServiceWithLimiter.
func NewHomeService(homes store.HomeStore, members store.MemberStore, phonebook store.PhonebookStore) HomeService {
	return newHomeServiceWithLimiter(homes, members, phonebook, newLoginRateLimiter(defaultLoginBudget, defaultLoginWindow, nil))
}

// newHomeServiceWithLimiter constructs a HomeService with an explicit login
// rate limiter. It exists so unit tests (task 2.3) can inject a limiter with a
// controllable clock and tuned budget/window to exercise throttling and the
// post-window reset without sleeping.
func newHomeServiceWithLimiter(homes store.HomeStore, members store.MemberStore, phonebook store.PhonebookStore, limiter *loginRateLimiter) *homeService {
	return &homeService{
		homes:         homes,
		members:       members,
		phonebook:     phonebook,
		limiter:       limiter,
		createLimiter: newLoginRateLimiter(defaultCreateHomeBudget, defaultCreateHomeWindow, nil),
	}
}

// CreateHome registers a new home (PR-G7). The name is trimmed; an empty name
// creates an unnamed home (the demo seed and older API clients send none),
// while a non-empty one must be 1..models.MaxHomeNameLen characters. A
// member-chosen key must normalize to 8 hex characters; an empty key falls
// back to a generated one. Both are validated BEFORE any hashing or
// persistence, so a rejected request writes nothing.
//
// A valid request is then charged against the client IP's create-home budget
// (ErrThrottled once spent), before any bcrypt work, so a script cannot loop
// home creation. A rejected body costs no budget.
func (s *homeService) CreateHome(ctx context.Context, name string, chosenKey models.HouseKey, ip string) (CreatedHome, error) {
	name = models.NormalizeHomeName(name)
	if name != "" && !models.ValidHomeName(name) {
		return CreatedHome{}, ErrInvalidHomeName
	}
	key, err := resolveHouseKey(chosenKey)
	if err != nil {
		return CreatedHome{}, err
	}
	if s.createLimiter.exceeded(ip) {
		return CreatedHome{}, ErrThrottled
	}
	s.createLimiter.record(ip)
	// Persist ONLY the key's hash and return the plaintext exactly once. The
	// plaintext is never stored or logged: it lives only in the returned
	// CreatedHome, which the caller surfaces to the creator with "write this
	// down" guidance (it will not be shown again).
	keyHash, err := hashKey(key)
	if err != nil {
		return CreatedHome{}, err
	}

	// Allocate a RANDOM, non-guessable 5-digit Home Number in the application
	// layer (PR-2) rather than a database sequence. The number is inserted with
	// the key hash; the homes primary key enforces uniqueness, so a collision
	// surfaces as store.ErrHomeNumberTaken and we simply pick a fresh number and
	// retry. The loop is bounded so CreateHome always terminates.
	for attempt := 0; attempt < maxHomeNumberAttempts; attempt++ {
		number := randomHomeNumber()
		err := s.homes.CreateHome(ctx, number, name, keyHash)
		if err == nil {
			return CreatedHome{Number: number, Name: name, Key: string(key)}, nil
		}
		if errors.Is(err, store.ErrHomeNumberTaken) {
			continue // collision: regenerate and retry
		}
		return CreatedHome{}, err
	}
	return CreatedHome{}, ErrHomeNumberUnavailable
}

// resolveHouseKey returns the canonical key a new home will use: the
// member-chosen key normalized (hyphens/whitespace stripped, uppercased) when
// one is given, or a freshly generated key when chosen is empty. A chosen key
// that is not 8 hex characters after normalization is ErrInvalidHouseKey.
func resolveHouseKey(chosen models.HouseKey) (models.HouseKey, error) {
	if chosen == "" {
		return generateHouseKey()
	}
	if !chosen.Valid() {
		return "", ErrInvalidHouseKey
	}
	return chosen.Normalized(), nil
}

// HomeName returns home's display name ("" for an unnamed home). An unknown
// home is ErrNumberNotInService. It is display data only (header, caller ID)
// and reveals nothing secret: the caller is already authenticated for home.
func (s *homeService) HomeName(ctx context.Context, home models.HomeNumber) (string, error) {
	h, err := s.homes.GetHome(ctx, home)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", ErrNumberNotInService
		}
		return "", err
	}
	return h.Name, nil
}

// Login authenticates a member into a home with the shared house key. The
// per-IP rate limiter is consulted FIRST: when a client IP's attempt budget is
// exceeded the request is throttled before any key verification work is done.
// Otherwise the attempt is recorded, the home is looked up, and the key is
// verified against the stored hash. The key is normalized before verification
// so a user typing "13a4-b82f" still logs in.
//
// To avoid leaking which Home Numbers exist (PR-4 / D-PR-4), an UNKNOWN home
// number is rejected with the SAME ErrInvalidKey a wrong key returns — the two
// outcomes are indistinguishable to the client. To also deny the timing
// side-channel that would otherwise reveal existence (the not-found branch
// would skip the ~bcrypt cost), the unknown-home path runs a dummy bcrypt
// comparison against a throwaway hash before returning ErrInvalidKey, so it
// takes similar time to the wrong-key path. The dial path keeps its distinct
// "number not in service" behavior (Req 12.2); only login is hardened here.
func (s *homeService) Login(ctx context.Context, home models.HomeNumber, key models.HouseKey, ip string) (Session, error) {
	if s.limiter.exceeded(ip) {
		return Session{}, ErrThrottled
	}
	s.limiter.record(ip)

	h, err := s.homes.GetHome(ctx, home)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// Equalize timing with the wrong-key path so an unknown home is
			// indistinguishable from a wrong key by response time as well as by
			// error, then reject as an invalid key (no existence leak).
			verifyKey(key, dummyLoginKeyHash)
			return Session{}, ErrInvalidKey
		}
		return Session{}, err
	}

	if !verifyKey(key, h.KeyHash) {
		return Session{}, ErrInvalidKey
	}
	return Session{Home: home, HomeName: h.Name}, nil
}

// RenameHome sets home's display name (PR-H4). Unlike CreateHome, a blank name
// is rejected: an existing home is renamed to 1..50 characters, never back to
// unnamed.
func (s *homeService) RenameHome(ctx context.Context, home models.HomeNumber, name string) (string, error) {
	name = models.NormalizeHomeName(name)
	if !models.ValidHomeName(name) {
		return "", ErrInvalidHomeName
	}
	if err := s.homes.RenameHome(ctx, home, name); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", ErrNumberNotInService
		}
		return "", err
	}
	return name, nil
}

// RekeyHome replaces home's house key (PR-H4). The new key is validated first
// so a typo costs no limiter budget and no bcrypt work. The current key is
// then checked exactly like Login: the per-IP limiter is consulted and charged
// before verification, so guessing the current key here is throttled the same
// way as guessing it on the login screen. On success the store swaps the hash
// and revokes the home's other sessions in one transaction.
func (s *homeService) RekeyHome(ctx context.Context, home models.HomeNumber, currentKey, newKey models.HouseKey, keepSessionToken string, ip string) error {
	if !newKey.Valid() {
		return ErrInvalidHouseKey
	}
	if s.limiter.exceeded(ip) {
		return ErrThrottled
	}
	s.limiter.record(ip)

	h, err := s.homes.GetHome(ctx, home)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrNumberNotInService
		}
		return err
	}
	if !verifyKey(currentKey, h.KeyHash) {
		return ErrInvalidKey
	}
	newHash, err := hashKey(newKey.Normalized())
	if err != nil {
		return err
	}
	if err := s.homes.RekeyHome(ctx, home, newHash, hashToken(keepSessionToken)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrNumberNotInService
		}
		return err
	}
	return nil
}

// IdentifyMember establishes a member identity scoped to a home from a freeform
// name. There is no per-member password: the pair (home, name) IS the identity.
// The name must be 1..models.MaxMemberNameLen characters after trimming (PR-7):
// an empty (or whitespace-only) name is rejected with ErrEmptyName and a name
// that exceeds the upper bound is rejected with ErrNameTooLong, so the UI can
// re-prompt with the right message. models.ValidMemberName is the single source
// of truth for the bound; this only distinguishes the two failure modes for a
// clearer message. Otherwise the name is normalized and upserted: a name already
// used in this home resolves to the returning member (same identity), while a
// new name is accepted freeform as a fresh member. The store's unique
// (home, name) key makes the upsert idempotent, so re-identifying never
// duplicates a member.
func (s *homeService) IdentifyMember(ctx context.Context, home models.HomeNumber, name string) (models.Member, error) {
	normalized := models.NormalizeMemberName(name)
	if !models.ValidMemberName(normalized) {
		// Distinguish the two rejection reasons purely for the message: an empty
		// name needs "enter a name", a too-long one needs the length bound.
		if normalized == "" {
			return models.Member{}, ErrEmptyName
		}
		return models.Member{}, ErrNameTooLong
	}
	member, err := s.members.UpsertMember(ctx, home, normalized)
	if err != nil {
		return models.Member{}, err
	}
	return member, nil
}

// validateContact normalizes the proposed name and checks both invariants a
// phonebook contact must satisfy before it is stored or edited: the name must
// be non-empty (freeform otherwise) and the target must be a valid 5-digit
// Home Number (>= MinHomeNumber). It returns the normalized name on success, or
// ErrEmptyName / ErrInvalidContactNumber (Req 6.6) on failure. Centralizing the
// rules keeps AddContact and UpdateContact consistent.
func validateContact(name string, number models.HomeNumber) (string, error) {
	normalized := models.NormalizeContactName(name)
	if normalized == "" {
		return "", ErrEmptyName
	}
	if !number.Valid() {
		return "", ErrInvalidContactNumber
	}
	return normalized, nil
}

// AddContact saves a contact to the OWNING home's phonebook. The contact is
// scoped to home: the store filters every read and write by home_number, so a
// contact can never land in — or be read from — another home's phonebook
// (Req 6.1, 6.5). An empty name is rejected (ErrEmptyName) and a target that is
// not a valid 5-digit Home Number is rejected (ErrInvalidContactNumber, Req 6.6)
// BEFORE any persistence.
func (s *homeService) AddContact(ctx context.Context, home models.HomeNumber, name string, number models.HomeNumber) (models.Contact, error) {
	normalized, err := validateContact(name, number)
	if err != nil {
		return models.Contact{}, err
	}
	return s.phonebook.AddContact(ctx, home, normalized, number)
}

// ListContacts returns the owning home's phonebook contacts (Req 6.2). The
// store scopes the query to home_number, so this never exposes another home's
// contacts — the phonebook is per-home, not a global directory (Req 6.5).
func (s *homeService) ListContacts(ctx context.Context, home models.HomeNumber) ([]models.Contact, error) {
	return s.phonebook.ListContacts(ctx, home)
}

// UpdateContact edits a contact in the owning home's phonebook (Req 6.3). It
// applies the same name/number validation as AddContact and scopes the edit to
// home, so a home can only ever change its own contacts. An id that does not
// belong to home resolves to ErrContactNotFound.
func (s *homeService) UpdateContact(ctx context.Context, home models.HomeNumber, id string, name string, number models.HomeNumber) (models.Contact, error) {
	normalized, err := validateContact(name, number)
	if err != nil {
		return models.Contact{}, err
	}
	contact, err := s.phonebook.UpdateContact(ctx, home, id, normalized, number)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return models.Contact{}, ErrContactNotFound
		}
		return models.Contact{}, err
	}
	return contact, nil
}

// DeleteContact removes a contact from the owning home's phonebook (Req 6.3).
// The delete is scoped to home, so a home can only remove its own contacts; an
// id that does not belong to home resolves to ErrContactNotFound.
func (s *homeService) DeleteContact(ctx context.Context, home models.HomeNumber, id string) error {
	if err := s.phonebook.DeleteContact(ctx, home, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrContactNotFound
		}
		return err
	}
	return nil
}
