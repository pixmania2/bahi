package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/store/db"
)

// ErrNotFound is returned when a lookup finds no row.
var ErrNotFound = errors.New("store: not found")

// APIKeyByHash returns the API key whose stored hash equals keyHash, or
// ErrNotFound. It returns ErrPoolTimeout if no connection became free.
//
// This is the one read that does not run inside InTenantTx: it is how a
// request's tenant is found in the first place, so there is no tenant to
// set yet. That is safe because api_keys has no row-level security and
// bahi_app may only SELECT from it (migrations/00003_api_keys.sql). It is a
// single statement, so it needs no transaction. The caller's context bounds
// how long it may take.
func (s *Store) APIKeyByHash(ctx context.Context, keyHash []byte) (db.ApiKey, error) {
	conn, err := s.acquire(ctx)
	if err != nil {
		return db.ApiKey{}, err
	}
	defer conn.Release()
	k, err := db.New(conn).APIKeyByHash(ctx, keyHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ApiKey{}, ErrNotFound
	}
	if err != nil {
		return db.ApiKey{}, fmt.Errorf("store: api key lookup: %w", err)
	}
	return k, nil
}
