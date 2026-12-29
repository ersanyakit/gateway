package types

// V1ManagedPaymentLink uses the same hosted link fields as link creation.
type V1ManagedPaymentLink struct {
	V1PaymentLinkDetail
	X402Enabled bool `json:"x402_enabled" example:"false"`
}

type V1PaymentLinkPage struct {
	Links []V1ManagedPaymentLink `json:"links"`
	Total int64                  `json:"total"`
	Page  int                    `json:"page" example:"1"`
	Limit int                    `json:"limit" example:"20"`
}

type V1PaymentLinksResponse struct {
	Result string            `json:"result" example:"ok"`
	Data   V1PaymentLinkPage `json:"data"`
}

type V1PaymentLinkDeactivateRequest struct {
	// Use payment_link_id from the link creation or list response.
	ProductID string `json:"product_id" format:"uuid" validate:"required" example:"550e8400-e29b-41d4-a716-446655440000"`
}

type V1PaymentLinkDeactivateResponse struct {
	Result string               `json:"result" example:"ok"`
	Data   V1ManagedPaymentLink `json:"data"`
}
