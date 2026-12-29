package types

import (
	"strings"
	"testing"
)

func TestCheckoutReturnURL(t *testing.T) {
	for _, value := range []string{"", "/done?order=123", "https://shop.example/success", "http://localhost:7000/cancel"} {
		if !ValidCheckoutReturnURL(value) {
			t.Errorf("URL rejected %q", value)
		}
	}
	for _, value := range []string{"//example.org/path", "/\\example.org", "file:///tmp/x", "javascript:alert(1)", "https:invalid", "https://user@example.org/", "https://:80", "/bad\nheader", "/" + strings.Repeat("x", 500)} {
		if ValidCheckoutReturnURL(value) {
			t.Errorf("unsafe URL allowed %q", value)
		}
	}
}
