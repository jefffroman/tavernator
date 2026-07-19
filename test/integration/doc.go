// Package integration holds end-to-end tests for the self-update mechanism:
// building real v1/v2 binaries, serving them from a fake release server, and
// asserting that a running process replaces itself correctly.
//
// The tests themselves are behind the `integration` build tag, since they
// compile binaries and bind sockets:
//
//	go test -tags integration ./test/... -timeout 10m
//
// This file carries no build tag so the package always exists for tooling.
package integration
