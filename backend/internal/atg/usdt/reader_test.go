package usdt

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	testTRON = "TDp4x8kCJ6aHz8wnqZgkaVQAm2ajH1og3L"
	testBSC  = "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359"
)

type mockNode func(*http.Request) any

func (fn mockNode) RoundTrip(req *http.Request) (*http.Response, error) {
	data, err := json.Marshal(fn(req))
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, err
}

func TestAddressesAndContracts(t *testing.T) {
	for _, tc := range []struct {
		network, address string
		ok               bool
	}{
		{TRON, testTRON, true}, {TRON, testTRON[:33] + "A", false}, {TRON, tronContract, false}, {TRON, testBSC, false},
		{BSC, testBSC, true}, {BSC, strings.ToLower(testBSC), true}, {BSC, "0xFB" + testBSC[4:], false},
		{BSC, testTRON, false}, {BSC, bscContract, false}, {BSC, "0x" + strings.Repeat("0", 40), false},
	} {
		if _, ok := Address(tc.network, tc.address); ok != tc.ok {
			t.Fatal(tc)
		}
	}
	if token, valid := tronHex(tronContract); !valid || token != "a614f803b6fd780986a42c78ec9c7f77e6ded13c" {
		t.Fatal(token)
	}
}

func TestTRONFinalizedReceiptAndPagination(t *testing.T) {
	reader := New("test-token", "")
	id := strings.Repeat("a", 64)
	to, _ := tronHex(testTRON)
	contract, _ := tronHex(tronContract)
	when := time.Unix(1700000000, 0).UTC()
	calls, pages := 0, 0
	reader.http.Transport = mockNode(func(req *http.Request) any {
		if req.URL.Host != "api.trongrid.io" || req.Header.Get("TRON-PRO-API-KEY") != "test-token" {
			t.Fatal("wrong endpoint")
		}
		switch req.URL.Path {
		case "/walletsolidity/getblock":
			return map[string]any{"block_header": map[string]any{"raw_data": map[string]any{"timestamp": when.UnixMilli()}}}
		case "/v1/accounts/" + testTRON + "/transactions/trc20":
			pages++
			q := req.URL.Query()
			if q.Get("only_confirmed") != "true" || q.Get("only_to") != "true" || q.Get("contract_address") != tronContract || q.Get("min_timestamp") == "" || q.Get("max_timestamp") == "" {
				t.Fatal(q)
			}
			next := "more"
			if q.Get("fingerprint") == "more" {
				next = ""
			}
			return map[string]any{"success": true, "meta": map[string]any{"fingerprint": next}, "data": []any{
				map[string]any{"type": "Transfer", "to": testTRON, "transaction_id": id, "token_info": map[string]string{"address": tronContract}},
				map[string]any{"type": "Approval", "to": testTRON, "transaction_id": "invalid", "token_info": map[string]string{"address": tronContract}},
			}}
		case "/walletsolidity/gettransactioninfobyid":
			calls++
			event := func(a, dest string) any {
				return map[string]any{"address": a, "data": fmt.Sprintf("%064x", 1000312), "topics": []string{transferTopic, strings.Repeat("1", 64), strings.Repeat("0", 24) + dest}}
			}
			return map[string]any{"id": id, "blockTimeStamp": when.UnixMilli(), "receipt": map[string]string{"result": "SUCCESS"},
				"log": []any{event("bad", to), event(contract, to), event(contract, strings.Repeat("2", 40)), event(contract, to)}}
		default:
			t.Fatal(req.URL.Path)
		}
		return nil
	})
	p, err := reader.Read(t.Context(), TRON, testTRON, Cursor{Started: when.Add(-time.Minute)})
	if err != nil || calls != 1 || pages != 2 || len(p.Deposits) != 2 || p.Deposits[0].Reference != "trc20:"+id+":1" || p.Deposits[1].Reference != "trc20:"+id+":3" || p.Deposits[0].Amount.String() != "1.000312" || !p.Through.Equal(when) {
		t.Fatal(p, err, calls, pages)
	}
}

