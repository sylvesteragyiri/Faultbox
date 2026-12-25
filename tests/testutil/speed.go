package testutil

import "testing"

// SpeedTest skips a test that holds pages to the 300 ms target when the build
// can't tell: the race detector also instruments SQLite, which is Go code
// here, and makes it many times slower. CI runs these tests without it.
func SpeedTest(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("speed tests seed a lot of data")
	}
	if raceEnabled {
		t.Skip("speed is measured without the race detector")
	}
}
