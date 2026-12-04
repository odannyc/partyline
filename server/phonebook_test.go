package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// phonebookHome is a HomeService stand-in for the phonebook live-push tests. It
// returns success (or a configured error) for the mutating operations so the
// server handlers reach — or skip — the PHONEBOOK_CHANGED broadcast exactly as
// they would against the real service, without a database.
type phonebookHome struct {
	// mutateErr, when non-nil, is returned by Add/Update/Delete so a test can
	// assert a FAILED mutation does not broadcast.
	mutateErr error
}

func (h *phonebookHome) CreateHome(context.Context, string, models.HouseKey, string) (services.CreatedHome, error) {
	return services.CreatedHome{}, nil
}
func (h *phonebookHome) HomeName(context.Context, models.HomeNumber) (string, error) {
	return "", nil
}
func (h *phonebookHome) RenameHome(_ context.Context, _ models.HomeNumber, name string) (string, error) {
	return name, nil
}
func (h *phonebookHome) RekeyHome(context.Context, models.HomeNumber, models.HouseKey, models.HouseKey, string, string) error {
	return nil
}
func (h *phonebookHome) Login(context.Context, models.HomeNumber, models.HouseKey, string) (services.Session, error) {
	return services.Session{}, nil
}
func (h *phonebookHome) IdentifyMember(context.Context, models.HomeNumber, string) (models.Member, error) {
	return models.Member{}, nil
}
func (h *phonebookHome) AddContact(_ context.Context, home models.HomeNumber, name string, number models.HomeNumber) (models.Contact, error) {
	if h.mutateErr != nil {
		return models.Contact{}, h.mutateErr
	}
	return models.Contact{ID: "c1", Home: home, Name: name, Number: number}, nil
}
func (h *phonebookHome) ListContacts(context.Context, models.HomeNumber) ([]models.Contact, error) {
	return nil, nil
}
func (h *phonebookHome) UpdateContact(_ context.Context, home models.HomeNumber, id string, name string, number models.HomeNumber) (models.Contact, error) {
	if h.mutateErr != nil {
		return models.Contact{}, h.mutateErr
	}
	return models.Contact{ID: id, Home: home, Name: name, Number: number}, nil
}
func (h *phonebookHome) DeleteContact(context.Context, models.HomeNumber, string) error {
	return h.mutateErr
}

// expectPhonebookChanged reads frames on conn until a PHONEBOOK_CHANGED arrives
// (success) or the deadline passes (fatal). Other frames (e.g. an initial
// WHOS_HOME) are skipped so the assertion targets the signal specifically.
func expectPhonebookChanged(t *testing.T, conn *websocket.Conn, within time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("expectPhonebookChanged: %v", err)
		}
		var env inboundEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env.Type == msgTypePhonebookChanged {
			return
		}
	}
}

// expectNoPhonebookChanged asserts NO PHONEBOOK_CHANGED arrives on conn within
// the window (other frames tolerated). It proves cross-home isolation (another
// home's socket must never receive the signal) and the no-broadcast-on-failure
// property.
func expectNoPhonebookChanged(t *testing.T, conn *websocket.Conn, within time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			// A read timeout/closure with no signal seen is the success path.
			return
		}
		var env inboundEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		if env.Type == msgTypePhonebookChanged {
			t.Fatal("expectNoPhonebookChanged: received an unexpected PHONEBOOK_CHANGED")
		}
	}
}

// doPhonebookMutation drives one of the phonebook HTTP mutations through the
// server's full handler (auth + per-home gate + handler), authenticated for the
// owning home. It returns the recorded status so a test can confirm the
// mutation succeeded (or failed) before asserting the broadcast.
func doPhonebookMutation(t *testing.T, srv *Server, method, target, token, body string) int {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, reader)
	req.Header.Set("Cookie", cookieHeader(token))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec.Code
}

