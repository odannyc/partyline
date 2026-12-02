package server

import (
	"errors"
	"io"
	"net/http"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// greetingResponse is the wire shape of a saved greeting. The id and createdAt
// let the frontend confirm the save; the audio itself lives on the storage
// volume and is streamed back by the playback endpoint (wired with the inbox in
// a later task).
type greetingResponse struct {
	ID          string `json:"id"`
	HomeNumber  int    `json:"homeNumber"`
	ContentType string `json:"contentType"`
	CreatedAt   string `json:"createdAt"`
}

func greetingToResponse(g models.Greeting) greetingResponse {
	return greetingResponse{
		ID:          g.ID,
		HomeNumber:  int(g.Home),
		ContentType: g.ContentType,
		CreatedAt:   g.CreatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
	}
}

// handleSaveGreeting stores a home's single outgoing greeting from a recorded
// audio upload. The recorder posts the raw clip as the request body with the
// audio Content-Type (the MediaRecorder MIME type, e.g. "audio/webm"); the body
// is capped so an oversize upload is rejected at the edge before buffering, and
// the service re-validates type + size and replaces any previous greeting
// (Req 13.2, 13.3, 13.4).
func (s *Server) handleSaveGreeting(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	contentType := r.Header.Get("Content-Type")

	// Cap the request body so a runaway upload can neither exhaust memory nor
	// outlast the service's own size check. The +1 lets the service distinguish
	// "exactly at the limit" from "too large" via its streaming read.
	body := http.MaxBytesReader(w, r.Body, models.MaxGreetingBytes+1)
	defer func() { _ = body.Close() }()

	greeting, err := s.deps.Machine.SaveGreeting(r.Context(), home, contentType, body)
	if err != nil {
		writeGreetingError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, greetingToResponse(greeting))
}

// handleGetGreeting streams the home's custom greeting so a member can review
// it after a refresh (PR-H1). The recorded time is sent as Last-Modified; the
// response is never cached so a re-record or reset shows at once.
//
//	200 audio body (Content-Type = the stored type, Last-Modified = recorded at)
//	404 the home uses the default greeting
func (s *Server) handleGetGreeting(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	greeting, audio, err := s.deps.Machine.OpenGreeting(r.Context(), home)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrNoGreeting):
			writeError(w, http.StatusNotFound, "no greeting recorded")
		case errors.Is(err, services.ErrNumberNotInService):
			writeError(w, http.StatusNotFound, "number not in service")
		default:
			writeError(w, http.StatusInternalServerError, "could not load greeting")
		}
		return
	}
	defer func() { _ = audio.Close() }()

	contentType := greeting.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	if !greeting.CreatedAt.IsZero() {
		w.Header().Set("Last-Modified", greeting.CreatedAt.UTC().Format(http.TimeFormat))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, audio)
}

// handleDeleteGreeting switches the home back to the default greeting (PR-H1):
// the stored greeting and its audio are removed, so callers hear the default
// prompt. Idempotent: 204 whether or not a custom greeting existed.
func (s *Server) handleDeleteGreeting(w http.ResponseWriter, r *http.Request) {
	home, ok := homeNumberFromPath(w, r)
	if !ok {
		return
	}
	if err := s.deps.Machine.DeleteGreeting(r.Context(), home); err != nil {
		if errors.Is(err, services.ErrNumberNotInService) {
			writeError(w, http.StatusNotFound, "number not in service")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not reset greeting")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// writeGreetingError maps the MachineService greeting sentinels to HTTP status
// codes: an invalid upload (bad type / empty / oversize) -> 400, an unknown
// home -> 404. A too-large body surfaces from MaxBytesReader as a generic read
// error, which the service wraps; it is reported as 400 (invalid upload) too.
func writeGreetingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, services.ErrInvalidGreeting):
		writeError(w, http.StatusBadRequest, "greeting must be an audio clip within the size limit")
	case errors.Is(err, services.ErrNumberNotInService):
		writeError(w, http.StatusNotFound, "number not in service")
	default:
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusBadRequest, "greeting is too large")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not save greeting")
	}
}
