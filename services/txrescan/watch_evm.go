package txrescan

import (
	"bytes"
	"context"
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
	"core/constants"
	"core/models"

	"github.com/ethereum/go-ethereum/common"
)

// These are address indexes, never sources of settlement evidence. The normal
// verifier still checks each candidate against the selected chain and wallet.
var evmWatchIndexes = map[constants.ChainID]struct {
	url      string
	interval time.Duration // conservative estimate for the recent lookup window
}{
	constants.Ethereum:    {"https://portal.sqd.dev/datasets/ethereum-mainnet", 10 * time.Second},
	constants.Avalanche:   {"https://portal.sqd.dev/datasets/avalanche-mainnet", 500 * time.Millisecond},
	constants.Arbitrum:    {"https://portal.sqd.dev/datasets/arbitrum-one", 200 * time.Millisecond},
	constants.Base:        {"https://portal.sqd.dev/datasets/base-mainnet", 200 * time.Millisecond},
	constants.Binance:     {"https://portal.sqd.dev/datasets/binance-mainnet", 300 * time.Millisecond},
	constants.Unichain:    {"https://portal.sqd.dev/datasets/unichain-mainnet", time.Second},
	constants.Chiliz:      {"https://scan-api.chiliz.com/api", 2 * time.Second},
	constants.ChilizSpicy: {"https://spicy-explorer-api.chiliz.com/api", 2 * time.Second},
}

type evmWatch struct {
	address, token, topic string
	start, end, lookback  int64
	hashes                []string
}

func (s *Service) watchEVM(ctx context.Context, chain blockchain.Chain, p models.PaymentSession) ([]string, error) {
	if chain == nil || p.SelectedChainID != nil && *p.SelectedChainID != chain.ChainID() {
		return nil, ErrUnsupportedChain
	}
	id := chain.ChainID()
	index, ok := evmWatchIndexes[id]
	if !ok {
		return nil, ErrUnsupportedChain
	}
	w := evmWatch{address: strings.TrimSpace(p.DepositAddress), token: strings.TrimSpace(txRescanPtrString(p.SelectedToken))}
	if !common.IsHexAddress(w.address) || common.HexToAddress(w.address) == (common.Address{}) ||
		w.token != "" && (!common.IsHexAddress(w.token) || common.HexToAddress(w.token) == (common.Address{})) {
		return nil, errors.New("invalid EVM checkout address or contract")
	}
	w.address = strings.ToLower(common.HexToAddress(w.address).Hex())
	w.topic = common.HexToHash(w.address).Hex()
	w.start = p.CreatedAt.Unix()
	if p.ExpiresAt != nil && !models.IsDonationLinkType(p.LinkType) {
		w.end = p.ExpiresAt.Unix()
	}
	w.lookback = min(10000, max(32, int64(time.Since(p.CreatedAt)/index.interval)+16))
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	prefix := fmt.Sprintf("CHAIN_%d_WATCH_", id)
	customIndex := strings.TrimSpace(os.Getenv(prefix + "INDEX_URL"))
	if customIndex != "" {
		index.url = strings.TrimRight(customIndex, "/")
	}
	if w.token != "" {
		w.token = strings.ToLower(common.HexToAddress(w.token).Hex())
		// A dedicated endpoint never silently falls back to a public index.
		if rpc := strings.TrimSpace(os.Getenv(prefix + "RPC_URL")); rpc != "" {
			err := s.watchEVMLogs(ctx, rpc, &w)
			return w.hashes, err
		}
		if endpoints := chain.RPCs(); customIndex == "" && len(endpoints) > 0 {
			rpcCtx, stop := context.WithTimeout(ctx, 4*time.Second)
			err := s.watchEVMLogs(rpcCtx, endpoints[0], &w)
			stop()
			if err == nil {
				return w.hashes, nil
			}
		}
	}
	var err error
	if id == constants.Chiliz || id == constants.ChilizSpicy {
		err = s.watchBlockscout(ctx, index.url, &w)
	} else {
		err = s.watchSQD(ctx, index.url, &w)
	}
	return w.hashes, err
}

