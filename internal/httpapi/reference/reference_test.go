package reference

import (
	"testing"
	"time"
)

func TestExampleDate(t *testing.T) {
	for _, tc := range []struct{ now, want string }{
		{"2026-12-24T23:59:59Z", "2026-12-28"},      // Friday closure followed by a weekend
		{"2027-12-31T16:00:00Z", "2028-01-03"},      // weekend across the year boundary
		{"2026-03-28T12:00:00Z", "2026-03-30"},      // weekend when London changes clocks
		{"2026-07-01T19:30:00-07:00", "2026-07-03"}, // host date differs from UTC
		{"2028-02-28T09:00:00Z", "2028-02-29"},
	} {
		now, err := time.Parse(time.RFC3339, tc.now)
		if err != nil {
			t.Fatal(err)
		}
		if got := exampleDate(now); got != tc.want {
			t.Errorf("example date at %s: got %s, want %s", tc.now, got, tc.want)
		}
	}
}
