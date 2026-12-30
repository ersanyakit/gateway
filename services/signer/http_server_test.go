package signer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

type healthyAdapter struct{ CustodyAdapter }

func (healthyAdapter) Health(context.Context) AdapterHealth { return AdapterHealth{Ready: true} }

func TestHTTPHandlerRequiresFreshSignature(t *testing.T) {
	secret := strings.Repeat("s", MinimumHMACSecretLength)
	if _, err := NewHTTPHandler(healthyAdapter{}, "short", nil); err == nil {
		t.Fatal("accepted a short secret")
	}
	handler, err := NewHTTPHandler(healthyAdapter{}, secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		secret, path string
		at           time.Time
		want         int
	}{
		"valid":        {secret, "/v1/health", time.Now(), http.StatusOK},
		"wrong secret": {"x" + secret, "/v1/health", time.Now(), http.StatusUnauthorized},
		"other path":   {secret, "/v1/sign-transaction", time.Now(), http.StatusUnauthorized},
		"expired":      {secret, "/v1/health", time.Now().Add(-time.Minute), http.StatusUnauthorized},
		"future":       {secret, "/v1/health", time.Now().Add(time.Minute), http.StatusUnauthorized},
	} {
		r := httptest.NewRequest(http.MethodGet, "/v1/health", nil)
		stamp := strconv.FormatInt(tc.at.Unix(), 10)
		r.Header.Set("X-Gateway-Signer-Timestamp", stamp)
		r.Header.Set("X-Gateway-Signer-Signature", "sha256="+httpAdapterSignature(tc.secret, stamp, http.MethodGet, tc.path, nil))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: status %d, want %d", name, w.Code, tc.want)
		}
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("unsigned request: status %d", w.Code)
	}
}
