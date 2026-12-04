package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// renameHomeRequest is the body of PATCH /api/homes/{home} (PR-H4).
type renameHomeRequest struct {
	Name string `json:"name"`
}

// renameHomeResponse echoes the home after a rename. The home number never
// changes; homeName is the normalized (trimmed) name.
type renameHomeResponse struct {
	HomeNumber int    `json:"homeNumber"`
	HomeName   string `json:"homeName"`
}

// rekeyHomeRequest is the body of POST /api/homes/{home}/rekey (PR-H4).
type rekeyHomeRequest struct {
	CurrentKey string `json:"currentKey"`
	NewKey     string `json:"newKey"`
}

// msgWrongCurrentKey is the 401 message for a rekey with a wrong current key.
const msgWrongCurrentKey = "current house key is wrong"

// handleRenameHome renames the session's home (PR-H4). It is mounted behind
// protectedHome, so the session is valid and matches {home}. On success every
// live connection of the home gets HOME_UPDATED so its header changes right
// away; later RINGs look the name up and carry it automatically.
func (s *Server) handleRenameHome(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	var req renameHomeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	name, err := s.deps.Home.RenameHome(r.Context(), home, req.Name)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrInvalidHomeName):
			writeError(w, http.StatusBadRequest, msgInvalidHomeName)
		case errors.Is(err, services.ErrNumberNotInService):
			writeError(w, http.StatusNotFound, "home not found")
		default:
			writeError(w, http.StatusInternalServerError, "could not rename home")
		}
		return
	}
	s.hub.BroadcastHomeUpdated(home, name)
	writeJSON(w, http.StatusOK, renameHomeResponse{HomeNumber: int(home), HomeName: name})
}

// handleRekeyHome replaces the home's house key (PR-H4). The presenting
// session is kept; every other login session of the home is revoked in the
// same transaction as the key change, and the hub then tells those browsers'
// sockets SESSION_REVOKED and closes them. Status codes: 400 bad new key, 401
// wrong current key, 429 throttled (the login limiter, keyed by client IP),
// 204 on success. A new key equal to the current key is accepted.
func (s *Server) handleRekeyHome(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	var req rekeyHomeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	token := sessionTokenFromRequest(r)
	err := s.deps.Home.RekeyHome(r.Context(), home,
		models.HouseKey(req.CurrentKey), models.HouseKey(req.NewKey), token, clientIP(r, s.deps.ClientIPHeader))
	if err != nil {
		switch {
		case errors.Is(err, services.ErrInvalidHouseKey):
			writeError(w, http.StatusBadRequest, msgInvalidHouseKey)
		case errors.Is(err, services.ErrInvalidKey):
			writeError(w, http.StatusUnauthorized, msgWrongCurrentKey)
		case errors.Is(err, services.ErrThrottled):
			writeError(w, http.StatusTooManyRequests, "too many attempts, slow down")
		case errors.Is(err, services.ErrNumberNotInService):
			writeError(w, http.StatusNotFound, "home not found")
		default:
			writeError(w, http.StatusInternalServerError, "could not change the house key")
		}
		return
	}
	s.hub.RevokeSessions(home, services.SessionTokenHash(token), sessionRevokedReasonRekeyed)
	w.WriteHeader(http.StatusNoContent)
}