func (w *evmWatch) inWindow(ts int64) bool {
	return ts > 0 && ts >= w.start && (w.end == 0 || ts <= w.end)
}

func (w *evmWatch) add(hash string) {
	hash = strings.ToLower(hash)
	if len(hash) == 66 && strings.HasPrefix(hash, "0x") && validEVMTopic(hash) && common.HexToHash(hash) != (common.Hash{}) &&
		len(w.hashes) < 10 && !slices.Contains(w.hashes, hash) {
		w.hashes = append(w.hashes, hash)
	}
}

type evmWatchLog struct {
	evmLog
	Removed        bool   `json:"removed"`
	BlockTimestamp string `json:"blockTimestamp"`
}

func (w *evmWatch) addLog(log evmWatchLog) {
	if log.Removed || !strings.EqualFold(log.Address, w.token) || len(log.Topics) != 3 ||
		!strings.EqualFold(log.Topics[0], erc20TransferTopic) || !validEVMTopic(log.Topics[1]) ||
		!strings.EqualFold(log.Topics[2], w.topic) || !validEVMTopic(log.Data) || !positiveRawAmount(hexToDec(log.Data)) {
		return
	}
	w.add(log.TransactionHash)
}

func (s *Service) watchEVMLogs(ctx context.Context, endpoint string, w *evmWatch) error {
	call := func(method string, params []any, out any) error {
		payload := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
		b, err := s.evmWatchRequest(ctx, endpoint, payload)
		if err != nil {
			return err
		}
		var response rpcResponse
		if json.Unmarshal(b, &response) != nil || response.Error != nil || response.JSONRPC != "2.0" ||
			!rpcResponseIDMatches(response.ID, 1) || json.Unmarshal(response.Result, out) != nil {
			return ErrIncompleteProviderResponse
		}
		return nil
	}
	var head string
	if err := call("eth_blockNumber", []any{}, &head); err != nil {
		return err
	}
	height, err := strconv.ParseInt(hexToDec(head), 10, 64)
	if err != nil || height <= 0 {
		return ErrIncompleteProviderResponse
	}
	from := max(1, height-w.lookback+1)
	filter := map[string]any{
		"fromBlock": fmt.Sprintf("0x%x", from), "toBlock": head, "address": w.token,
		"topics": []any{erc20TransferTopic, nil, w.topic},
	}
	var entries []evmWatchLog
	if err := call("eth_getLogs", []any{filter}, &entries); err != nil {
		return err
	}
	if entries == nil {
		return ErrIncompleteProviderResponse
	}
	for _, row := range slices.Backward(entries) {
		n, err := strconv.ParseInt(hexToDec(row.BlockNumber), 10, 64)
		if err != nil || n < from || n > height {
			continue
		}
		if row.BlockTimestamp != "" {
			ts, _ := strconv.ParseInt(hexToDec(row.BlockTimestamp), 10, 64)
			if !w.inWindow(ts) {
				continue
			}
		}
		w.addLog(row)
	}
	return nil
}

func (s *Service) watchBlockscout(ctx context.Context, endpoint string, w *evmWatch) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ErrIncompleteProviderResponse
	}
	q := u.Query()
	q.Set("module", "account")
	q.Set("action", "txlist")
	if w.token != "" {
		q.Set("action", "tokentx")
		q.Set("contractaddress", w.token)
	}
	q.Set("address", w.address)
	q.Set("sort", "desc")
	q.Set("page", "1")
	q.Set("offset", "10")
	u.RawQuery = q.Encode()
	b, err := s.evmWatchRequest(ctx, u.String(), nil)
	if err != nil {
		return err
	}
	var page struct {
		Status, Message string
		Result          []struct {
			Hash, To, Value, TimeStamp, IsError, ContractAddress string
		}
	}
	if json.Unmarshal(b, &page) != nil || page.Result == nil {
		return ErrIncompleteProviderResponse
	}
	if page.Status != "1" {
		if len(page.Result) == 0 && (page.Message == "No transactions found" || page.Message == "No token transfers found") {
			return nil
		}
		return ErrIncompleteProviderResponse
	}
	for _, tx := range page.Result {
		ts, err := strconv.ParseInt(tx.TimeStamp, 10, 64)
		if err == nil && w.inWindow(ts) && strings.EqualFold(tx.To, w.address) && strings.EqualFold(tx.ContractAddress, w.token) &&
			(tx.IsError == "" || tx.IsError == "0") && positiveRawAmount(tx.Value) {
			w.add(tx.Hash)
		}
	}
	return nil
}