// TestPhonebookChangedBroadcastPerHome pins PR-D4 / D-PR-D4: a successful
// add/update/delete on a home's phonebook pushes a PHONEBOOK_CHANGED signal to
// THAT home's present members over the presence socket, and never to another
// home's members. It stands up one server whose hub hosts a live connection in
// each of two homes, drives each mutation through the real HTTP handler for the
// owning home, and asserts the owning home's socket receives the signal while
// the other home's socket does not.
func TestPhonebookChangedBroadcastPerHome(t *testing.T) {
	const ownerHome = models.HomeNumber(10061)
	const otherHome = models.HomeNumber(10062)

	auth := multiHomeAuth{byToken: map[string]models.AuthSession{
		"owner-token": {Home: ownerHome, MemberName: "owner", ExpiresAt: time.Now().Add(time.Hour)},
		"other-token": {Home: otherHome, MemberName: "other", ExpiresAt: time.Now().Add(time.Hour)},
	}}
	srv := New(Deps{
		Home:             &phonebookHome{},
		Presence:         newFakePresence(),
		Call:             fakeCall{},
		Auth:             auth,
		AllowedWSOrigins: []string{"localhost:5173", "127.0.0.1:5173"},
	})

	ts := httptest.NewServer(http.HandlerFunc(srv.hub.ServeWS))
	defer ts.Close()

	ownerConn := dialHubWS(t, ts.URL, "owner-token", callerBrowserMemberID)
	defer func() { _ = ownerConn.Close(websocket.StatusNormalClosure, "") }()
	otherConn := dialHubWS(t, ts.URL, "other-token", answererMemberID)
	defer func() { _ = otherConn.Close(websocket.StatusNormalClosure, "") }()

	// Both browsers must be registered before a mutation fans out.
	waitForConns(t, srv.hub, 2, 2*time.Second)

	mutations := []struct {
		name   string
		method string
		target string
		body   string
		want   int
	}{
		{
			name:   "add contact",
			method: http.MethodPost,
			target: "/api/homes/10061/phonebook",
			body:   `{"name":"Grandma","number":10099}`,
			want:   http.StatusCreated,
		},
		{
			name:   "update contact",
			method: http.MethodPut,
			target: "/api/homes/10061/phonebook/c1",
			body:   `{"name":"Grandma","number":10098}`,
			want:   http.StatusOK,
		},
		{
			name:   "delete contact",
			method: http.MethodDelete,
			target: "/api/homes/10061/phonebook/c1",
			body:   "",
			want:   http.StatusNoContent,
		},
	}

	for _, m := range mutations {
		t.Run(m.name, func(t *testing.T) {
			if got := doPhonebookMutation(t, srv, m.method, m.target, "owner-token", m.body); got != m.want {
				t.Fatalf("mutation status = %d, want %d", got, m.want)
			}
			// The owning home's socket receives the live signal...
			expectPhonebookChanged(t, ownerConn, 3*time.Second)
			// ...and the other home's socket must receive nothing (strictly
			// per-home; phonebooks never cross homes, Req 6.5).
			expectNoPhonebookChanged(t, otherConn, 300*time.Millisecond)
		})
	}
}

// TestPhonebookChangedNotBroadcastOnFailedMutation asserts a FAILED phonebook
// mutation (the service returns an error) does NOT push a PHONEBOOK_CHANGED
// signal: the broadcast only fires after a successful write.
func TestPhonebookChangedNotBroadcastOnFailedMutation(t *testing.T) {
	const ownerHome = models.HomeNumber(10071)

	auth := multiHomeAuth{byToken: map[string]models.AuthSession{
		"owner-token": {Home: ownerHome, MemberName: "owner", ExpiresAt: time.Now().Add(time.Hour)},
	}}
	srv := New(Deps{
		Home:             &phonebookHome{mutateErr: errors.New("boom")},
		Presence:         newFakePresence(),
		Call:             fakeCall{},
		Auth:             auth,
		AllowedWSOrigins: []string{"localhost:5173", "127.0.0.1:5173"},
	})

	ts := httptest.NewServer(http.HandlerFunc(srv.hub.ServeWS))
	defer ts.Close()

	ownerConn := dialHubWS(t, ts.URL, "owner-token", callerBrowserMemberID)
	defer func() { _ = ownerConn.Close(websocket.StatusNormalClosure, "") }()

	waitForConns(t, srv.hub, 1, 2*time.Second)

	// The add fails at the service; the handler returns an error status and must
	// NOT broadcast.
	if got := doPhonebookMutation(t, srv, http.MethodPost, "/api/homes/10071/phonebook", "owner-token", `{"name":"x","number":10099}`); got == http.StatusCreated {
		t.Fatalf("expected a non-201 status for a failed add, got %d", got)
	}
	expectNoPhonebookChanged(t, ownerConn, 300*time.Millisecond)
}
