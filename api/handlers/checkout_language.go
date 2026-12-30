package handlers

import (
	"embed"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"
)

// The filename is the BCP 47 tag. Only bundled catalogs can produce menu
// items, cookies or redirects. Never use a request value as a file path.
//
//go:embed checkout_locales/*.json
var checkoutFiles embed.FS

const defaultCheckoutLanguage = "tr"

type checkoutLocale struct {
	tag          language.Tag
	Code         string            `json:"-"`
	Name         string            `json:"name"`
	Flag         string            `json:"flag"`
	RTL          bool              `json:"rtl"`
	Text         map[string]string `json:"text"`
	NetworkForms map[string]string `json:"networkForms"`
}

type checkoutLanguageOption struct {
	Code, Name, Flag, URL string
}

// CheckoutLocaleView is shared by the picker, payment instructions and receipt.
type CheckoutLocaleView struct {
	checkoutLocale
	Options []checkoutLanguageOption
}

var checkoutCatalog, checkoutLanguages = loadCheckoutLanguages()

func loadCheckoutLanguages() (map[string]checkoutLocale, []checkoutLanguageOption) {
	entries, err := checkoutFiles.ReadDir("checkout_locales")
	if err != nil {
		panic(err)
	}
	catalog := make(map[string]checkoutLocale, len(entries))
	options := make([]checkoutLanguageOption, 0, len(entries))
	for _, entry := range entries {
		data, err := checkoutFiles.ReadFile("checkout_locales/" + entry.Name())
		if err != nil {
			panic(err)
		}
		var loc checkoutLocale
		if err := json.Unmarshal(data, &loc); err != nil {
			panic(fmt.Errorf("%s: %w", entry.Name(), err))
		}
		loc.Code = strings.TrimSuffix(entry.Name(), ".json")
		loc.tag = language.MustParse(loc.Code)
		catalog[loc.Code] = loc
		options = append(options, checkoutLanguageOption{Code: loc.Code, Name: loc.Name, Flag: loc.Flag})
	}
	// Show the default first, then sort by the names the payer sees.
	sort.SliceStable(options, func(i, j int) bool {
		if options[i].Code == defaultCheckoutLanguage || options[j].Code == defaultCheckoutLanguage {
			return options[i].Code == defaultCheckoutLanguage && options[j].Code != defaultCheckoutLanguage
		}
		return options[i].Name < options[j].Name
	})
	return catalog, options
}

func matchCheckoutLanguage(value string) string {
	value = strings.TrimSpace(value)
	if _, ok := checkoutCatalog[value]; ok {
		return value
	}
	if value == "" || len(value) > 64 {
		return ""
	}
	tag, err := language.Parse(strings.ReplaceAll(value, "_", "-"))
	if err != nil {
		return ""
	}
	base, script, region := tag.Raw()
	code := base.String()
	// Chinese script and region are both meaningful for checkout wording.
	// Prefer an explicitly requested script over the region's usual script.
	switch code {
	case "zh", "yue":
		switch {
		case script.String() == "Hans":
			return "zh"
		case code == "yue" || region.String() == "HK" || region.String() == "MO":
			return "zh-HK"
		case script.String() == "Hant" || region.String() == "TW":
			return "zh-TW"
		}
	case "no":
		code = "nb"
	case "fil":
		code = "tl"
	}
	for _, key := range []string{tag.String(), code + "-" + region.String(), code + "-" + script.String(), code} {
		if _, ok := checkoutCatalog[key]; ok {
			return key
		}
	}
	return ""
}

func normalizeLanguage(value string) string {
	if code := matchCheckoutLanguage(value); code != "" {
		return code
	}
	return defaultCheckoutLanguage
}

func checkoutLanguage(c fiber.Ctx) string {
	if lang, ok := c.Locals(checkoutLangKey{}).(string); ok {
		return lang
	}
	requested := strings.TrimSpace(c.Query("lang"))
	if requested == "" {
		requested = c.Cookies("gateway_lang")
	}
	if requested == "" {
		tags, _, _ := language.ParseAcceptLanguage(c.Get("Accept-Language"))
		for _, tag := range tags {
			if code := matchCheckoutLanguage(tag.String()); code != "" {
				requested = code
				break
			}
		}
	}
	lang := normalizeLanguage(requested)
	setCheckoutLanguage(c, lang)
	return lang
}

type checkoutLangKey struct{}

func setCheckoutLanguage(c fiber.Ctx, lang string) {
	c.Locals(checkoutLangKey{}, lang)
	c.Cookie(&fiber.Cookie{Name: "gateway_lang", Value: lang, Path: "/", HTTPOnly: true, SameSite: "Lax", MaxAge: 60 * 60 * 24 * 365})
}

// Some languages have separate forms for counts like 2, 5 and 21.
func (v CheckoutLocaleView) NetworkLabel(count int) string {
	form := plural.Cardinal.MatchPlural(v.tag, count, 0, 0, 0, 0)
	if form == plural.One {
		return v.Text["networkOne"]
	}
	names := [...]string{plural.Two: "two", plural.Few: "few", plural.Many: "many", plural.Other: "other", plural.Zero: "zero"}
	if word := v.NetworkForms[names[form]]; word != "" {
		return word
	}
	return v.Text["networkMany"]
}

func checkoutText(lang, key string) string {
	return checkoutCatalog[normalizeLanguage(lang)].Text[key]
}

func checkoutLocalizedURL(sessionToken, suffix, lang, selectedSymbol string) string {
	if suffix != "" {
		selectedSymbol = ""
	}
	return checkoutLanguageURL("/checkout/"+strings.TrimSpace(sessionToken)+suffix, normalizeLanguage(lang), selectedSymbol)
}

func checkoutLanguageURL(path, lang, symbol string) string {
	values := url.Values{"lang": {lang}}
	if symbol = strings.ToUpper(strings.TrimSpace(symbol)); symbol != "" {
		values.Set("asset", symbol)
	}
	return path + "?" + values.Encode()
}

// CheckoutMenu creates request-local links. Switching languages is always a GET,
// even for the result of a cancel or a failed selection POST.
func CheckoutMenu(lang, path, symbol string) CheckoutLocaleView {
	view := CheckoutLocaleView{checkoutLocale: checkoutCatalog[normalizeLanguage(lang)]}
	if path == "" {
		return view
	}
	view.Options = make([]checkoutLanguageOption, len(checkoutLanguages))
	for i, option := range checkoutLanguages {
		option.URL = checkoutLanguageURL(path, option.Code, symbol)
		view.Options[i] = option
	}
	return view
}

// Keep the two important values separate from translated text so html/template
// autoescapes both values and the surrounding sentence, in any word order.
type warningPart struct {
	Text     string
	Emphasis bool
}

func (v CheckoutLocaleView) Warning(asset, network string) []warningPart {
	var parts []warningPart
	text := v.Text["warning"]
	for {
		before, rest, found := strings.Cut(text, "{")
		if before != "" {
			parts = append(parts, warningPart{Text: before})
		}
		if !found {
			return parts
		}
		key, after, _ := strings.Cut(rest, "}")
		value := asset
		if key == "network" {
			value = network
		}
		parts = append(parts, warningPart{Text: value, Emphasis: true})
		text = after
	}
}
