package txrescan

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"core/blockchain"
	"core/constants"
	"core/models"

	"github.com/gagliardetto/solana-go"
)

const solanaWatchLimit = 10

type solanaWatchSignature struct {
	Signature          string          `json:"signature"`
	Slot               uint64          `json:"slot"`
	Err                json.RawMessage `json:"err"`
	BlockTime          *int64          `json:"blockTime"`
	ConfirmationStatus string          `json:"confirmationStatus"`
}

// watchSolana only discovers signatures. The normal transaction verifier
// checks the actual recipient, mint and amount before recording a deposit.
func (s *Service) watchSolana(ctx context.Context, chain blockchain.Chain, p models.PaymentSession) ([]string, error) {
	if chain == nil || chain.ChainID() != constants.Solana || (p.SelectedChainID != nil && *p.SelectedChainID != constants.Solana) {
		return nil, ErrUnsupportedChain
	}
	if p.CreatedAt.IsZero() {
		return nil, fmt.Errorf("missing Solana checkout start time")
	}
	owner, err := solana.PublicKeyFromBase58(strings.TrimSpace(p.DepositAddress))
	if err != nil || owner.IsZero() {
		return nil, fmt.Errorf("invalid Solana checkout address")
	}
	addresses := []string{owner.String()}
	if p.SelectedToken != nil && strings.TrimSpace(*p.SelectedToken) != "" {
		mint, err := solana.PublicKeyFromBase58(strings.TrimSpace(*p.SelectedToken))
		if err != nil || mint.IsZero() {
			return nil, fmt.Errorf("invalid Solana checkout mint")
		}
		addresses, err = s.solanaCheckoutTokenAccounts(ctx, chain, owner.String(), mint.String())
		if err != nil {
			return nil, err
		}
	}
	expires := p.ExpiresAt
	if models.IsDonationLinkType(p.LinkType) {
		expires = nil
	}
	var candidates []solanaWatchSignature
	for _, address := range addresses {
		var entries []solanaWatchSignature
		if err := s.solanaRPC(ctx, chain, "getSignaturesForAddress", []any{
			address, map[string]any{"commitment": "finalized", "limit": solanaWatchLimit},
		}, &entries); err != nil {
			return nil, err
		}
		for _, entry := range entries[:min(len(entries), solanaWatchLimit)] {
			if entry.ConfirmationStatus != "finalized" || !bytes.Equal(entry.Err, []byte("null")) ||
				entry.Slot == 0 || entry.BlockTime == nil || *entry.BlockTime <= 0 || *entry.BlockTime < p.CreatedAt.Unix() ||
				(expires != nil && *entry.BlockTime > expires.Unix()) {
				continue
			}
			if signature, err := solana.SignatureFromBase58(entry.Signature); err != nil || signature.IsZero() {
				continue
			}
			candidates = append(candidates, entry)
		}
	}
	// A transaction can reference multiple token accounts of the same owner.
	slices.SortStableFunc(candidates, func(a, b solanaWatchSignature) int { return cmp.Compare(b.Slot, a.Slot) })
	hashes := make([]string, 0, min(solanaWatchLimit, len(candidates)))
	for _, entry := range candidates {
		if !slices.Contains(hashes, entry.Signature) {
			hashes = append(hashes, entry.Signature)
			if len(hashes) == solanaWatchLimit {
				break
			}
		}
	}
	return hashes, nil
}

// An incoming SPL transfer references the recipient's token account, which
// need not be the associated token account or include the owner in its keys.
func (s *Service) solanaCheckoutTokenAccounts(ctx context.Context, chain blockchain.Chain, owner, mint string) ([]string, error) {
	var result struct {
		Value []struct {
			Pubkey  string
			Account struct {
				Owner string
				Data  struct {
					Parsed struct {
						Type string
						Info struct{ Owner, Mint string }
					}
				}
			}
		}
	}
	if err := s.solanaRPC(ctx, chain, "getTokenAccountsByOwner", []any{
		owner, map[string]string{"mint": mint}, map[string]string{"commitment": "finalized", "encoding": "jsonParsed"},
	}, &result); err != nil {
		return nil, err
	}
	if result.Value == nil {
		return nil, fmt.Errorf("%w: Solana token account list omitted", ErrIncompleteProviderResponse)
	}
	var addresses []string
	for _, row := range result.Value {
		parsed := row.Account.Data.Parsed
		if row.Account.Owner != solanaTokenProgram && row.Account.Owner != solanaToken2022 ||
			parsed.Type != "account" || parsed.Info.Owner != owner || parsed.Info.Mint != mint {
			continue
		}
		key, err := solana.PublicKeyFromBase58(row.Pubkey)
		if err != nil || key.IsZero() || slices.Contains(addresses, row.Pubkey) {
			continue
		}
		addresses = append(addresses, row.Pubkey)
		if len(addresses) == solanaWatchLimit {
			break
		}
	}
	return addresses, nil
}
