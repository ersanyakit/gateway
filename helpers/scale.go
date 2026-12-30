package helpers

import (
	"os"
	"strings"
)

// DistributedModeEnabled is shared by startup and the API rate limiter.
func DistributedModeEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_SCALE_MODE"))) {
	case "production", "prod", "distributed":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PRODUCTION_SCALE_MODE"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
