package handlers

import (
	"log"
	"net/netip"
	"strings"

	"core/helpers"
	"core/models"

	"github.com/gofiber/fiber/v3"
	"github.com/phuslu/iploc"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

// Use the connection opening the checkout. The address creating an invoice
// or an API payment belongs to the merchant and must never stand in for it.
func checkoutOrigin(c fiber.Ctx) (ip, country string) {
	if c.Method() == fiber.MethodHead || strings.EqualFold(c.Get("Purpose"), "prefetch") ||
		strings.Contains(strings.ToLower(c.Get("Sec-Purpose")), "prefetch") {
		return "", ""
	}
	addr := helpers.ClientIP(c)
	if !addr.IsValid() {
		return "", ""
	}
	if !localCheckoutAddress(addr) {
		// Embedded country database. No request or IP is sent to a third party.
		if region, ok := checkoutRegion(iploc.IPCountry(addr)); ok {
			country = region.String()
		}
	}
	return addr.String(), country
}

var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

func localCheckoutAddress(addr netip.Addr) bool {
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || sharedAddressSpace.Contains(addr)
}

func checkoutRegion(code string) (language.Region, bool) {
	if len(code) != 2 {
		return language.Region{}, false
	}
	region, err := language.ParseRegion(code)
	return region, err == nil && region.IsCountry() && !region.IsPrivateUse() && len(region.String()) == 2
}

// Direct checkouts might already exist when the payer arrives. Store the first
// visit only. A later receipt view, refresh or language switch must not replace it.
func recordCheckoutOrigin(c fiber.Ctx, deps PaymentHandlerDeps, session *models.PaymentSession) {
	if session.CheckoutIP != "" || paymentSessionTerminal(*session) || isSessionExpired(session) {
		return
	}
	ip, country := checkoutOrigin(c)
	if ip == "" {
		return
	}
	changed, err := deps.PaymentRepo.RecordCheckoutOrigin(c.Context(), session.ID, ip, country)
	if err != nil {
		// Visitor metadata must not block a payment or enter the logs.
		log.Printf("checkout origin not saved payment_id=%s error_type=%T", session.ID, err)
		return
	}
	if changed {
		deps.PaymentHub.NotifyMerchant(session.MerchantID)
	}
}

type checkoutOriginView struct {
	CheckoutIP, CheckoutCountry, CheckoutCountryCode, CheckoutFlag string
}

func paymentOriginView(session models.PaymentSession) checkoutOriginView {
	addr, err := netip.ParseAddr(session.CheckoutIP)
	if err != nil {
		return checkoutOriginView{}
	}
	addr = addr.Unmap()
	view := checkoutOriginView{CheckoutIP: addr.String(), CheckoutCountry: "Bilinmiyor"}
	if localCheckoutAddress(addr) {
		view.CheckoutCountry = "Yerel ağ"
	} else if region, ok := checkoutRegion(session.CheckoutCountryCode); ok {
		view.CheckoutCountryCode = region.String()
		view.CheckoutCountry = display.Turkish.Regions().Name(region)
		view.CheckoutFlag = strings.ToLower(view.CheckoutCountryCode)
	}
	return view
}
