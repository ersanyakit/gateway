package handlers

import (
	"fmt"
	"strings"

	"github.com/skip2/go-qrcode"
)

const (
	checkoutQRQuiet  = 4 // go-qrcode already includes the four blank modules.
	checkoutQRFinder = 7
	checkoutQRLogo   = 9
)

// checkoutQRCodeSVG draws the payload as round modules with soft finder
// patterns and leaves the centre empty for the asset logo, which the page lays
// on top. The highest recovery level makes up for the modules lost there.
func checkoutQRCodeSVG(payload string) (string, error) {
	// Version 6 keeps one layout for every plain address; longer URIs grow.
	code, err := qrcode.NewWithForcedVersion(payload, 6, qrcode.Highest)
	if err != nil {
		if code, err = qrcode.New(payload, qrcode.Highest); err != nil {
			return "", err
		}
	}
	modules := code.Bitmap()
	size := len(modules)
	end := size - checkoutQRQuiet
	far := end - checkoutQRFinder
	logo := (size - checkoutQRLogo) / 2

	var dots strings.Builder
	for y := checkoutQRQuiet; y < end; y++ {
		for x := checkoutQRQuiet; x < end; x++ {
			if modules[y][x] && !checkoutQRReserved(x, y, size) {
				// Each round-capped subpath is one dot centred in its module.
				fmt.Fprintf(&dots, "M%d %dh0", x, y)
			}
		}
	}
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %[1]d %[1]d" width="%[2]d" height="%[2]d">
<defs>
<linearGradient id="ink" gradientUnits="userSpaceOnUse" x1="%[3]d" y1="%[3]d" x2="%[4]d" y2="%[4]d"><stop stop-color="#0a3f9e"/><stop offset="1" stop-color="#0068d9"/></linearGradient>
<g id="finder" fill="#0a479f"><rect width="7" height="7" rx="1.65"/><rect x="1" y="1" width="5" height="5" rx="1.05" fill="#fff"/><rect x="2" y="2" width="3" height="3" rx=".78"/></g>
</defs>
<rect width="%[1]d" height="%[1]d" fill="#fff"/>
<path transform="translate(.5 .5)" stroke="url(#ink)" stroke-linecap="round" stroke-width=".96" fill="none" d="%[5]s"/>
<use href="#finder" x="%[3]d" y="%[3]d"/>
<use href="#finder" x="%[6]d" y="%[3]d"/>
<use href="#finder" x="%[3]d" y="%[6]d"/>
<rect x="%[7]d.8" y="%[7]d.8" width="7.4" height="7.4" rx="1.75" fill="#e8f3fd"/>
</svg>`, size, size*32, checkoutQRQuiet, end, dots.String(), far, logo), nil
}

// checkoutQRReserved reports whether a module belongs to a finder pattern or
// to the logo area, both of which are drawn separately.
func checkoutQRReserved(x, y, size int) bool {
	near := checkoutQRQuiet + checkoutQRFinder
	far := size - near
	if (x < near && (y < near || y >= far)) || (x >= far && y < near) {
		return true
	}
	logo := (size - checkoutQRLogo) / 2
	return x >= logo && x < logo+checkoutQRLogo && y >= logo && y < logo+checkoutQRLogo
}
