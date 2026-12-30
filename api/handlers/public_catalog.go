package handlers

import (
	"core/asset"
	"encoding/hex"
	"github.com/gofiber/fiber/v3"
	"github.com/skip2/go-qrcode"
	"strings"
)

type bilingual struct{ TR, EN string }

func (v bilingual) text(lang string) string {
	if lang == "tr" {
		return v.TR
	}
	return v.EN
}

type catalogPage struct {
	Path, Illustration     string
	Title, Summary, Action bilingual
	Steps                  []bilingual
	Related                []string
}

type catalogCard struct{ Path, Title, Illustration string }
type catalogAsset struct {
	Symbol, Name, Logo string
	Networks           []string
}
type publicPage struct {
	DealerPageData
	Illustration, Summary, Action, Group, Tool, Topic, Notice string
	Steps                                                     []string
	Cards                                                     []catalogCard
	Coins                                                     []catalogAsset
}

func publicPageData(c fiber.Ctx) DealerPageData {
	data := dealerPageData("Crypto payment gateway", "home")
	data.Language = c.Query("lang", c.Cookies("gateway_lang"))
	if data.Language == "" {
		data.Language = c.AcceptsLanguages("en", "tr")
	}
	if data.Language == "tr" {
		data.Title = "Kripto ödeme sistemi"
	} else {
		data.Language = "en"
	}
	_, data.HasSession = requireDealerSession(c)
	return data
}
func catalogCoins(registry *asset.Registry, stable bool) []catalogAsset {
	if registry == nil {
		return nil
	}
	var coins []catalogAsset
	for _, def := range registry.ListDefinitions() {
		if stable && def.Symbol != "USDT" && def.Symbol != "USDC" {
			continue
		}
		coin := catalogAsset{Symbol: def.Symbol, Name: def.Name, Logo: registry.LogoURL(def.Symbol)}
		for _, deployment := range def.Deployments {
			if deployment.IsEnabled() {
				coin.Networks = append(coin.Networks, chainLabel(deployment.ChainID))
			}
		}
		if len(coin.Networks) > 0 {
			coins = append(coins, coin)
		}
	}
	return coins
}

func CatalogHandlers(registry *asset.Registry) map[string]fiber.Handler {
	pages := append(productPages(), industryPages()...)
	routes := make(map[string]fiber.Handler, len(pages))
	for _, page := range pages {
		routes[page.Path] = func(c fiber.Ctx) error {
			data := publicPage{DealerPageData: publicPageData(c), Illustration: page.Illustration}
			lang := data.Language
			data.PagePath = page.Path
			data.Title = page.Title.text(lang)
			data.Summary = page.Summary.text(lang)
			data.Action = page.Action.text(lang)
			group := strings.Split(page.Path, "/")[1]
			groups := map[string]bilingual{"products": {"Ödeme araçları", "Payment tools"}, "funds": {"Fon yönetimi", "Manage funds"}, "solutions": {"Sektörel çözümler", "Industry solutions"}, "currencies": {"Varlıklar", "Assets"}, "help": {"Yardım merkezi", "Help center"}}
			data.Group = groups[group].text(lang)
			if data.Group == "" {
				data.Group = "Gateway"
			}
			for _, step := range page.Steps {
				data.Steps = append(data.Steps, step.text(lang))
			}
			if page.Path == "/pricing" {
				fees := currentPlatformFees()
				data.Summary = strings.NewReplacer("{payment}", fees.Payment(lang), "{withdrawal}", fees.Withdrawal(lang), "{refund}", fees.Refund(lang)).Replace(data.Summary)
			}
			switch page.Path {
			case "/products/payment-button", "/products/widget", "/products/donations", "/products/pos", "/products/subscriptions", "/pricing", "/help/status":
				data.Tool = "interactive"
			case "/currencies", "/currencies/stablecoins":
				data.Coins = catalogCoins(registry, page.Path == "/currencies/stablecoins")
			case "/help/contact", "/currencies/listing", "/affiliate":
				data.Topic = map[string]string{"/help/contact": "support", "/currencies/listing": "listing", "/affiliate": "affiliate"}[page.Path]
				switch c.Query("error") {
				case "invalid", "offline":
					data.Notice = c.Query("error")
				}
				if c.Query("sent") == "1" {
					data.Notice = "sent"
				}
			}
			for _, other := range pages {
				if other.Path == page.Path {
					continue
				}
				include := page.Path == "/solutions" && strings.HasPrefix(other.Path, "/solutions/")
				for _, path := range page.Related {
					if path == other.Path {
						include = true
						break
					}
				}
				if include {
					data.Cards = append(data.Cards, catalogCard{other.Path, other.Title.text(lang), other.Illustration})
				}
			}
			return c.Render("dealer/catalog", data, "dealer/layout")
		}
	}
	return routes
}

// Generate only first-party payment QR codes. No arbitrary redirect or URL
// parameter is accepted. The payment handler checks link activity on use.
func HandleLinkQR() fiber.Handler {
	return func(c fiber.Ctx) error {
		token := c.Params("token")
		if len(token) != 36 {
			return c.SendStatus(fiber.StatusBadRequest)
		}
		if _, err := hex.DecodeString(token); err != nil {
			return c.SendStatus(fiber.StatusBadRequest)
		}
		img, err := qrcode.Encode(baseURL(c)+"/payment-links/"+strings.ToLower(token), qrcode.Medium, 480)
		if err != nil {
			return c.SendStatus(fiber.StatusBadRequest)
		}
		c.Set(fiber.HeaderCacheControl, "private, no-store")
		c.Type("png")
		return c.Send(img)
	}
}
