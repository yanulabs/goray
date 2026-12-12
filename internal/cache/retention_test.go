package cache

import (
	"testing"
	"time"
)

func TestParseSummaryTTL(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", DefaultSummaryTTL},
		{"720h", 720 * time.Hour},
		{"30m", 30 * time.Minute},
		{"never", 0},
		{"NEVER", 0},
		{"0", 0},
		{"off", 0},
	} {
		got, err := ParseSummaryTTL(tc.value)
		if err != nil {
			t.Fatalf("ParseSummaryTTL(%q) error: %v", tc.value, err)
		}
		if got != tc.want {
			t.Fatalf("ParseSummaryTTL(%q) = %s, want %s", tc.value, got, tc.want)
		}
	}
	for _, value := range []string{"bogus", "30d", "-1h"} {
		if _, err := ParseSummaryTTL(value); err == nil {
			t.Fatalf("ParseSummaryTTL(%q) succeeded", value)
		}
	}
}

func TestParseSummaryCapacity(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"", DefaultSummaryCapacity},
		{"0", 0},
		{"1234", 1234},
		{"never", 0},
	} {
		got, err := ParseSummaryCapacity(tc.value)
		if err != nil {
			t.Fatalf("ParseSummaryCapacity(%q) error: %v", tc.value, err)
		}
		if got != tc.want {
			t.Fatalf("ParseSummaryCapacity(%q) = %d, want %d", tc.value, got, tc.want)
		}
	}
	for _, value := range []string{"bogus", "-1", "1.5"} {
		if _, err := ParseSummaryCapacity(value); err == nil {
			t.Fatalf("ParseSummaryCapacity(%q) succeeded", value)
		}
	}
}

func TestResolveRetentionPrecedence(t *testing.T) {
	t.Setenv("GORAY_SUMMARY_TTL", "never")
	t.Setenv("GORAY_SUMMARY_CAPACITY", "7")
	got, err := ResolveRetention("", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.TTL != 0 || got.Capacity != 7 {
		t.Fatalf("env retention = %+v", got)
	}

	got, err = ResolveRetention("2h", "3")
	if err != nil {
		t.Fatal(err)
	}
	if got.TTL != 2*time.Hour || got.Capacity != 3 {
		t.Fatalf("flag retention = %+v", got)
	}

	t.Setenv("GORAY_SUMMARY_TTL", "not-a-duration")
	if _, err := ResolveRetention("", ""); err == nil {
		t.Fatal("invalid GORAY_SUMMARY_TTL did not fail")
	}
	// An explicit flag wins over an invalid environment value.
	if got, err := ResolveRetention("1h", ""); err != nil || got.TTL != time.Hour {
		t.Fatalf("flag over invalid env = %+v (%v)", got, err)
	}
}
