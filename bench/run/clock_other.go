//go:build !linux

package main

import "errors"

// The harness needs Linux or WSL. This file only lets `go vet ./...` work
// elsewhere.
func readClocks() (clocks, error) { return clocks{}, errors.New("the benchmark runs on Linux only") }
