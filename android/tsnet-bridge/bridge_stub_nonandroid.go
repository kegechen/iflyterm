//go:build !android

package main

// appendDiagLog is a no-op stub for non-Android host tests where bridge.go (android cgo) is excluded.
func appendDiagLog(cat, msg string) {}
