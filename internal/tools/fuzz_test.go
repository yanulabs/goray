package tools

import "testing"

// FuzzCommandPackages drives package-pattern parsing with adversarial
// strings; flag-injection tokens must be rejected, never panic.
func FuzzCommandPackages(f *testing.F) {
	for _, seed := range []string{
		"./...",
		"./a ./b",
		"-exec=evil",
		"./a -run=Test",
		"",
		"   ",
		"./a\n-b",
		"./a\x00./b",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(_ *testing.T, input string) {
		_, _ = commandPackages(map[string]any{"packages": input})
	})
}

// FuzzTestCommandArgs drives run_tests argument mapping; the cgo probe is
// stubbed so fuzz iterations do not fork `go env` per input.
func FuzzTestCommandArgs(f *testing.F) {
	for _, seed := range []string{"./...", "", "-race", "./a ./b"} {
		f.Add(seed, false, float64(30))
		f.Add(seed, true, float64(0))
	}
	f.Fuzz(func(_ *testing.T, packages string, race bool, timeout float64) {
		cgoEnabledFunc = func() bool { return true }
		args := map[string]any{
			"packages":        packages,
			"race":            race,
			"timeout_seconds": timeout,
		}
		_, _, _, _ = testCommandArgs(args, []string{"integration"}, defaultRunTestsMaxTimeoutSeconds)
	})
}
