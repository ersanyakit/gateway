package handlers

import (
	"context"
	"errors"
	"testing"

	"core/models"
	"core/repositories"
)

func TestRefundLimitUsesSettledAmount(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session models.PaymentSession
		want    string
	}{
		{"matched below original price", models.PaymentSession{ExpectedAmountRaw: "100", MatchedAmountRaw: "99"}, "99"},
		{"legacy exact payment", models.PaymentSession{ExpectedAmountRaw: "100"}, "100"},
		{"multiple installments", models.PaymentSession{SettlementPolicy: models.PaymentSettlementPolicyAggregate, ExpectedAmountRaw: "100", MatchedAmountRaw: "100"}, "100"},
		{"large donation", models.PaymentSession{LinkType: models.PaymentLinkTypeDonation, MatchedAmountRaw: "184467440737095516170000000000000000001"}, "184467440737095516170000000000000000001"},
		{"invalid matched amount", models.PaymentSession{ExpectedAmountRaw: "100", MatchedAmountRaw: "bad"}, ""},
		{"zero matched amount", models.PaymentSession{ExpectedAmountRaw: "100", MatchedAmountRaw: "0"}, ""},
		{"missing donation", models.PaymentSession{LinkType: models.PaymentLinkTypeDonation, ExpectedAmountRaw: "100"}, ""},
		{"missing installment total", models.PaymentSession{SettlementPolicy: models.PaymentSettlementPolicyAggregate, ExpectedAmountRaw: "100"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limit, err := v1RefundLimitRaw(context.Background(), V1APIDeps{}, &tc.session)
			if tc.want == "" {
				if !errors.Is(err, repositories.ErrRefundPaymentInvalid) || limit != nil {
					t.Fatalf("limit=%v err=%v, want invalid payment", limit, err)
				}
				return
			}
			if err != nil || limit == nil || limit.String() != tc.want {
				t.Fatalf("limit=%v err=%v, want %s", limit, err, tc.want)
			}
		})
	}
}
