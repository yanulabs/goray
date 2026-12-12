package main

import (
	"fmt"
	"io"

	"github.com/yanulabs/goray/internal/cache"
)

// printCacheQuarantine reports corrupt databases that were moved aside during
// open. Warnings go to stderr so MCP stdio keeps stdout as a clean JSON-RPC
// channel.
func printCacheQuarantine(stderr io.Writer, summaries *cache.Cache) {
	if summaries == nil {
		return
	}
	for _, event := range summaries.Quarantined() {
		_, _ = fmt.Fprintf(stderr, "warning: %s\n", event.Warning())
	}
}

// printCacheFailure reports a non-fatal cache problem. Analysis and exports
// continue with the in-memory index and empty summary state.
func printCacheFailure(stderr io.Writer, err error) {
	if err == nil {
		return
	}
	_, _ = fmt.Fprintf(stderr, "warning: summary cache unavailable: %v; continuing without summaries\n", err)
}
