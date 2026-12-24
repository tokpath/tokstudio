package usdt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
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
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Result json.RawMessage `json:"result"`
	}
	if err := r.request(ctx, r.bscURL, false, in, &env); err != nil {
		return err
	}
	if env.Error != nil {
		// Inspect provider diagnostics only for classification. They can
		// contain endpoint credentials and must not reach logs.
		msg := strings.ToLower(env.Error.Message)
		switch {
		case env.Error.Code == 429 || strings.Contains(msg, "rate limit") || strings.Contains(msg, "too many requests") || strings.Contains(msg, "quota"):
			return ErrThrottled
		case method == "eth_getLogs" && (env.Error.Code == -32005 || strings.Contains(msg, "range") ||
			strings.Contains(msg, "too many results") || strings.Contains(msg, "too many logs") ||
			strings.Contains(msg, "more than") || strings.Contains(msg, "response size") || strings.Contains(msg, "too large") ||
			strings.Contains(msg, "limit") && strings.Contains(msg, "block")):
			return errRange
		}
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
	var b struct{ Number, Hash, Timestamp, MilliTimestamp, MixHash string }
	if err := r.rpc(ctx, "eth_getBlockByNumber", &b, n, false); err != nil {
		return bscBlock{}, err
	}
	number, ok := parseHex(b.Number)
	sec, valid := parseHex(b.Timestamp)
	if !valid || !ok || number == 0 || sec == 0 || sec > 1<<35 || !hexWord(strings.TrimPrefix(b.Hash, "0x")) || n != "finalized" && n != "latest" && n != hexNumber(number) {
		return bscBlock{}, errProof
	}
	// BSC returns the full epoch in milliseconds. RPCs omitting this
	// extension still carry the subsecond remainder in the header.
	ms, valid := parseHex(b.MilliTimestamp)
	if b.MilliTimestamp == "" {
		mix := strings.TrimPrefix(b.MixHash, "0x")
		if !hexWord(mix) {
			return bscBlock{}, errProof
		}
		remainder, _ := strconv.ParseUint(mix[60:], 16, 16)
		ms, valid = sec*1000+remainder, remainder < 1000
	}
	if !valid || ms/1000 != sec {
		return bscBlock{}, errProof
	}
	return bscBlock{number, b.Hash, time.UnixMilli(int64(ms)).UTC()}, nil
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

// A range failure is different from a transient node outage. Commit only
// the successful prefix, then resume at the next block. A failed single
// block stays at the cursor and is surfaced to the operator.
func (r *Reader) bscLogs(ctx context.Context, to string, head bscBlock, from, last uint64) ([]bscLog, bscBlock, error) {
	for {
		end := head
		if last != head.number {
			var err error
			end, err = r.block(ctx, hexNumber(last))
			if err != nil {
				return nil, bscBlock{}, err
			}
		}
		var logs []bscLog
		filter := map[string]any{"address": bscContract, "fromBlock": hexNumber(from), "toBlock": hexNumber(last),
			"topics": []any{"0x" + transferTopic, nil, "0x" + strings.Repeat("0", 24) + to}}
		err := r.rpc(ctx, "eth_getLogs", &logs, filter)
		if errors.Is(err, errRange) && from < last {
			last = from + (last-from)/2
			continue
		}
		if err == nil && logs == nil {
			err = errProof
		}
		return logs, end, err
	}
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
	if c.Retry != nil {
		from = c.Retry.Block
		if from == 0 || from > head.number {
			return Page{}, errProof
		}
	} else if c.Block == 0 {
		from, err = r.firstBlock(ctx, head, c.Started)
		if err != nil {
			return Page{}, err
		}
	}
	if from > head.number {
		return Page{Through: head.at, Block: head.number}, nil
	}
	last := min(from+bscBatch-1, head.number)
	if c.Retry != nil {
		last = from
	}
	logs, end, err := r.bscLogs(ctx, to, head, from, last)
	if err != nil {
		return Page{}, err
	}
	page := Page{Through: end.at, Block: end.number, More: end.number < head.number}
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
		ref := fmt.Sprintf("bep20:%s:%d", id, index)
		if c.Recorded[ref] || c.Retry != nil && ref != c.Retry.Reference {
			continue
		}
		if len(page.Deposits)+len(page.Deferred) >= proofBatch {
			page.Partial = true
			return page, nil
		}
		amount, ok := bscAmount(event, to)
		if !ok {
			continue
		}
		block, seen := blocks[number]
		if !seen {
			block, err = r.block(ctx, hexNumber(number))
			if err != nil {
				if page.deferProof(ctx, Proof{Reference: ref, Block: number, Amount: amount, At: block.at}, err) {
					return page, nil
				}
				continue
			}
			blocks[number] = block
		}
		if block.at.Before(c.Started) {
			continue
		}
		err = errProof
		if strings.EqualFold(block.hash, event.BlockHash) {
			err = r.verifyBSCLog(ctx, event, index)
		}
		if err != nil {
			if page.deferProof(ctx, Proof{Reference: ref, Block: number, Amount: amount, At: block.at}, err) {
				return page, nil
			}
			continue
		}
		page.Deposits = append(page.Deposits, Deposit{Reference: ref, Block: number, Amount: amount, PaidAt: block.at})
	}
	return page, nil
}

func bscAmount(event bscLog, to string) (ledger.Decimal, bool) {
	topics := make([]string, len(event.Topics))
	for i, v := range event.Topics {
		topics[i] = strings.TrimPrefix(strings.ToLower(v), "0x")
	}
	return eventAmount(topics, strings.TrimPrefix(event.Data, "0x"), to, 18)
}

// logIndex is relative to the whole block, not the offset in receipt.logs.
// Match all original topics (including the sender) and the unrounded value.
func (r *Reader) verifyBSCLog(ctx context.Context, event bscLog, index uint64) error {
	var receipt struct {
		Status, BlockHash, TransactionHash string
		Logs                               []bscLog
	}
	if err := r.rpc(ctx, "eth_getTransactionReceipt", &receipt, event.TransactionHash); err != nil {
		return err
	}
	if receipt.Status != "0x1" || !strings.EqualFold(receipt.TransactionHash, event.TransactionHash) ||
		!strings.EqualFold(receipt.BlockHash, event.BlockHash) {
		return errProof
	}
	found := false
	for _, log := range receipt.Logs {
		n, ok := parseHex(log.LogIndex)
		if !ok || n != index {
			continue
		}
		if found || log.Removed || !strings.EqualFold(log.Address, event.Address) || !strings.EqualFold(log.Data, event.Data) ||
			!strings.EqualFold(log.TransactionHash, event.TransactionHash) || !strings.EqualFold(log.BlockHash, event.BlockHash) ||
			!strings.EqualFold(log.BlockNumber, event.BlockNumber) || len(log.Topics) != len(event.Topics) {
			return errProof
		}
		for i, topic := range event.Topics {
			if !strings.EqualFold(topic, log.Topics[i]) {
				return errProof
			}
		}
		found = true
	}
	if !found {
		return errProof
	}
	return nil
}
