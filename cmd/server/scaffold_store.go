package main

import (
	"context"
	"time"

	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/store"
)

// scaffoldStore is a placeholder store.Store used only to keep the onion
// runnable while the real sqlc (Postgres) and SQLite backings are implemented
// in later tasks. Every method returns store.ErrNotFound / not-ready; it holds
// no state. It lives at the composition root so inner layers never depend on a
// stand-in implementation.
type scaffoldStore struct{}

func newScaffoldStore() store.Store { return &scaffoldStore{} }

func (s *scaffoldStore) CreateHome(ctx context.Context, number models.HomeNumber, name string, keyHash []byte) error {
	return store.ErrNotFound
}
func (s *scaffoldStore) GetHome(ctx context.Context, number models.HomeNumber) (models.Home, error) {
	return models.Home{}, store.ErrNotFound
}
func (s *scaffoldStore) RenameHome(ctx context.Context, number models.HomeNumber, name string) error {
	return store.ErrNotFound
}
func (s *scaffoldStore) RekeyHome(ctx context.Context, number models.HomeNumber, keyHash, keepTokenHash []byte) error {
	return store.ErrNotFound
}
func (s *scaffoldStore) UpsertMember(ctx context.Context, home models.HomeNumber, name string) (models.Member, error) {
	return models.Member{}, store.ErrNotFound
}
func (s *scaffoldStore) ListMembers(ctx context.Context, home models.HomeNumber) ([]models.Member, error) {
	return nil, store.ErrNotFound
}
func (s *scaffoldStore) AddContact(ctx context.Context, home models.HomeNumber, name string, number models.HomeNumber) (models.Contact, error) {
	return models.Contact{}, store.ErrNotFound
}
func (s *scaffoldStore) ListContacts(ctx context.Context, home models.HomeNumber) ([]models.Contact, error) {
	return nil, store.ErrNotFound
}
func (s *scaffoldStore) UpdateContact(ctx context.Context, home models.HomeNumber, id string, name string, number models.HomeNumber) (models.Contact, error) {
	return models.Contact{}, store.ErrNotFound
}
func (s *scaffoldStore) DeleteContact(ctx context.Context, home models.HomeNumber, id string) error {
	return store.ErrNotFound
}
func (s *scaffoldStore) GetLine(ctx context.Context, home models.HomeNumber) (models.Line, error) {
	return models.Line{}, store.ErrNotFound
}
func (s *scaffoldStore) SaveLine(ctx context.Context, line models.Line) error {
	return store.ErrNotFound
}
func (s *scaffoldStore) ListNonIdleLines(ctx context.Context) ([]models.Line, error) {
	return nil, nil
}
func (s *scaffoldStore) SaveGreeting(ctx context.Context, g models.Greeting) (models.Greeting, error) {
	return models.Greeting{}, store.ErrNotFound
}
func (s *scaffoldStore) GetGreeting(ctx context.Context, home models.HomeNumber) (models.Greeting, error) {
	return models.Greeting{}, store.ErrNotFound
}
func (s *scaffoldStore) DeleteGreeting(ctx context.Context, home models.HomeNumber) (models.Greeting, error) {
	return models.Greeting{}, store.ErrNotFound
}
func (s *scaffoldStore) AddMessage(ctx context.Context, m models.Message) (models.Message, error) {
	return models.Message{}, store.ErrNotFound
}
func (s *scaffoldStore) ListMessages(ctx context.Context, home models.HomeNumber) ([]models.Message, error) {
	return nil, store.ErrNotFound
}
func (s *scaffoldStore) GetMessage(ctx context.Context, home models.HomeNumber, id string) (models.Message, error) {
	return models.Message{}, store.ErrNotFound
}
func (s *scaffoldStore) MarkPlayed(ctx context.Context, home models.HomeNumber, id string) (models.Message, error) {
	return models.Message{}, store.ErrNotFound
}
func (s *scaffoldStore) DeleteMessage(ctx context.Context, home models.HomeNumber, id string) error {
	return store.ErrNotFound
}
func (s *scaffoldStore) CountUnplayed(ctx context.Context, home models.HomeNumber) (int, error) {
	return 0, store.ErrNotFound
}
func (s *scaffoldStore) UpsertSession(ctx context.Context, home models.HomeNumber, member models.MemberID, conn string) (models.Session, error) {
	return models.Session{}, store.ErrNotFound
}
func (s *scaffoldStore) TouchSession(ctx context.Context, conn string) (models.Session, error) {
	return models.Session{}, store.ErrNotFound
}
func (s *scaffoldStore) DeleteSession(ctx context.Context, conn string) (models.Session, error) {
	return models.Session{}, store.ErrNotFound
}
func (s *scaffoldStore) ReapStaleSessions(ctx context.Context, cutoff time.Time) ([]models.Session, error) {
	return nil, nil
}
func (s *scaffoldStore) ListPresentMembers(ctx context.Context, home models.HomeNumber, cutoff time.Time) ([]models.Member, error) {
	return nil, store.ErrNotFound
}
func (s *scaffoldStore) InsertAuthSession(ctx context.Context, home models.HomeNumber, memberName string, tokenHash []byte, expiresAt time.Time) (models.AuthSession, error) {
	return models.AuthSession{}, store.ErrNotFound
}
func (s *scaffoldStore) GetAuthSessionByHash(ctx context.Context, tokenHash []byte) (models.AuthSession, error) {
	return models.AuthSession{}, store.ErrNotFound
}
func (s *scaffoldStore) UpdateAuthSessionNameByHash(ctx context.Context, tokenHash []byte, memberName string) (models.AuthSession, error) {
	return models.AuthSession{}, store.ErrNotFound
}
func (s *scaffoldStore) DeleteAuthSessionByHash(ctx context.Context, tokenHash []byte) error {
	return store.ErrNotFound
}
