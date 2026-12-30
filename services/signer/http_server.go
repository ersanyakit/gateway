package signer

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	MinimumHMACSecretLength = 32

	signerMaxRequest = 1 << 20
	signerClockSkew  = 30 * time.Second
)

// NewHTTPHandler serves the custody protocol that HTTPAdapter speaks. A
// captured request can only be replayed within the allowed clock skew and
// returns a signature for the same transaction again.
func NewHTTPHandler(adapter CustodyAdapter, secret string, audit func(event string, req SignTransactionRequest, err error)) (http.Handler, error) {
	secret = strings.TrimSpace(secret)
	if adapter == nil || len(secret) < MinimumHMACSecretLength {
		return nil, errors.New("signer needs an adapter and an HMAC secret of at least 32 characters")
	}
	if audit == nil {
		audit = func(string, SignTransactionRequest, error) {}
	}
	mux := http.NewServeMux()
	handle := func(pattern string, serve func(ctx context.Context, body []byte) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, signerMaxRequest))
			if err != nil {
				http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
				return
			}
			if !validSignerRequest(r, secret, body, time.Now()) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			response, err := serve(r.Context(), body)
			if err != nil {
				// The reason stays in the signer's audit log.
				http.Error(w, "rejected", http.StatusUnprocessableEntity)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(response)
		})
	}
	handle("GET "+defaultHTTPHealthPath, func(ctx context.Context, _ []byte) (any, error) {
		return adapter.Health(ctx), nil
	})
	handle("POST "+defaultHTTPDeriveAddressPath, func(ctx context.Context, body []byte) (any, error) {
		var req DeriveAddressRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return nil, err
		}
		return adapter.DeriveAddress(ctx, req)
	})
	handle("POST "+defaultHTTPSignTransactionPath, func(ctx context.Context, body []byte) (any, error) {
		var req SignTransactionRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return nil, err
		}
		result, err := adapter.SignTransaction(ctx, req)
		audit("sign_transaction", req, err)
		if err != nil {
			return nil, err
		}
		return httpSignTransactionResponse{
			SignedPayloadBase64: base64.StdEncoding.EncodeToString(result.SignedPayload),
			TxHash:              result.TxHash, KeyReference: result.KeyReference, AuditID: result.AuditID,
		}, nil
	})
	return mux, nil
}

func validSignerRequest(r *http.Request, secret string, body []byte, now time.Time) bool {
	timestamp := r.Header.Get("X-Gateway-Signer-Timestamp")
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	if skew := now.Sub(time.Unix(seconds, 0)); skew > signerClockSkew || skew < -signerClockSkew {
		return false
	}
	want := "sha256=" + httpAdapterSignature(secret, timestamp, r.Method, r.URL.RequestURI(), body)
	return hmac.Equal([]byte(want), []byte(r.Header.Get("X-Gateway-Signer-Signature")))
}
