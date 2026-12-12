package cache

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultSummaryTTL is how long an unreferenced summary is retained before
	// age-based garbage collection may remove it.
	DefaultSummaryTTL = 30 * 24 * time.Hour
	// DefaultSummaryCapacity bounds how many unreferenced summaries are kept.
	DefaultSummaryCapacity = 50_000
)

// Retention is the summary-cache retention configuration. A zero TTL or zero
// Capacity disables that eviction dimension.
type Retention struct {
	TTL      time.Duration
	Capacity int
}

// DefaultRetention returns the built-in retention policy.
func DefaultRetention() Retention {
	return Retention{TTL: DefaultSummaryTTL, Capacity: DefaultSummaryCapacity}
}

// ParseSummaryTTL parses a summary TTL. Empty input selects the default;
// "never", "off", and "0" disable age-based eviction. Other values are Go
// durations such as 720h.
func ParseSummaryTTL(value string) (time.Duration, error) {
	value = strings.TrimSpace(strings.ToLower(value))
	switch value {
	case "":
		return DefaultSummaryTTL, nil
	case "never", "off", "none", "disabled", "0":
		return 0, nil
	}
	ttl, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid summary TTL %q: use a duration such as 720h, or 'never' to disable age-based eviction", value)
	}
	if ttl <= 0 {
		return 0, fmt.Errorf("invalid summary TTL %q: duration must be positive, or use 'never' to disable age-based eviction", value)
	}
	return ttl, nil
}

// ParseSummaryCapacity parses the maximum number of unreferenced summaries to
// retain. Empty input selects the default. Zero disables capacity eviction;
// negative values are rejected.
func ParseSummaryCapacity(value string) (int, error) {
	value = strings.TrimSpace(strings.ToLower(value))
	switch value {
	case "":
		return DefaultSummaryCapacity, nil
	case "never", "off", "none", "unlimited":
		return 0, nil
	}
	capacity, err := strconv.Atoi(value)
	if err != nil || capacity < 0 {
		return 0, fmt.Errorf("invalid summary capacity %q: use a non-negative integer (0 disables capacity eviction)", value)
	}
	return capacity, nil
}

// ResolveRetention applies flag, environment, and default precedence. Explicit
// flag values win over GORAY_SUMMARY_TTL and GORAY_SUMMARY_CAPACITY.
func ResolveRetention(ttlFlag, capacityFlag string) (Retention, error) {
	ttlValue := strings.TrimSpace(ttlFlag)
	if ttlValue == "" {
		ttlValue = os.Getenv("GORAY_SUMMARY_TTL")
	}
	ttl, err := ParseSummaryTTL(ttlValue)
	if err != nil {
		return Retention{}, err
	}
	capacityValue := strings.TrimSpace(capacityFlag)
	if capacityValue == "" {
		capacityValue = os.Getenv("GORAY_SUMMARY_CAPACITY")
	}
	capacity, err := ParseSummaryCapacity(capacityValue)
	if err != nil {
		return Retention{}, err
	}
	return Retention{TTL: ttl, Capacity: capacity}, nil
}

// RetentionFromEnv resolves retention from GORAY_SUMMARY_TTL and
// GORAY_SUMMARY_CAPACITY, falling back to defaults.
func RetentionFromEnv() (Retention, error) {
	return ResolveRetention("", "")
}
