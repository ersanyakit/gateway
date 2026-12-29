package handlers

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"core/constants"
	"core/models"
	"core/repositories"

	"github.com/gofiber/fiber/v3"
)

func paymentHistoryFilter(c fiber.Ctx) (repositories.PaymentHistoryFilter, error) {
	f := repositories.PaymentHistoryFilter{
		Now: time.Now().UTC(), OrderID: strings.TrimSpace(c.Query("order_id")),
		UserID: strings.TrimSpace(c.Query("user_id")), Symbol: strings.ToUpper(strings.TrimSpace(c.Query("symbol"))),
		Status: strings.ToLower(strings.TrimSpace(c.Query("status"))),
	}
	if f.Status != "" {
		valid := false
		for _, status := range v1PaymentStatisticStatuses() {
			if status == f.Status {
				valid = true
				break
			}
		}
		if !valid {
			return f, fmt.Errorf("invalid payment status")
		}
	}
	switch strings.TrimSpace(c.Query("sort")) {
	case "", "created_at_desc":
	case "created_at_asc":
		f.OldestFirst = true
	default:
		return f, fmt.Errorf("sort must be created_at_asc or created_at_desc")
	}
	if raw := strings.TrimSpace(c.Query("chain_id")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		chain := constants.ChainID(n)
		if err != nil || !constants.IsSupportedChainID(chain) {
			return f, fmt.Errorf("unsupported chain_id")
		}
		f.ChainID = &chain
	}
	var err error
	f.CreatedFrom, f.CreatedBefore, err = historyTimeRange(c, "created")
	if err != nil {
		return f, err
	}
	f.PaidFrom, f.PaidBefore, err = historyTimeRange(c, "paid")
	return f, err
}

func historyTimeRange(c fiber.Ctx, prefix string) (*time.Time, *time.Time, error) {
	parse := func(key string, end bool) (*time.Time, error) {
		value := strings.TrimSpace(c.Query(key))
		if value == "" {
			return nil, nil
		}
		day, err := time.Parse(time.DateOnly, value)
		if err == nil {
			if end {
				day = day.AddDate(0, 0, 1)
			}
			return &day, nil
		}
		t, err := time.Parse(time.RFC3339, value)
		if err != nil {
			return nil, fmt.Errorf("%s must be YYYY-MM-DD or RFC3339", key)
		}
		t = t.UTC()
		return &t, nil
	}
	from, err := parse(prefix+"_from", false)
	if err != nil {
		return nil, nil, err
	}
	before, err := parse(prefix+"_to", true)
	if err != nil {
		return nil, nil, err
	}
	if from != nil && before != nil && !from.Before(*before) {
		return nil, nil, fmt.Errorf("invalid %s date range", prefix)
	}
	return from, before, nil
}

// Keep spreadsheet applications from interpreting merchant-supplied cells as
// formulas. encoding/csv handles quotes, commas and embedded line breaks.
func paymentCSVCell(value string) string {
	trimmed := strings.TrimLeftFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\uFEFF' })
	if trimmed != "" && strings.ContainsRune("=+-@", rune(trimmed[0])) {
		return "'" + value
	}
	return value
}

func paymentHistoryCSV(c fiber.Ctx, rows []models.PaymentSession, total int64, page, limit int, now time.Time) error {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	header := []string{"payment_id", "order_id", "user_id", "product_id", "status", "payment_outcome", "created_at", "paid_at", "amount", "currency", "chain_id", "symbol", "token", "decimals", "expected_amount_raw", "matched_amount_raw", "shortfall_amount_raw", "excess_amount_raw", "tx_hash"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, s := range rows {
		chain, paid := "", ""
		if s.SelectedChainID != nil {
			chain = strconv.FormatInt(int64(*s.SelectedChainID), 10)
		}
		if s.PaidAt != nil {
			paid = s.PaidAt.UTC().Format(time.RFC3339Nano)
		}
		record := []string{s.ID.String(), s.OrderID, s.UserID, s.ProductID, paymentSessionResponseStatus(s, now), s.PaymentOutcome,
			s.CreatedAt.UTC().Format(time.RFC3339Nano), paid, s.Amount, s.Currency, chain, s.SelectedSymbol, valueOrDefault(s.SelectedToken, ""),
			strconv.Itoa(int(s.SelectedDecimals)), s.ExpectedAmountRaw, s.MatchedAmountRaw, s.ShortfallAmountRaw, s.ExcessAmountRaw, valueOrDefault(s.TxHash, "")}
		for i := range record {
			record[i] = paymentCSVCell(record[i])
		}
		if err := w.Write(record); err != nil {
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	c.Set("Content-Type", "text/csv; charset=utf-8")
	c.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="payments-%d.csv"`, page))
	c.Set("X-Total-Count", strconv.FormatInt(total, 10))
	c.Set("X-Page", strconv.Itoa(page))
	c.Set("X-Limit", strconv.Itoa(limit))
	return c.Send(buf.Bytes())
}
