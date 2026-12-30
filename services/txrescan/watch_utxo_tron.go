package txrescan

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"core/blockchain"
	"core/blockchain/addrutil"
	"core/constants"
	"core/models"
)

const addressWatchLimit = 10

// The address indexes supply candidates only. Rescan verifies every transaction.
func (s *Service) watchBitcoin(ctx context.Context, chain blockchain.Chain, p models.PaymentSession) ([]string, error) {
	if chain == nil || chain.ChainID() != constants.Bitcoin || (p.SelectedChainID != nil && *p.SelectedChainID != chain.ChainID()) {
		return nil, ErrUnsupportedChain
	}
	address := strings.TrimSpace(p.DepositAddress)
	if !addrutil.IsBitcoinMainnetAddress(address) || strings.TrimSpace(txRescanPtrString(p.SelectedToken)) != "" || p.CreatedAt.IsZero() {
		return nil, errors.New("invalid Bitcoin checkout")
	}
	if strings.HasPrefix(address, "BC1") {
		address = strings.ToLower(address)
	}
	if models.IsDonationLinkType(p.LinkType) {
		p.ExpiresAt = nil
	}
	var rows []struct {
		TxID   string    `json:"txid"`
		Vin    []btcVin  `json:"vin"`
		Vout   []btcVout `json:"vout"`
		Status struct {
			Confirmed bool  `json:"confirmed"`
			BlockTime int64 `json:"block_time"`
		} `json:"status"`
	}
	if err := s.watchAddressGET(ctx, chain, "/address/"+url.PathEscape(address)+"/txs", &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, ErrIncompleteProviderResponse
	}
	var hashes []string
	for _, row := range rows {
		// Esplora mempool entries have no block time. Ignore change from
		// spending the checkout address's own outputs as well.
		at := row.Status.BlockTime
		if !row.Status.Confirmed || at <= 0 || at < p.CreatedAt.Unix() || (p.ExpiresAt != nil && at > p.ExpiresAt.Unix()) {
			continue
		}
		if slices.ContainsFunc(row.Vin, func(in btcVin) bool { return in.Prevout != nil && in.Prevout.Address == address }) {
			continue
		}
		if slices.ContainsFunc(row.Vout, func(out btcVout) bool { return out.Address == address && out.Value > 0 }) {
			hashes = appendAddressHash(hashes, row.TxID)
			if len(hashes) == addressWatchLimit {
				break
			}
		}
	}
	return hashes, nil
}

func (s *Service) watchTron(ctx context.Context, chain blockchain.Chain, p models.PaymentSession) ([]string, error) {
	if chain == nil || !constants.IsTRONChain(chain.ChainID()) || (p.SelectedChainID != nil && *p.SelectedChainID != chain.ChainID()) {
		return nil, ErrUnsupportedChain
	}
	address := strings.TrimSpace(p.DepositAddress)
	if _, err := addrutil.TronAddressHash(address); err != nil || p.CreatedAt.IsZero() {
		return nil, errors.New("invalid TRON checkout")
	}
	path := "/v1/accounts/" + url.PathEscape(address) + "/transactions"
	query := url.Values{
		"only_to":        {"true"},
		"only_confirmed": {"true"},
		"limit":          {strconv.Itoa(addressWatchLimit)},
		"order_by":       {"block_timestamp,desc"},
		"min_timestamp":  {strconv.FormatInt(p.CreatedAt.UnixMilli(), 10)},
	}
	if models.IsDonationLinkType(p.LinkType) {
		p.ExpiresAt = nil
	} else if p.ExpiresAt != nil {
		query.Set("max_timestamp", strconv.FormatInt(p.ExpiresAt.UnixMilli(), 10))
	}
	token := strings.TrimSpace(txRescanPtrString(p.SelectedToken))
	if token != "" {
		if _, err := addrutil.TronAddressHash(token); err != nil {
			return nil, errors.New("invalid TRC20 checkout token")
		}
		path += "/trc20"
		query.Set("contract_address", token)
	}
	var response struct {
		Success bool `json:"success"`
		Data    []struct {
			tronTx
			Timestamp      int64                    `json:"block_timestamp"`
			TokenTxID      string                   `json:"transaction_id"`
			TokenInfo      struct{ Address string } `json:"token_info"`
			From, To, Type string
			Value          json.Number
		} `json:"data"`
	}
	if err := s.watchAddressGET(ctx, chain, path+"?"+query.Encode(), &response); err != nil {
		return nil, err
	}
	if !response.Success || response.Data == nil {
		return nil, ErrIncompleteProviderResponse
	}
	var hashes []string
	for _, row := range response.Data {
		if row.Timestamp <= 0 || row.Timestamp < p.CreatedAt.UnixMilli() || (p.ExpiresAt != nil && row.Timestamp > p.ExpiresAt.UnixMilli()) {
			continue
		}
		if token != "" {
			if row.Type != "Transfer" || row.TokenInfo.Address != token || row.To != address ||
				row.From == "" || row.From == address || len(row.Value) > 78 || !positiveRawAmount(row.Value.String()) {
				continue
			}
			hashes = appendAddressHash(hashes, row.TokenTxID)
		} else if incomingTRX(row.tronTx, address) {
			hashes = appendAddressHash(hashes, row.TxID)
		}
		if len(hashes) == addressWatchLimit {
			break
		}
	}
	return hashes, nil
}

