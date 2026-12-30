package helpers

import "testing"

func TestDistributedModeEnabled(t *testing.T) {
	for _, tc := range []struct {
		mode, legacy string
		want         bool
	}{
		{"", "", false},
		{"local", "false", false},
		{"production", "", true},
		{" DISTRIBUTED ", "", true},
		{"prod", "off", true},
		{"", "yes", true},
	} {
		t.Setenv("APP_SCALE_MODE", tc.mode)
		t.Setenv("PRODUCTION_SCALE_MODE", tc.legacy)
		if got := DistributedModeEnabled(); got != tc.want {
			t.Fatalf("mode=%q legacy=%q enabled=%v, want %v", tc.mode, tc.legacy, got, tc.want)
		}
	}
}
