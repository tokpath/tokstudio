package usdt

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// This pass only inspects the gap above the finalized head. It has no
// independent checkpoint. Every log must be read again after finality.
func (r *Reader) pendingBSC(ctx context.Context, to string, p Page) []Observation {
	head, err := r.block(ctx, "latest")
	if err != nil || head.number <= p.Block || head.at.Before(p.Through) {
		return nil
	}
	logs, end, err := r.bscLogs(ctx, to, head, p.Block+1, min(p.Block+bscBatch, head.number))
	if err != nil {
		return nil
	}
	blocks := map[uint64]bscBlock{end.number: end}
	var out []Observation
	for _, e := range logs {
		n, ok := parseHex(e.BlockNumber)
		index, valid := parseHex(e.LogIndex)
		id := strings.ToLower(e.TransactionHash)
		if !ok || !valid || n <= p.Block || n > end.number || e.Removed || !strings.EqualFold(e.Address, bscContract) || !strings.HasPrefix(id, "0x") || !hexWord(id[2:]) {
			continue
		}
		amount, ok := bscAmount(e, to)
		if !ok {
			continue
		}
		block, cached := blocks[n]
		if !cached {
			block, err = r.block(ctx, hexNumber(n))
			if err != nil {
				continue
			}
			blocks[n] = block
		}
		if !strings.EqualFold(block.hash, e.BlockHash) || block.at.Before(p.Through) || r.verifyBSCLog(ctx, e, index) != nil {
			continue
		}
		out = append(out, Observation{Reference: fmt.Sprintf("bep20:%s:%d", id, index), At: block.at, Amount: amount})
		if len(out) >= proofBatch {
			break
		}
	}
	return out
}

func (r *Reader) pendingTRON(ctx context.Context, address string, solid time.Time) []Observation {
	query := url.Values{"contract_address": {tronContract}, "only_to": {"true"}, "only_unconfirmed": {"true"}, "limit": {"200"}}
	var rows tronTransfers
	path := tronAPI + "/v1/accounts/" + address + "/transactions/trc20?" + query.Encode()
	if err := r.request(ctx, path, true, nil, &rows); err != nil || !rows.Success {
		return nil
	}
	to, _ := tronHex(address)
	seen := map[string]bool{}
	var out []Observation
	for _, row := range rows.Data {
		id := strings.ToLower(row.ID)
		if row.Type != "Transfer" || row.To != address || row.From == address || row.Token.Address != tronContract || !hexWord(id) || seen[id] {
			continue
		}
		seen[id] = true
		// Never trust an index row as evidence of a successful token transfer.
		logs, err := r.tronLogs(ctx, "wallet", id, to)
		if err == nil {
			for _, d := range logs {
				if d.PaidAt.After(solid) {
					out = append(out, Observation{Reference: d.Reference, Amount: d.Amount, At: d.PaidAt})
				}
			}
		}
		if len(seen) >= proofBatch || ctx.Err() != nil {
			break
		}
	}
	return out
}
