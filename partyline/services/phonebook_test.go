package services

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// inMemoryPhonebookStore is a stateful stand-in for store.PhonebookStore that
// mirrors the Postgres backing's home-scoping contract: every read and write is
// filtered by home_number, so one home can never see or mutate another home's
// contacts. It hands out sequential ids and keeps insertion order so tests can
// assert exactly what a home holds.
type inMemoryPhonebookStore struct {
	mu       sync.Mutex
	nextID   int
	contacts []models.Contact
}

func newInMemoryPhonebookStore() *inMemoryPhonebookStore {
	return &inMemoryPhonebookStore{}
}

func (p *inMemoryPhonebookStore) AddContact(_ context.Context, home models.HomeNumber, name string, number models.HomeNumber) (models.Contact, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextID++
	c := models.Contact{
		ID:     "contact-" + itoa(p.nextID),
		Home:   home,
		Name:   name,
		Number: number,
	}
	p.contacts = append(p.contacts, c)
	return c, nil
}

func (p *inMemoryPhonebookStore) ListContacts(_ context.Context, home models.HomeNumber) ([]models.Contact, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []models.Contact{}
	for _, c := range p.contacts {
		if c.Home == home { // home scoping: never leak another home's contacts
			out = append(out, c)
		}
	}
	return out, nil
}

func (p *inMemoryPhonebookStore) UpdateContact(_ context.Context, home models.HomeNumber, id string, name string, number models.HomeNumber) (models.Contact, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, c := range p.contacts {
		// Match on BOTH id and home so a home can only edit its own contacts.
		if c.ID == id && c.Home == home {
			p.contacts[i].Name = name
			p.contacts[i].Number = number
			return p.contacts[i], nil
		}
	}
	return models.Contact{}, store.ErrNotFound
}

func (p *inMemoryPhonebookStore) DeleteContact(_ context.Context, home models.HomeNumber, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, c := range p.contacts {
		if c.ID == id && c.Home == home {
			p.contacts = append(p.contacts[:i], p.contacts[i+1:]...)
			return nil
		}
	}
	return store.ErrNotFound
}

// itoa is a tiny helper so the fake store avoids importing strconv at call
// sites; it keeps contact ids readable in failure messages.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func newPhonebookService(pb store.PhonebookStore) HomeService {
	return NewHomeService(newFakeHomeStore(), fakeMemberStore{}, pb)
}

// TestAddContactValidation covers Requirement 6.1 (a valid name + 5-digit
// number is stored) and 6.6 (an invalid target number is rejected), plus the
// empty-name guard. Table-driven per the plan.
func TestAddContactValidation(t *testing.T) {
	const home = models.HomeNumber(10001)

	tests := []struct {
		name       string
		contact    string
		number     models.HomeNumber
		wantErr    error
		wantStored bool
		wantName   string // normalized name expected on the stored contact
	}{
		{
			name:       "valid name and 5-digit number is stored",
			contact:    "Mom",
			number:     10002,
			wantStored: true,
			wantName:   "Mom",
		},
		{
			name:       "name is trimmed before storing",
			contact:    "  Grandma  ",
			number:     54321,
			wantStored: true,
			wantName:   "Grandma",
		},
		{
			name:    "number below the minimum is rejected",
			contact: "TooLow",
			number:  9999,
			wantErr: ErrInvalidContactNumber,
		},
		{
			name:    "zero number is rejected",
			contact: "Zero",
			number:  0,
			wantErr: ErrInvalidContactNumber,
		},
		{
			name:    "empty name is rejected",
			contact: "   ",
			number:  10002,
			wantErr: ErrEmptyName,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pb := newInMemoryPhonebookStore()
			svc := newPhonebookService(pb)

			got, err := svc.AddContact(context.Background(), home, tt.contact, tt.number)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("AddContact err = %v, want %v", err, tt.wantErr)
				}
				// A rejected contact must never be persisted.
				if contacts, _ := svc.ListContacts(context.Background(), home); len(contacts) != 0 {
					t.Fatalf("rejected contact was persisted: %+v", contacts)
				}
				return
			}
			if err != nil {
				t.Fatalf("AddContact unexpected err: %v", err)
			}
			if got.Name != tt.wantName {
				t.Fatalf("stored name = %q, want %q", got.Name, tt.wantName)
			}
			if got.Number != tt.number {
				t.Fatalf("stored number = %d, want %d", got.Number, tt.number)
			}
			if got.Home != home {
				t.Fatalf("stored contact home = %d, want %d", got.Home, home)
			}
		})
	}
}

