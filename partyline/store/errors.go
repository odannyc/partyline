package store

import "errors"

// ErrNotFound is returned by store implementations when a requested row does
// not exist. Services translate this into domain-level errors (e.g. "number not
// in service") rather than leaking storage concerns outward.
var ErrNotFound = errors.New("store: not found")

// ErrHomeNumberTaken is returned by CreateHome when the supplied home_number
// already belongs to an existing home (a unique-constraint violation). Home
// Numbers are allocated randomly in the application layer (PR-2), so the
// HomeService translates this sentinel into a regenerate-and-retry rather than
// a failure. Keeping it a distinct error (not ErrNotFound) lets the service
// tell a genuine collision apart from any other insert failure.
var ErrHomeNumberTaken = errors.New("store: home number already taken")
