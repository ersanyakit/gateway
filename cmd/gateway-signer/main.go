// Command gateway-signer keeps the wallet seed out of the gateway process and
// signs verified transfers over an authenticated HTTP API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"core/blockchain/chains"
	"core/constants"
	"core/services/signer"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("signer stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	mnemonic, err := readSecret("SIGNER_MNEMONIC_FILE")
	if err != nil {
		return err
	}
	secret, err := readSecret("SIGNER_HMAC_SECRET_FILE")
	if err != nil {
		return err
	}
	allowed, err := parseChains(os.Getenv("SIGNER_ALLOWED_CHAINS"))
	if err != nil {
		return err
	}
	limits, err := readLimits()
	if err != nil {
		return err
	}
	mode := strings.TrimSpace(os.Getenv("SIGNER_MODE"))
	if mode == "" {
		mode = "first-party"
	}
	keys, err := chains.NewMnemonicSigner(mnemonic, mode, allowed, limits)
	if err != nil {
		return err
	}
	audit := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	handler, err := signer.NewHTTPHandler(keys, secret, func(event string, req signer.SignTransactionRequest, err error) {
		outcome, reason := "signed", ""
		if err != nil {
			outcome, reason = "rejected", err.Error()
		}
		audit.Info(event, "outcome", outcome, "reason", reason, "chain", req.Chain, "intent", req.Intent,
			"amount_raw", req.AmountRaw, "destination", req.Destination, "derivation_path", req.DerivationPath)
	})
	if err != nil {
		return err
	}
	address := strings.TrimSpace(os.Getenv("SIGNER_LISTEN"))
	if address == "" {
		address = "127.0.0.1:3900"
	}
	cert, key := os.Getenv("SIGNER_TLS_CERT_FILE"), os.Getenv("SIGNER_TLS_KEY_FILE")
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("SIGNER_LISTEN must be host:port")
	}
	if ip := net.ParseIP(host); (cert == "" || key == "") && (ip == nil || !ip.IsLoopback()) {
		return errors.New("listening outside loopback requires SIGNER_TLS_CERT_FILE and SIGNER_TLS_KEY_FILE")
	}
	server := &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	audit.Info("signer listening", "address", address, "transaction_limits", len(limits.PerTransaction), "daily_limits", len(limits.Daily), "limit_required", limits.RequireLimit)
	if cert != "" && key != "" {
		err = server.ListenAndServeTLS(cert, key)
	} else {
		err = server.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func readLimits() (chains.SignerLimits, error) {
	limits := chains.SignerLimits{StateFile: strings.TrimSpace(os.Getenv("SIGNER_STATE_FILE"))}
	var err error
	if limits.PerTransaction, err = chains.ParseSignerLimits(os.Getenv("SIGNER_MAX_NATIVE_AMOUNTS") + "," + os.Getenv("SIGNER_MAX_TOKEN_AMOUNTS")); err != nil {
		return limits, err
	}
	if limits.Daily, err = chains.ParseSignerLimits(os.Getenv("SIGNER_DAILY_AMOUNTS")); err != nil {
		return limits, err
	}
	if value := strings.TrimSpace(os.Getenv("SIGNER_REQUIRE_LIMITS")); value != "" {
		if limits.RequireLimit, err = strconv.ParseBool(value); err != nil {
			return limits, errors.New("SIGNER_REQUIRE_LIMITS must be true or false")
		}
	}
	return limits, nil
}

// readSecret takes a path, not a value, so secrets stay out of the process
// environment. Files readable by other users are refused.
func readSecret(name string) (string, error) {
	path := strings.TrimSpace(os.Getenv(name))
	if path == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s cannot be read", name)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s must only be accessible to its owner (chmod 600)", name)
	}
	value, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s cannot be read", name)
	}
	return strings.TrimSpace(string(value)), nil
}

func parseChains(value string) ([]constants.ChainID, error) {
	var ids []constants.ChainID
	for _, item := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' }) {
		id, err := strconv.ParseInt(item, 10, 64)
		if err != nil {
			return nil, errors.New("SIGNER_ALLOWED_CHAINS must be a comma-separated list of chain IDs")
		}
		ids = append(ids, constants.ChainID(id))
	}
	return ids, nil
}