// TestPhonebookIsHomeScoped covers Requirements 6.2 and 6.5: a home only ever
// sees its OWN contacts (never a global directory), and edits/deletes against
// a contact belonging to a different home are rejected as not found.
func TestPhonebookIsHomeScoped(t *testing.T) {
	const homeA = models.HomeNumber(10001)
	const homeB = models.HomeNumber(10002)

	pb := newInMemoryPhonebookStore()
	svc := newPhonebookService(pb)
	ctx := context.Background()

	aContact, err := svc.AddContact(ctx, homeA, "A's Friend", 20001)
	if err != nil {
		t.Fatalf("add for A: %v", err)
	}
	if _, err := svc.AddContact(ctx, homeB, "B's Friend", 20002); err != nil {
		t.Fatalf("add for B: %v", err)
	}

	// Each home sees only its own single contact.
	aList, err := svc.ListContacts(ctx, homeA)
	if err != nil {
		t.Fatalf("list A: %v", err)
	}
	if len(aList) != 1 || aList[0].Name != "A's Friend" {
		t.Fatalf("home A list = %+v, want only its own contact", aList)
	}
	bList, err := svc.ListContacts(ctx, homeB)
	if err != nil {
		t.Fatalf("list B: %v", err)
	}
	if len(bList) != 1 || bList[0].Name != "B's Friend" {
		t.Fatalf("home B list = %+v, want only its own contact", bList)
	}

	// Home B cannot edit home A's contact (scoping == not found).
	if _, err := svc.UpdateContact(ctx, homeB, aContact.ID, "Hijack", 30000); !errors.Is(err, ErrContactNotFound) {
		t.Fatalf("cross-home update err = %v, want ErrContactNotFound", err)
	}
	// Home B cannot delete home A's contact either.
	if err := svc.DeleteContact(ctx, homeB, aContact.ID); !errors.Is(err, ErrContactNotFound) {
		t.Fatalf("cross-home delete err = %v, want ErrContactNotFound", err)
	}
	// Home A's contact is untouched after the cross-home attempts.
	aList, _ = svc.ListContacts(ctx, homeA)
	if len(aList) != 1 || aList[0].Name != "A's Friend" || aList[0].Number != 20001 {
		t.Fatalf("home A contact was disturbed by cross-home ops: %+v", aList)
	}
}

// TestUpdateAndDeleteContact covers Requirement 6.3: a present member can edit
// and remove the home's own contacts, with the same validation as add.
func TestUpdateAndDeleteContact(t *testing.T) {
	const home = models.HomeNumber(10001)

	pb := newInMemoryPhonebookStore()
	svc := newPhonebookService(pb)
	ctx := context.Background()

	c, err := svc.AddContact(ctx, home, "Dentist", 11111)
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	// A successful edit changes name and number in place.
	updated, err := svc.UpdateContact(ctx, home, c.ID, "New Dentist", 22222)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Name != "New Dentist" || updated.Number != 22222 {
		t.Fatalf("update result = %+v, want name/number changed", updated)
	}

	// Edit validation mirrors add: an invalid number is rejected.
	if _, err := svc.UpdateContact(ctx, home, c.ID, "Bad", 123); !errors.Is(err, ErrInvalidContactNumber) {
		t.Fatalf("update with bad number err = %v, want ErrInvalidContactNumber", err)
	}

	// Editing/deleting an unknown id is not found.
	if _, err := svc.UpdateContact(ctx, home, "contact-999", "Ghost", 33333); !errors.Is(err, ErrContactNotFound) {
		t.Fatalf("update unknown id err = %v, want ErrContactNotFound", err)
	}
	if err := svc.DeleteContact(ctx, home, "contact-999"); !errors.Is(err, ErrContactNotFound) {
		t.Fatalf("delete unknown id err = %v, want ErrContactNotFound", err)
	}

	// Delete removes the contact from the home's list.
	if err := svc.DeleteContact(ctx, home, c.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	list, _ := svc.ListContacts(ctx, home)
	if len(list) != 0 {
		t.Fatalf("after delete list = %+v, want empty", list)
	}
}
