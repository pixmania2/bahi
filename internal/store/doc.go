// Package store owns PostgreSQL access: transactions, the locking strategy,
// sqlc queries and the tenant session setting. It decides no business rules
// (design §5).
package store
