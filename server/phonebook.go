package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// contactResponse is the wire shape of a single phonebook contact. The id lets
// the frontend address a contact for edit/delete; number is the dialable target
// Home Number (dial-from-phonebook uses it directly).
type contactResponse struct {
	ID         string `json:"id"`
	HomeNumber int    `json:"homeNumber"`
	Name       string `json:"name"`
	Number     int    `json:"number"`
}

// contactRequest is the wire shape of a create/edit. The phonebook is per-home,
// so the owning home comes from the URL path (/api/homes/{home}/phonebook); the
// body carries only the contact fields a member can set.
type contactRequest struct {
	Name   string `json:"name"`
	Number int    `json:"number"`
}

func contactToResponse(c models.Contact) contactResponse {
	return contactResponse{
		ID:         c.ID,
		HomeNumber: int(c.Home),
		Name:       c.Name,
		Number:     int(c.Number),
	}
}

// homeNumberFromPath reads the {home} path value as a Home Number. It reports a
// 400 and returns ok=false when the segment is not a number, so handlers can
// bail early.
func homeNumberFromPath(w http.ResponseWriter, r *http.Request) (models.HomeNumber, bool) {
	raw := r.PathValue("home")
	n, err := strconv.Atoi(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid home number")
		return 0, false
	}
	return models.HomeNumber(n), true
}

// writePhonebookError maps the HomeService phonebook sentinels to HTTP status
// codes: invalid target number / empty name -> 400, contact not found -> 404.
// Keeping the mapping in one place keeps the create/edit/delete handlers thin.
func writePhonebookError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, services.ErrInvalidContactNumber):
		writeError(w, http.StatusBadRequest, "contact number must be a valid 5-digit home number")
	case errors.Is(err, services.ErrEmptyName):
		writeError(w, http.StatusBadRequest, "please enter a name")
	case errors.Is(err, services.ErrContactNotFound):
		writeError(w, http.StatusNotFound, "contact not found")
	default:
		writeError(w, http.StatusInternalServerError, "phonebook operation failed")
	}
}

// handleListContacts returns the owning home's phonebook. The service scopes
// the read to the home in the path, so this never exposes another home's
// contacts — the phonebook is per-home, not a global directory (Req 6.2, 6.5).
func (s *Server) handleListContacts(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	contacts, err := s.deps.Home.ListContacts(r.Context(), home)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not list contacts")
		return
	}
	out := make([]contactResponse, 0, len(contacts))
	for _, c := range contacts {
		out = append(out, contactToResponse(c))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAddContact saves a new contact to the owning home's phonebook, rejecting
// an empty name or an invalid 5-digit target number (Req 6.1, 6.6).
func (s *Server) handleAddContact(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	var req contactRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	contact, err := s.deps.Home.AddContact(r.Context(), home, req.Name, models.HomeNumber(req.Number))
	if err != nil {
		writePhonebookError(w, err)
		return
	}
	// Push a live PHONEBOOK_CHANGED signal to the owning home's present members
	// so their phonebook UI re-fetches without a manual refresh (PR-D4). Scoped
	// strictly to this home; never broadcast on a failed mutation (handled by
	// the early return above).
	s.hub.BroadcastPhonebookChanged(home)
	writeJSON(w, http.StatusCreated, contactToResponse(contact))
}

// handleUpdateContact edits one of the owning home's contacts in place (Req
// 6.3). The edit is scoped to the home in the path, so a home can only change
// its own contacts; an id that does not belong to the home yields 404.
func (s *Server) handleUpdateContact(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	var req contactRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	contact, err := s.deps.Home.UpdateContact(r.Context(), home, id, req.Name, models.HomeNumber(req.Number))
	if err != nil {
		writePhonebookError(w, err)
		return
	}
	// Live phonebook sync (PR-D4): signal this home's members to re-fetch. Only
	// after a successful edit (the error path returned above).
	s.hub.BroadcastPhonebookChanged(home)
	writeJSON(w, http.StatusOK, contactToResponse(contact))
}

// handleDeleteContact removes one of the owning home's contacts (Req 6.3),
// scoped to the home in the path. A 204 signals success; an unknown id yields
// 404.
func (s *Server) handleDeleteContact(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.deps.Home.DeleteContact(r.Context(), home, id); err != nil {
		writePhonebookError(w, err)
		return
	}
	// Live phonebook sync (PR-D4): signal this home's members to re-fetch. Only
	// after a successful delete (the error path returned above).
	s.hub.BroadcastPhonebookChanged(home)
	w.WriteHeader(http.StatusNoContent)
}
