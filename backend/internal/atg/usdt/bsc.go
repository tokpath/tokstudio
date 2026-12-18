package usdt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func (r *Reader) rpc(ctx context.Context, method string, out any, params ...any) error {
	if params == nil {
		params = []any{}
	}
	in := map[string]any{"id": 1, "jsonrpc": "2.0", "method": method, "params": params}
	var env struct {
		Version string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Error   *struct {
			Code int `json:"code"`
		} `json:"error"`
		Result json.RawMessage `json:"result"`
	}
	if err := r.request(ctx, r.bscURL, false, in, &env); err != nil {
		return err
	}
	if env.Error != nil {
		return fmt.Errorf("USDT BSC %s RPC error %d", method, env.Error.Code)
	}
	if env.Version != "2.0" || env.ID != 1 || bytes.Equal(env.Result, []byte("null")) || json.Unmarshal(env.Result, out) != nil {
		return errProof
	}
	return nil
}

type bscBlock struct {
	number uint64
	hash   string
	at     time.Time
}

func hexNumber(n uint64) string { return "0x" + strconv.FormatUint(n, 16) }

func parseHex(v string) (uint64, bool) {
	n, err := strconv.ParseUint(strings.TrimPrefix(v, "0x"), 16, 64)
	return n, err == nil && strings.HasPrefix(v, "0x")
}

func (r *Reader) block(ctx context.Context, n string) (bscBlock, error) {
	var b struct{ Number, Hash, Timestamp string }
	if err := r.rpc(ctx, "eth_getBlockByNumber", &b, n, false); err != nil {
		return bscBlock{}, err
	}
	number, ok := parseHex(b.Number)
	sec, valid := parseHex(b.Timestamp)
	if !valid || !ok || number == 0 || sec == 0 || sec > 1<<35 || !hexWord(strings.TrimPrefix(b.Hash, "0x")) || n != "finalized" && n != hexNumber(number) {
		return bscBlock{}, errProof
	}
	return bscBlock{number, b.Hash, time.Unix(int64(sec), 0).UTC()}, nil
}

const bscBatch uint64 = 4096

// On first use only, locate the start by block time rather than assuming a
// block cadence. A worker that was offline for days must not skip a payment.
func (r *Reader) firstBlock(ctx context.Context, head bscBlock, since time.Time) (uint64, error) {
	if since.After(head.at) {
		return head.number + 1, nil
	}
	lo, hi := uint64(1), head.number
	if head.number > bscBatch {
		near, err := r.block(ctx, hexNumber(head.number-bscBatch))
		if err != nil {
			return 0, err
		}
		if near.at.Before(since) {
			return near.number + 1, nil
		}
		hi = near.number
	}
	for lo < hi {
		mid := lo + (hi-lo)/2
		b, err := r.block(ctx, hexNumber(mid))
		if err != nil {
			return 0, err
		}
		if b.at.Before(since) {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo, nil
}

type bscLog struct {
	Address, Data, BlockHash, BlockNumber, TransactionHash, LogIndex string
	Topics                                                           []string
	Removed                                                          bool
}

func (r *Reader) bsc(ctx context.Context, to string, c Cursor) (Page, error) {
	var chain string
	if err := r.rpc(ctx, "eth_chainId", &chain); err != nil {
		return Page{}, err
	}
	if chain != "0x38" {
		return Page{}, errProof
	}
	head, err := r.block(ctx, "finalized")
	if err != nil {
		return Page{}, err
	}
	if head.number < c.Block || head.at.Before(c.Through) {
		return Page{}, errProof
	}
	from := c.Block + 1
	if c.Block == 0 {
		from, err = r.firstBlock(ctx, head, c.Started)
		if err != nil {
			return Page{}, err
		}
	}
	end := head
	if from+bscBatch-1 < head.number {
		end, err = r.block(ctx, hexNumber(from+bscBatch-1))
		if err != nil {
			return Page{}, err
		}
	}
	page := Page{Through: end.at, Block: end.number, More: end.number < head.number}
	if from > end.number {
		return page, nil
	}
	var logs []bscLog
	filter := map[string]any{"address": bscContract, "fromBlock": hexNumber(from), "toBlock": hexNumber(end.number),
		"topics": []any{"0x" + transferTopic, nil, "0x" + strings.Repeat("0", 24) + to}}
	if err = r.rpc(ctx, "eth_getLogs", &logs, filter); err != nil {
		return Page{}, err
	}
	if logs == nil {
		return Page{}, errProof
	}
	blocks := map[uint64]bscBlock{end.number: end}
	for _, event := range logs {
		if event.Removed || !strings.EqualFold(event.Address, bscContract) {
			continue
		}
		number, ok := parseHex(event.BlockNumber)
		index, valid := parseHex(event.LogIndex)
		id := strings.ToLower(event.TransactionHash)
		if !ok || !valid || number < from || number > end.number || !strings.HasPrefix(id, "0x") || !hexWord(id[2:]) {
			return Page{}, errProof
		}
		reference := fmt.Sprintf("bep20:%s:%d", id, index)
		if c.Recorded[reference] {
			continue
		}
		if len(page.Deposits) >= proofBatch {
			page.Partial = true
			return page, nil
		}
		for i, v := range event.Topics {
			event.Topics[i] = strings.TrimPrefix(strings.ToLower(v), "0x")
		}
		amount, ok := eventAmount(event.Topics, strings.TrimPrefix(event.Data, "0x"), to, 18)
		if !ok {
			continue
		}
		block, seen := blocks[number]
		if !seen {
			block, err = r.block(ctx, hexNumber(number))
			if err != nil {
				return Page{}, err
			}
			blocks[number] = block
		}
		if !strings.EqualFold(block.hash, event.BlockHash) {
			return Page{}, errProof
		}
		if block.at.Before(c.Started) {
			continue
		}
		// Reverted transactions do not retain logs. Check the execution receipt
		// as well, so a stale log index cannot authorize a different block.
		var receipt struct{ Status, BlockHash, TransactionHash string }
		if err = r.rpc(ctx, "eth_getTransactionReceipt", &receipt, id); err != nil {
			return Page{}, err
		}
		if !strings.EqualFold(receipt.TransactionHash, id) || !strings.EqualFold(receipt.BlockHash, block.hash) {
			return Page{}, errProof
		}
		if receipt.Status == "0x0" {
			continue
		}
		if receipt.Status != "0x1" {
			return Page{}, errProof
		}
		page.Deposits = append(page.Deposits, Deposit{Reference: reference, Amount: amount, PaidAt: block.at})
	}
	return page, nil
}
