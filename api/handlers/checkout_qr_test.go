package handlers

import (
	"encoding/xml"
	"fmt"
	"strings"
	"testing"

	"github.com/skip2/go-qrcode"
)

func TestCheckoutQRCodeSVGKeepsEncodedModules(t *testing.T) {
	address := "0xaFefe17051D45fFd4aE3455989832817C0980D3b"
	for name, tc := range map[string]struct {
		payload string
		forced  bool
	}{
		"address":    {address, true},
		"native URI": {"ethereum:" + address + "@43114", true},
		"amount URI": {"ethereum:" + address + "@43114?value=123456789012345678901234", false},
	} {
		t.Run(name, func(t *testing.T) {
			svg, err := checkoutQRCodeSVG(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			if err := xml.Unmarshal([]byte(svg), new(struct{ XMLName xml.Name })); err != nil {
				t.Fatalf("invalid SVG: %v", err)
			}
			code, err := qrcode.New(tc.payload, qrcode.Highest)
			if tc.forced {
				code, err = qrcode.NewWithForcedVersion(tc.payload, 6, qrcode.Highest)
			}
			if err != nil {
				t.Fatal(err)
			}
			modules := code.Bitmap()
			size := len(modules)
			if tc.forced != (size == 49) {
				t.Fatalf("size = %d, forced version 6 = %v", size, tc.forced)
			}
			for y := range modules {
				for x, dark := range modules[y] {
					want := dark && !checkoutQRReserved(x, y, size)
					if got := strings.Contains(svg, fmt.Sprintf("M%d %dh0", x, y)); got != want {
						t.Fatalf("module %d,%d drawn = %v, want %v", x, y, got, want)
					}
				}
			}
		})
	}
}