func TestTRONResumeFromPersistedBatch(t *testing.T) {
	when := time.Unix(1700000000, 0).UTC()
	to, _ := tronHex(testTRON)
	contract, _ := tronHex(tronContract)
	var rows []any
	for i := range proofBatch + 2 {
		rows = append(rows, map[string]any{"type": "Transfer", "to": testTRON,
			"transaction_id": fmt.Sprintf("%064x", i+1), "token_info": map[string]string{"address": tronContract}})
	}
	proofs := 0
	node := mockNode(func(req *http.Request) any {
		switch req.URL.Path {
		case "/walletsolidity/getblock":
			return map[string]any{"block_header": map[string]any{"raw_data": map[string]any{"timestamp": when.UnixMilli()}}}
		case "/v1/accounts/" + testTRON + "/transactions/trc20":
			return map[string]any{"success": true, "data": rows}
		case "/walletsolidity/gettransactioninfobyid":
			proofs++
			var body map[string]string
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			return map[string]any{"id": body["value"], "blockTimeStamp": when.UnixMilli(), "receipt": map[string]string{"result": "SUCCESS"},
				"log": []any{map[string]any{"address": contract, "topics": []string{transferTopic, strings.Repeat("1", 64), strings.Repeat("0", 24) + to}, "data": fmt.Sprintf("%064x", 1000000)}}}
		default:
			t.Fatal(req.URL.Path)
		}
		return nil
	})
	c := Cursor{Started: when.Add(-time.Minute), Recorded: map[string]bool{}}
	for i, want := range []int{proofBatch, 2, 0} {
		r := New("test", "")
		r.http.Transport = node
		page, err := r.Read(t.Context(), TRON, testTRON, c)
		if err != nil || page.Partial != (i == 0) || len(page.Deposits) != want {
			t.Fatal(i, page, err)
		}
		for _, d := range page.Deposits {
			c.Recorded[strings.TrimSuffix(d.Reference, ":0")] = true
		}
	}
	if len(c.Recorded) != len(rows) || proofs != len(rows) {
		t.Fatal("missing or repeated proof", len(c.Recorded), proofs)
	}
}

func TestBSCFinalizedOnlyWithExactTransfer(t *testing.T) {
	r := New("not-for-bsc", "")
	addr := strings.ToLower(testBSC[2:])
	head := "0x" + strings.Repeat("1", 64)
	hash := "0x" + strings.Repeat("9", 64)
	when := time.Unix(1700000000, 0).UTC()
	target := "0x" + strings.Repeat("0", 24) + addr
	chain, status := "0x38", "0x1"
	event := bscLog{Address: bscContract, BlockNumber: "0x2a", BlockHash: head, TransactionHash: hash, LogIndex: "0xa",
		Topics: []string{"0x" + transferTopic, "0x" + strings.Repeat("2", 64), target}, Data: fmt.Sprintf("0x%064x", 1000312000000000001)}
	r.http.Transport = mockNode(func(req *http.Request) any {
		if req.Header.Get("TRON-PRO-API-KEY") != "" {
			t.Fatal("cross-chain credential leak")
		}
		var call struct {
			Method string
			Params []any
		}
		if err := json.NewDecoder(req.Body).Decode(&call); err != nil {
			t.Fatal(err)
		}
		var result any
		switch call.Method {
		case "eth_chainId":
			result = chain
		case "eth_getBlockByNumber":
			if call.Params[0] != "finalized" {
				t.Fatal(call.Params)
			}
			result = map[string]any{"number": "0x2a", "hash": head, "timestamp": hexNumber(uint64(when.Unix())), "milliTimestamp": hexNumber(uint64(when.UnixMilli()))}
		case "eth_getLogs":
			filter := call.Params[0].(map[string]any)
			if filter["fromBlock"] != "0x29" || filter["toBlock"] != "0x2a" || filter["address"] != bscContract || filter["topics"].([]any)[2] != target {
				t.Fatal(filter)
			}
			removed, fake := event, event
			removed.Removed = true
			fake.Address = "0x" + strings.Repeat("4", 40)
			result = []bscLog{removed, fake, event}
		case "eth_getTransactionReceipt":
			result = map[string]any{"blockHash": head, "status": status, "transactionHash": hash, "logs": []bscLog{event}}
		default:
			t.Fatal(call.Method)
		}
		return map[string]any{"id": 1, "jsonrpc": "2.0", "result": result}
	})
	scan := func() (Page, error) {
		return r.Read(t.Context(), BSC, testBSC, Cursor{Started: when.Add(-time.Minute), Block: 40})
	}
	p, err := scan()
	if err != nil || p.Block != 42 || len(p.Deposits) != 1 || p.Deposits[0].Reference != "bep20:"+hash+":10" || p.Deposits[0].Amount.String() != "1.000312000000000001" {
		t.Fatal(p, err)
	}
	status = "0x0"
	if p, err = scan(); err != nil || len(p.Deposits) != 0 {
		t.Fatal("accepted failed receipt", p, err)
	}
	chain = "0x1"
	if _, err = scan(); err == nil {
		t.Fatal("Ethereum accepted as BSC")
	}
}