func incomingTRX(tx tronTx, address string) bool {
	if len(tx.Ret) == 0 {
		return false
	}
	for _, outcome := range tx.Ret {
		if outcome.ContractRet != "SUCCESS" {
			return false
		}
	}
	for _, contract := range tx.RawData.Contract {
		value := contract.Parameter.Value
		if contract.Type == "TransferContract" && value.Amount > 0 && tronHexToBase58(value.ToAddress) == address &&
			value.OwnerAddress != "" && tronHexToBase58(value.OwnerAddress) != address {
			return true
		}
	}
	return false
}

func appendAddressHash(hashes []string, raw string) []string {
	if len(raw) != 64 || strings.Trim(raw, "0") == "" {
		return hashes
	}
	hash := strings.ToLower(raw)
	if _, err := hex.DecodeString(hash); err != nil || slices.Contains(hashes, hash) {
		return hashes
	}
	return append(hashes, hash)
}

// Fetch only the first account page. Never follow provider pagination or
// redirects, including redirects that could carry the TronGrid credential.
func (s *Service) watchAddressGET(ctx context.Context, chain blockchain.Chain, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tron := constants.IsTRONChain(chain.ChainID())
	endpoints := chain.RPCs()
	if index := strings.TrimSpace(os.Getenv(fmt.Sprintf("CHAIN_%d_WATCH_INDEX_URL", chain.ChainID()))); index != "" {
		endpoints = []string{index}
	} else if tron {
		endpoints = tronHTTPEndpointsForChain(chain.Name(), endpoints)
	}
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	lastErr := errors.New("no address index endpoint available")
	for _, base := range endpoints {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.ContainsAny(base, "?#") {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path, nil)
		if err != nil {
			continue
		}
		switch req.URL.Hostname() {
		case "open-api.unisat.io", "tron-rpc.publicnode.com", "tron.drpc.org":
			continue // The default RPC lists include providers without these REST APIs.
		case "api.trongrid.io", "nile.trongrid.io":
			if key := strings.TrimSpace(os.Getenv("TRON_PRO_API_KEY")); tron && key != "" && req.URL.Scheme == "https" {
				req.Header.Set("TRON-PRO-API-KEY", key)
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = errors.New("address index request failed")
			continue
		}
		const maxResponse = 2 << 20
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || len(data) > maxResponse || !json.Valid(data) {
			lastErr = fmt.Errorf("%w: address index HTTP %d", ErrIncompleteProviderResponse, resp.StatusCode)
			continue
		}
		return json.Unmarshal(data, out)
	}
	return lastErr
}
