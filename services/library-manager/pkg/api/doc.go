// Package api defines the public wire contracts shared by library-manager
// workflows, serve transports, and external clients. Wire-contract files
// contain shapes and simple constructors only; no derivation logic or IO.
// Derivation (computeStatus, computeIssues) lives in internal/workflow/ as
// unexported helpers.
//
// wire.gen.go is generated from the OpenAPI contract; run `make gen-types`
// after changing the contract.
package api
