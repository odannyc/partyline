package server

import (
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
)

// Voicemail endpoints (PR-F6 / D-PR-F6). After MACHINE_ANSWERED the caller's
// browser fetches the callee's greeting and uploads its recording here. Both
// routes are authenticated by the voicemail token in the path, NOT the session
// cookie: the caller is logged in to a different home than the one it leaves a
// message for. They are therefore registered outside withAuth and the
// home-match guard. The token is never logged (see redactPath).

const (
	// voicemailPathPrefix is the route prefix whose next segment is a token.
	voicemailPathPrefix = "/api/voicemail/"
	// voicemailDurationHeader optionally declares the recording length in
	// seconds (a non-negative decimal, e.g. "42.5"). The size limit is the
	// hard bound; this lets the server reject an over-long recording.
	voicemailDurationHeader = "X-Voicemail-Duration"
	// maxVoicemailTokenLen bounds the path segment before any lookup. Real
	// tokens are 43 characters.
	maxVoicemailTokenLen = 128
)

// voicemailToken reads the {token} path segment. An empty or oversize value is
// answered 404 without a lookup.
func voicemailToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	token := r.PathValue("token")
	if token == "" || len(token) > maxVoicemailTokenLen {
		writeError(w, http.StatusNotFound, "voicemail not found")
		return "", false
	}
	return token, true
}

// handleVoicemailGreeting streams the callee home's greeting for a valid
// voicemail token, with the greeting's stored content type. Downloading the
// greeting does not consume the token.
//
//	200 audio body (Content-Type = the greeting's type)
//	404 unknown token, or the home has no greeting
//	410 token expired or already used
func (s *Server) handleVoicemailGreeting(w http.ResponseWriter, r *http.Request) {
	token, ok := voicemailToken(w, r)
	if !ok {
		return
	}
	audio, contentType, err := s.deps.Machine.VoicemailGreeting(r.Context(), token)
	if err != nil {
		writeVoicemailError(w, err)
		return
	}
	defer func() { _ = audio.Close() }()

	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, audio)
}

// voicemailSavedResponse is the body of a successful upload.
type voicemailSavedResponse struct {
	Status string `json:"status"`
}

// handleVoicemailMessage accepts the caller's recorded message for a valid
// voicemail token. The body is the raw clip with its audio Content-Type (the
// MediaRecorder MIME type); X-Voicemail-Duration optionally declares its
// length in seconds.
//
//	201 {"status":"saved"}: one inbox message written, token spent
//	400 empty body, or a malformed X-Voicemail-Duration
//	404 unknown token
//	409 another upload with this token is in progress
//	410 token expired or already used
//	413 body over models.MaxMessageBytes, or declared duration over the limit
//	415 Content-Type is not an accepted audio type
//
// A failed save (500) leaves the token usable so the browser can retry.
func (s *Server) handleVoicemailMessage(w http.ResponseWriter, r *http.Request) {
	token, ok := voicemailToken(w, r)
	if !ok {
		return
	}
	// Refuse a declared oversize body before reading any of it.
	if r.ContentLength > models.MaxMessageBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "message is too large")
		return
	}
	duration, ok := parseVoicemailDuration(r.Header.Get(voicemailDurationHeader))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid "+voicemailDurationHeader+" header")
		return
	}

	// Cap the body at the limit + 1 so the service can tell "at the limit"
	// from "too large" with its own bounded read.
	body := http.MaxBytesReader(w, r.Body, models.MaxMessageBytes+1)
	defer func() { _ = body.Close() }()

	_, err := s.deps.Machine.LeaveVoicemail(r.Context(), token, services.VoicemailUpload{
		ContentType: r.Header.Get("Content-Type"),
		Duration:    duration,
		Audio:       body,
	})
	if err != nil {
		writeVoicemailError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, voicemailSavedResponse{Status: "saved"})
}

// parseVoicemailDuration parses the optional declared duration header. An
// absent header is zero (not declared); a negative, non-numeric, or non-finite
// value is invalid.
func parseVoicemailDuration(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, true
	}
	secs, err := strconv.ParseFloat(v, 64)
	if err != nil || secs < 0 || math.IsInf(secs, 0) || math.IsNaN(secs) || secs > 24*60*60 {
		return 0, false
	}
	return time.Duration(secs * float64(time.Second)), true
}

// writeVoicemailError maps the voicemail sentinels to status codes. Error
// messages never echo the token.
func writeVoicemailError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, services.ErrVoicemailNotFound):
		writeError(w, http.StatusNotFound, "voicemail not found")
	case errors.Is(err, services.ErrNoGreeting):
		writeError(w, http.StatusNotFound, "no greeting recorded")
	case errors.Is(err, services.ErrVoicemailGone):
		writeError(w, http.StatusGone, "voicemail expired or already used")
	case errors.Is(err, services.ErrVoicemailInProgress):
		writeError(w, http.StatusConflict, "message upload already in progress")
	case errors.Is(err, services.ErrVoicemailUnsupportedType):
		writeError(w, http.StatusUnsupportedMediaType, "message must be an audio clip")
	case errors.Is(err, services.ErrVoicemailEmpty):
		writeError(w, http.StatusBadRequest, "message recording is empty")
	case errors.Is(err, services.ErrVoicemailTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "message is too large")
	case errors.Is(err, services.ErrVoicemailTooLong):
		writeError(w, http.StatusRequestEntityTooLarge, "message is too long")
	default:
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "message is too large")
			return
		}
		log.Printf("voicemail: %v", err)
		writeError(w, http.StatusInternalServerError, "could not save message")
	}
}

// redactPath hides the voicemail token in a request path before it is logged,
// so "/api/voicemail/<token>/message" logs as "/api/voicemail/:token/message".
func redactPath(p string) string {
	rest, ok := strings.CutPrefix(p, voicemailPathPrefix)
	if !ok || rest == "" {
		return p
	}
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return voicemailPathPrefix + ":token" + rest[i:]
	}
	return voicemailPathPrefix + ":token"
}
