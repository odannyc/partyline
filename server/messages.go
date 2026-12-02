package server

import (
	"errors"
	"io"
	"net/http"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// messageResponse is the wire shape of a single inbox message. The id lets the
// frontend address a message for play/delete; fromHome is the caller's origin
// Home Number (null when unknown/withheld); played drives the per-message
// "new" styling and, in aggregate, the message-waiting light.
type messageResponse struct {
	ID         string `json:"id"`
	HomeNumber int    `json:"homeNumber"`
	FromHome   *int   `json:"fromHome"`
	Played     bool   `json:"played"`
	CreatedAt  string `json:"createdAt"`
}

func messageToResponse(m models.Message) messageResponse {
	resp := messageResponse{
		ID:         m.ID,
		HomeNumber: int(m.Home),
		Played:     m.Played,
		CreatedAt:  m.CreatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
	}
	if m.FromHome != nil {
		from := int(*m.FromHome)
		resp.FromHome = &from
	}
	return resp
}

// writeMessageError maps the MachineService inbox sentinels to HTTP status
// codes: an unknown home -> 404, a message id that does not belong to the home
// -> 404. Keeping the mapping in one place keeps the inbox handlers thin.
func writeMessageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, services.ErrNumberNotInService):
		writeError(w, http.StatusNotFound, "number not in service")
	case errors.Is(err, services.ErrMessageNotFound):
		writeError(w, http.StatusNotFound, "message not found")
	default:
		writeError(w, http.StatusInternalServerError, "inbox operation failed")
	}
}

// handleListMessages returns the owning home's inbox (Req 15.1). The service
// scopes the read to the home in the path, so this never exposes another home's
// messages.
func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	messages, err := s.deps.Machine.ListMessages(r.Context(), home)
	if err != nil {
		writeMessageError(w, err)
		return
	}
	out := make([]messageResponse, 0, len(messages))
	for _, m := range messages {
		out = append(out, messageToResponse(m))
	}
	writeJSON(w, http.StatusOK, out)
}

// handlePlayMessage streams back a message's recorded audio for playback (Req
// 15.2). Playing marks the message played and recomputes the message-waiting
// indicator, so the message light clears once the home's last unplayed message
// has been played (Req 15.5). An id that does not belong to the home yields 404.
func (s *Server) handlePlayMessage(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	audio, err := s.deps.Machine.PlayMessage(r.Context(), home, id)
	if err != nil {
		writeMessageError(w, err)
		return
	}
	defer func() { _ = audio.Close() }()

	// The stored clip is audio; serve it as an octet stream so the browser can
	// feed it to an <audio> element without the server guessing the container.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, audio)
}

// handleDeleteMessage removes a message from the owning home's inbox (Req 15.3),
// scoped to the home in the path, then the service recomputes the
// message-waiting indicator (Req 15.5). A 204 signals success; an id that does
// not belong to the home yields 404.
func (s *Server) handleDeleteMessage(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.deps.Machine.DeleteMessage(r.Context(), home, id); err != nil {
		writeMessageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