func (s *Service) watchSQD(ctx context.Context, endpoint string, w *evmWatch) error {
	b, err := s.evmWatchRequest(ctx, endpoint+"/head", nil)
	if err != nil {
		return err
	}
	var head struct{ Number int64 }
	if json.Unmarshal(b, &head) != nil || head.Number <= 0 {
		return ErrIncompleteProviderResponse
	}
	fields := map[string]any{"block": map[string]bool{"number": true, "timestamp": true}}
	query := map[string]any{"type": "evm", "toBlock": head.Number, "fields": fields}
	if w.token == "" {
		query["transactions"] = []any{map[string][]string{"to": {w.address}}}
		fields["transaction"] = map[string]bool{"hash": true, "to": true, "value": true, "status": true}
	} else {
		query["logs"] = []any{map[string][]string{"address": {w.token}, "topic0": {erc20TransferTopic}, "topic2": {w.topic}}}
		fields["log"] = map[string]bool{"address": true, "topics": true, "data": true, "transactionHash": true}
	}
	type match struct {
		Header       struct{ Number, Timestamp int64 }
		Transactions []struct {
			Hash, To, Value string
			Status          int
		}
		Logs []evmWatchLog
	}
	var matches []match
	from := max(1, head.Number-w.lookback+1)
	for attempt := 0; attempt < 2; attempt++ {
		query["fromBlock"] = from
		raw, err := s.evmWatchRequest(ctx, endpoint+"/stream", query)
		if err != nil {
			return err
		}
		var last int64
		decoder := json.NewDecoder(bytes.NewReader(raw))
		for decoder.More() {
			var row match
			if decoder.Decode(&row) != nil || row.Header.Number < from || row.Header.Number > head.Number {
				return ErrIncompleteProviderResponse
			}
			last = row.Header.Number
			if w.inWindow(row.Header.Timestamp) && (len(row.Transactions) > 0 || len(row.Logs) > 0) {
				matches = append(matches, row)
			}
		}
		if last == head.Number {
			break
		}
		if last == 0 || attempt == 1 {
			return ErrIncompleteProviderResponse
		}
		// A truncated index page must not hide current transfers. Make at
		// most one further address-filtered request at the tip.
		from = max(last+1, head.Number-95)
	}
	for _, row := range slices.Backward(matches) {
		if w.token == "" {
			for _, tx := range slices.Backward(row.Transactions) {
				if tx.Status == 1 && strings.EqualFold(tx.To, w.address) && positiveRawAmount(hexToDec(tx.Value)) {
					w.add(tx.Hash)
				}
			}
		} else {
			for _, log := range slices.Backward(row.Logs) {
				w.addLog(log)
			}
		}
	}
	return nil
}

func (s *Service) evmWatchRequest(ctx context.Context, endpoint string, payload any) ([]byte, error) {
	if s == nil || s.client == nil {
		return nil, errors.New("EVM address index client unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	method := http.MethodGet
	var body []byte
	if payload != nil {
		method = http.MethodPost
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil || req.URL.Host == "" {
		return nil, errors.New("invalid EVM address index endpoint")
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("EVM address lookup unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("EVM address lookup HTTP %d", resp.StatusCode)
	}
	const limit = 2 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(b) > limit {
		return nil, ErrIncompleteProviderResponse
	}
	return b, nil
}
