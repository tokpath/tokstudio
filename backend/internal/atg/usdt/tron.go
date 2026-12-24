package usdt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const tronAPI = "https://api.trongrid.io"

type tronTransfers struct {
	Success bool `json:"success"`
	Data    []struct {
		ID        string `json:"transaction_id"`
		Timestamp int64  `json:"block_timestamp"`
		Type      string `json:"type"`
		To        string `json:"to"`
		From      string `json:"from"`
		Value     string `json:"value"`
		Token     struct {
			Address string `json:"address"`
		} `json:"token_info"`
	} `json:"data"`
	Meta struct {
		Fingerprint string `json:"fingerprint"`
	} `json:"meta"`
}

func (r *Reader) tron(ctx context.Context, address string, c Cursor) (Page, error) {
	var head struct {
		Header struct {
			Raw struct {
				Timestamp int64 `json:"timestamp"`
			} `json:"raw_data"`
		} `json:"block_header"`
	}
	if err := r.request(ctx, tronAPI+"/walletsolidity/getblock", true, map[string]bool{"detail": false}, &head); err != nil {
		return Page{}, err
	}
	if head.Header.Raw.Timestamp <= 0 {
		return Page{}, errProof
	}
	latest := time.UnixMilli(head.Header.Raw.Timestamp).UTC()
	to, _ := tronHex(address)
	if c.Retry != nil {
		id := strings.TrimPrefix(c.Retry.Reference, "trc20:")
		if !hexWord(id) {
			return Page{}, errProof
		}
		deposits, err := r.tronReceipt(ctx, id, to)
		return Page{Through: latest, Deposits: deposits}, err
	}
	// The account index can lag the solidified node. Re-read the overlap after a
	// reconnect too. The event key uses the index in the full receipt, never the
	// address API's page or position (a single transfer batch can pay many users).
	from := c.Since()
	until := from.Add(6 * time.Hour)
	if !c.Until.IsZero() {
		// A bounded review has its own fixed time window. Do not move or
		// rewind the live scan to compensate for index lag.
		until = c.Until
	}
	if latest.Before(until) {
		until = latest
	}
	if until.Before(c.Through) {
		return Page{}, errProof
	}
	page := Page{Through: until, More: c.Until.IsZero() && until.Before(latest)}
	if until.Before(from) {
		return page, nil
	}
	query := url.Values{
		"contract_address": {tronContract}, "only_to": {"true"}, "only_confirmed": {"true"},
		"order_by": {"block_timestamp,asc"}, "limit": {"200"},
		"min_timestamp": {strconv.FormatInt(from.UnixMilli(), 10)},
		"max_timestamp": {strconv.FormatInt(until.UnixMilli(), 10)},
	}
	seen := map[string]bool{}
	for {
		var rows tronTransfers
		path := tronAPI + "/v1/accounts/" + address + "/transactions/trc20?" + query.Encode()
		if err := r.request(ctx, path, true, nil, &rows); err != nil {
			return Page{}, err
		}
		if !rows.Success || rows.Data == nil {
			return Page{}, errProof
		}
		for _, row := range rows.Data {
			if row.Type != "Transfer" || row.To != address || row.From == address || row.Value == "0" || row.Token.Address != tronContract {
				continue
			}
			id := strings.ToLower(row.ID)
			if seen[id] || c.Recorded["trc20:"+id] {
				continue
			}
			if !hexWord(id) {
				return Page{}, errProof
			}
			seen[id] = true
			if len(page.Deposits)+len(page.Deferred) >= proofBatch {
				page.Partial = true
				return page, nil
			}
			deposits, err := r.tronReceipt(ctx, id, to)
			if err != nil || len(deposits) == 0 {
				proof := Proof{Reference: "trc20:" + id}
				if row.Timestamp > 0 {
					proof.At = time.UnixMilli(row.Timestamp).UTC()
				}
				if page.deferProof(ctx, proof, err) {
					return page, nil
				}
				continue
			}
			for _, d := range deposits {
				if !d.PaidAt.Before(c.Started) && !d.PaidAt.After(until) {
					page.Deposits = append(page.Deposits, d)
				}
			}
		}
		if rows.Meta.Fingerprint == "" {
			break
		}
		if query.Get("fingerprint") == rows.Meta.Fingerprint {
			return Page{}, errProof
		}
		query.Set("fingerprint", rows.Meta.Fingerprint)
	}
	// The index can lag the solidified chain. Resolve any observed transfer
	// by transaction ID as well. Only an explicitly absent/failed receipt
	// can clear the observation; timeouts and malformed proofs cannot.
	for _, candidate := range c.Expected {
		if candidate.At.After(until) {
			continue
		}
		ref := ProofKey(TRON, candidate.Reference)
		id := strings.TrimPrefix(ref, "trc20:")
		if !hexWord(id) || seen[id] || c.Recorded[ref] {
			continue
		}
		if len(page.Deposits)+len(page.Deferred) >= proofBatch {
			break
		}
		seen[id] = true
		logs, err := r.tronReceipt(ctx, id, to)
		if err == nil && len(logs) > 0 {
			page.Deposits = append(page.Deposits, logs...)
		}
		if (err == nil && len(logs) == 0 || errors.Is(err, errAbsent)) && !until.Before(candidate.At.Add(5*time.Minute)) {
			page.Dropped = append(page.Dropped, ref)
		}
	}
	return page, nil
}

var errAbsent = errors.New("USDT receipt not found")

func (r *Reader) tronReceipt(ctx context.Context, id, to string) ([]Deposit, error) {
	return r.tronLogs(ctx, "walletsolidity", id, to)
}

func (r *Reader) tronLogs(ctx context.Context, node, id, to string) ([]Deposit, error) {
	var tx struct {
		ID        string `json:"id"`
		Timestamp int64  `json:"blockTimeStamp"`
		Receipt   struct {
			Result string `json:"result"`
		} `json:"receipt"`
		Log []struct {
			Address string   `json:"address"`
			Topics  []string `json:"topics"`
			Data    string   `json:"data"`
		} `json:"log"`
	}
	var raw json.RawMessage
	if err := r.request(ctx, tronAPI+"/"+node+"/gettransactioninfobyid", true, map[string]string{"value": id}, &raw); err != nil {
		return nil, err
	}
	// A missing receipt is returned as {}. A proxy can return a different
	// HTTP 200 error payload. Never re-open payment on that evidence.
	if bytes.Equal(raw, []byte("{}")) {
		return nil, errAbsent
	}
	if json.Unmarshal(raw, &tx) != nil || !strings.EqualFold(tx.ID, id) || tx.Timestamp <= 0 || tx.Receipt.Result == "" {
		return nil, errProof
	}
	if tx.Receipt.Result != "SUCCESS" {
		return nil, nil
	}
	contract, _ := tronHex(tronContract)
	var found []Deposit
	for i, log := range tx.Log {
		if !strings.EqualFold(log.Address, contract) {
			continue
		}
		amount, ok := eventAmount(log.Topics, log.Data, to, 6)
		if !ok {
			continue
		}
		found = append(found, Deposit{Reference: fmt.Sprintf("trc20:%s:%d", id, i), Amount: amount, PaidAt: time.UnixMilli(tx.Timestamp).UTC()})
	}
	return found, nil
}
