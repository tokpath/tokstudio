package usdt

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func mockBSC(t *testing.T, answer func(string, []any) (any, any)) *Reader {
	t.Helper()
	r := New("", "")
	r.http.Transport = mockNode(func(req *http.Request) any {
		var body struct {
			Method string
			Params []any
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		var result, problem any
		if body.Method == "eth_chainId" {
			result = "0x38"
		} else {
			result, problem = answer(body.Method, body.Params)
		}
		return map[string]any{"id": 1, "jsonrpc": "2.0", "result": result, "error": problem}
	})
	return r
}

func TestBSCMillisecondsAndReceiptLogIdentity(t *testing.T) {
	to := "0x" + strings.Repeat("0", 24) + strings.ToLower(testBSC[2:])
	when := time.Unix(1700000000, 800e6).UTC()
	hash := "0x" + strings.Repeat("a", 64)
	event := bscLog{Address: bscContract, Topics: []string{"0x" + transferTopic, "0x" + strings.Repeat("1", 64), to}, Data: fmt.Sprintf("0x%064x", 9003217000000000000),
		BlockNumber: "0x65", BlockHash: hash, TransactionHash: "0x" + strings.Repeat("b", 64), LogIndex: "0x12"}
	other := event
	other.LogIndex = "0x13"
	var receipt []bscLog
	header := map[string]any{"number": event.BlockNumber, "timestamp": hexNumber(uint64(when.Unix())), "hash": hash, "milliTimestamp": hexNumber(uint64(when.UnixMilli()))}
	r := mockBSC(t, func(m string, p []any) (any, any) {
		switch m {
		case "eth_getBlockByNumber":
			return header, nil
		case "eth_getLogs":
			return []bscLog{event, other}, nil
		case "eth_getTransactionReceipt":
			return map[string]any{"transactionHash": event.TransactionHash, "blockHash": hash, "status": "0x1", "logs": receipt}, nil
		}
		t.Fatal(m)
		return nil, nil
	})
	scan := func(c Cursor) Page {
		p, err := r.Read(t.Context(), BSC, testBSC, c)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	receipt = []bscLog{other, event}
	c := Cursor{Started: when.Add(-500 * time.Millisecond), Block: 100}
	if p := scan(c); len(p.Deposits) != 2 || !p.Deposits[0].PaidAt.Equal(when) {
		t.Fatal(p)
	}
	if p := scan(Cursor{Started: when.Add(time.Millisecond), Block: 100}); len(p.Deposits) != 0 || len(p.Deferred) != 0 {
		t.Fatal("payment before order", p)
	}
	delete(header, "milliTimestamp")
	header["mixHash"] = fmt.Sprintf("0x%064x", 800)
	if p := scan(c); !p.Through.Equal(when) {
		t.Fatal(p)
	}
	header["mixHash"] = fmt.Sprintf("0x%064x", 1000)
	if _, e := r.block(t.Context(), "finalized"); !errors.Is(e, errProof) {
		t.Fatal("invalid millisecond remainder", e)
	}
	header["milliTimestamp"] = hexNumber(uint64(when.UnixMilli() + 1000))
	if _, e := r.block(t.Context(), "finalized"); !errors.Is(e, errProof) {
		t.Fatal("wrong second", e)
	}
	header["milliTimestamp"] = hexNumber(uint64(when.UnixMilli()))
	delete(header, "mixHash")
	for _, kind := range []string{"absent", "index", "amount", "contract", "sender", "recipient", "signature", "removed", "transaction", "block", "duplicate"} {
		bad := event
		bad.Topics = append([]string{}, event.Topics...)
		receipt = []bscLog{other}
		switch kind {
		case "index":
			bad.LogIndex = "0x3"
		case "amount":
			bad.Data = fmt.Sprintf("0x%064x", 9003217000000000001)
		case "contract":
			bad.Address = testBSC
		case "sender":
			bad.Topics[1] = to
		case "recipient":
			bad.Topics[2] = bad.Topics[1]
		case "signature":
			bad.Topics[0] = hash
		case "removed":
			bad.Removed = true
		case "transaction":
			bad.TransactionHash = hash
		case "block":
			bad.BlockHash = bad.TransactionHash
		case "duplicate":
			receipt = append(receipt, bad)
		}
		if kind != "absent" {
			receipt = append(receipt, bad)
		}
		p := scan(c)
		if len(p.Deposits) != 1 || !strings.HasSuffix(p.Deposits[0].Reference, ":19") || len(p.Deferred) != 1 || p.Deferred[0].Block != 101 || !strings.HasSuffix(p.Deferred[0].Reference, ":18") {
			t.Fatal(kind, p)
		}
		attempt := Cursor{Started: c.Started, Retry: &p.Deferred[0]}
		if _, err := r.Read(t.Context(), BSC, testBSC, attempt); !errors.Is(err, errProof) {
			t.Fatal(kind, err)
		}
		receipt = []bscLog{event, other}
		if p = scan(attempt); len(p.Deposits) != 1 || p.Deposits[0].Reference != attempt.Retry.Reference {
			t.Fatal("replayed wrong transfer", kind, p)
		}
	}
}

func TestBSCAdaptiveRangesAreContiguous(t *testing.T) {
	const head = 10000
	begin := uint64(head - bscBatch + 1)
	want := begin
	maxBlocks, calls, limited := uint64(1000), 0, false
	r := mockBSC(t, func(m string, p []any) (any, any) {
		switch m {
		case "eth_getBlockByNumber":
			n := uint64(head)
			if p[0] != "finalized" {
				n, _ = parseHex(p[0].(string))
			}
			return map[string]any{"number": hexNumber(n), "hash": fmt.Sprintf("0x%064x", n), "timestamp": hexNumber(n), "milliTimestamp": hexNumber(n*1000 + 350)}, nil
		case "eth_getLogs":
			calls++
			filter := p[0].(map[string]any)
			start, _ := parseHex(filter["fromBlock"].(string))
			end, _ := parseHex(filter["toBlock"].(string))
			if limited {
				return nil, map[string]any{"code": -32005, "message": "rate limit exceeded"}
			}
			if start != want || end < start || end > head {
				t.Fatalf("wanted block %d but read %d to %d", want, start, end)
			}
			if end-start+1 > maxBlocks {
				return nil, map[string]any{"code": -32602, "message": "block range is too wide"}
			}
			want = end + 1
			return []bscLog{}, nil
		}
		t.Fatal(m)
		return nil, nil
	})
	c := Cursor{Started: time.Unix(head-10, 0)}
	for n := 0; n < 16; n++ {
		p, err := r.Read(t.Context(), BSC, testBSC, c)
		if err != nil || p.Block+1 != want || p.Block <= c.Block {
			t.Fatal(p, err)
		}
		c.Block, c.Through = p.Block, p.Through
		if !p.More {
			break
		}
	}
	if want != head+1 || calls < 5 {
		t.Fatal(want, calls)
	}
	c.Block, c.Through = begin-1, time.Time{}
	want, maxBlocks, calls = begin, 0, 0
	if _, err := r.Read(t.Context(), BSC, testBSC, c); !errors.Is(err, errRange) || calls != 13 {
		t.Fatal("single-block failure must stop", calls, err)
	}
	limited, calls = true, 0
	if _, err := r.Read(t.Context(), BSC, testBSC, c); !errors.Is(err, ErrThrottled) || calls != 1 {
		t.Fatal("rate limit caused more requests", calls, err)
	}
}

func TestTRONDelayedIndexAndIsolatedProof(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	head := at.Add(6 * time.Minute)
	bad, good := strings.Repeat("1", 64), strings.Repeat("2", 64)
	to, _ := tronHex(testTRON)
	token, _ := tronHex(tronContract)
	repaired := false
	var reads int
	r := New("test", "")
	r.http.Transport = mockNode(func(req *http.Request) any {
		switch req.URL.Path {
		case "/walletsolidity/getblock":
			return map[string]any{"block_header": map[string]any{"raw_data": map[string]any{"timestamp": head.UnixMilli()}}}
		case "/v1/accounts/" + testTRON + "/transactions/trc20":
			q := req.URL.Query()
			rows := []any{}
			if !head.Before(at.Add(8*time.Minute)) && q.Get("min_timestamp") <= fmt.Sprint(at.UnixMilli()) && q.Get("max_timestamp") >= fmt.Sprint(at.UnixMilli()) {
				for _, id := range []string{bad, good} {
					rows = append(rows, map[string]any{"transaction_id": id, "type": "Transfer", "to": testTRON, "token_info": map[string]string{"address": tronContract}})
				}
			}
			return map[string]any{"success": true, "data": rows}
		case "/walletsolidity/gettransactioninfobyid":
			reads++
			var b map[string]string
			if e := json.NewDecoder(req.Body).Decode(&b); e != nil {
				t.Fatal(e)
			}
			if b["value"] == bad && !repaired {
				return map[string]any{}
			}
			return map[string]any{"id": b["value"], "blockTimeStamp": at.UnixMilli(), "receipt": map[string]string{"result": "SUCCESS"},
				"log": []any{map[string]any{"address": token, "topics": []string{transferTopic, strings.Repeat("2", 64), strings.Repeat("0", 24) + to}, "data": fmt.Sprintf("%064x", 1000123)}}}
		}
		t.Fatal(req.URL)
		return nil
	})
	scan := func(c Cursor) Page {
		p, e := r.Read(t.Context(), TRON, testTRON, c)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	c := Cursor{Started: at.Add(-time.Hour)}
	p := scan(c)
	c.Through = p.Through
	head = at.Add(8 * time.Minute)
	if p = scan(c); len(p.Deposits) != 0 || reads != 0 {
		t.Fatal("must reproduce missed live window", p)
	}
	head = at.Add(16 * time.Hour)
	review := Cursor{Started: head.Add(-24 * time.Hour), Until: head.Add(-time.Hour)}
	p = scan(review)
	if len(p.Deferred) != 1 || p.Deferred[0].Reference != "trc20:"+bad || len(p.Deposits) != 1 || !p.Deposits[0].PaidAt.Equal(at) || !p.Through.Equal(review.Until) {
		t.Fatal(p)
	}
	review.Recorded = map[string]bool{"trc20:" + good: true, "trc20:" + bad: true}
	if p2 := scan(review); len(p2.Deposits) != 0 || reads != 2 {
		t.Fatal("duplicate lookup", p2, reads)
	}
	repaired = true
	if p = scan(Cursor{Started: c.Started, Retry: &p.Deferred[0]}); len(p.Deposits) != 1 || reads != 3 || p.Deposits[0].Reference != "trc20:"+bad+":0" {
		t.Fatal(p, reads)
	}
}
