// Package api is the HTTP layer: routing, authentication, request decoding
// and RFC 9457 problem+json error mapping. It contains no ledger rules
// (design §5).
//
// server.go builds the root handler; the sub-packages hold the pieces.
package api
