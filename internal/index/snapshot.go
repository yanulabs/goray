package index

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"
)

var snapshotIDFallbackCounter atomic.Uint64

// newSnapshotID returns an opaque identifier that is unique across index builds
// and processes. Cache sync uses it to verify that an incremental index was
// computed against the working snapshot currently stored for its root.
func newSnapshotID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return hex.EncodeToString(raw[:])
	}
	return fmt.Sprintf("fallback-%d-%d", time.Now().UnixNano(), snapshotIDFallbackCounter.Add(1))
}
