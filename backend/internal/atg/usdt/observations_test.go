package usdt

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBSCObservationRequiresReceiptAndFinalReRead(t *testing.T) {
	when := time.Unix(1700000000, 500e6).UTC()
	to := "0x" + strings.Repeat("0", 24) + strings.ToLower(testBSC[2:])
	hash := "0x" + strings.Repeat("a", 64)
	e := bscLog{Address: bscContract, BlockNumber: "0x65", BlockHash: hash, TransactionHash: "0x" + strings.Repeat("b", 64), LogIndex: "0x11",
		Data: fmt.Sprintf("0x%064x", 1000100000000000000), Topics: []string{"0x" + transferTopic, "0x" + strings.Repeat("2", 64), to}}
	final, success, allowLatest := false, false, true
	r := mockBSC(t, func(method string, params []any) (any, any) {
		switch method {
		case "eth_getBlockByNumber":
			if params[0] == "latest" && !allowLatest {
				t.Fatal("unexpected provisional request")
			}
			height, at := "0x65", when
			if params[0] == "finalized" && !final {
				height, at = "0x64", when.Add(-time.Second)
			}
			return map[string]any{"number": height, "hash": hash, "timestamp": hexNumber(uint64(at.Unix())), "milliTimestamp": hexNumber(uint64(at.UnixMilli()))}, nil
		case "eth_getLogs":
			filter := params[0].(map[string]any)
			if filter["fromBlock"] != "0x65" || filter["toBlock"] != "0x65" {
				t.Fatal(filter)
			}
			wrong, removed := e, e
			wrong.Address = "0x" + strings.Repeat("3", 40)
			removed.Removed = true
			return []bscLog{wrong, removed, e}, nil
		case "eth_getTransactionReceipt":
			status := "0x0"
			if success {
				status = "0x1"
			}
			return map[string]any{"transactionHash": e.TransactionHash, "blockHash": hash, "status": status, "logs": []bscLog{e}}, nil
		}
		t.Fatal(method)
		return nil, nil
	})
	scan := func(watch bool) Page {
		p, err := r.Read(t.Context(), BSC, testBSC, Cursor{Started: when.Add(-time.Minute), Block: 100, Watch: watch})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := scan(true); len(p.Observed)+len(p.Deposits)+len(p.Deferred) != 0 || p.Block != 100 {
		t.Fatal("bad receipt", p)
	}
	success = true
	observed := scan(true)
	if len(observed.Deposits) != 0 || len(observed.Observed) != 1 || observed.Observed[0].Amount.String() != "1.0001" ||
		observed.Block != 100 || !observed.Through.Before(when) {
		t.Fatal("unfinalized advanced cursor", observed)
	}
	final = true
	allowLatest = false
	p := scan(false)
	if len(p.Observed) != 0 || len(p.Deposits) != 1 || p.Deposits[0].Reference != observed.Observed[0].Reference || p.Block != 101 || !p.Deposits[0].PaidAt.Equal(when) {
		t.Fatal(p)
	}
}

func TestTRONObservationRequiresTokenLogAndSolidReceipt(t *testing.T) {
	r := New("test", "")
	when := time.Unix(1700000000, 0).UTC()
	id := strings.Repeat("c", 64)
	to, _ := tronHex(testTRON)
	contract, _ := tronHex(tronContract)
	event := map[string]any{"address": contract, "data": fmt.Sprintf("%064x", 1000110), "topics": []string{transferTopic, strings.Repeat("2", 64), strings.Repeat("0", 24) + to}}
	tx := map[string]any{"id": id, "blockTimeStamp": when.UnixMilli(), "receipt": map[string]string{"result": "SUCCESS"}, "log": []any{event}}
	solid := when.Add(-time.Minute)
	var receipt any
	r.http.Transport = mockNode(func(req *http.Request) any {
		switch req.URL.Path {
		case "/walletsolidity/getblock":
			return map[string]any{"block_header": map[string]any{"raw_data": map[string]any{"timestamp": solid.UnixMilli()}}}
		case "/v1/accounts/" + testTRON + "/transactions/trc20":
			rows := []any{}
			if req.URL.Query().Get("only_unconfirmed") == "true" {
				// The index value is untrusted and deliberately inaccurate.
				rows = append(rows, map[string]any{"type": "Transfer", "to": testTRON, "transaction_id": id, "value": "8000000", "token_info": map[string]string{"address": tronContract}})
			} else if req.URL.Query().Get("only_confirmed") != "true" {
				t.Fatal("missing finality selector")
			}
			return map[string]any{"success": true, "data": rows}
		case "/wallet/gettransactioninfobyid":
			return tx
		case "/walletsolidity/gettransactioninfobyid":
			return receipt
		}
		t.Fatal(req.URL.Path)
		return nil
	})
	scan := func(c Cursor) Page {
		p, err := r.Read(t.Context(), TRON, testTRON, c)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	c := Cursor{Started: when.Add(-10 * time.Second), Watch: true}
	event["address"] = "unrelated"
	if p := scan(c); len(p.Observed)+len(p.Deposits) != 0 {
		t.Fatal("wrong contract", p)
	}
	event["address"] = contract
	p := scan(c)
	if len(p.Deposits) != 0 || len(p.Observed) != 1 || p.Observed[0].Amount.String() != "1.00011" || !p.Through.Equal(solid) {
		t.Fatal(p)
	}
	c.Expected, c.Watch, c.Through = p.Observed, false, solid
	solid = when.Add(6 * time.Minute)
	receipt = map[string]any{"Error": "temporarily unavailable"}
	if p = scan(c); len(p.Dropped)+len(p.Deposits) != 0 {
		t.Fatal("temporary error erased observation", p)
	}
	receipt = map[string]any{}
	if p = scan(c); len(p.Dropped) != 1 || len(p.Deposits) != 0 {
		t.Fatal("no fork recovery", p)
	}
	receipt = tx
	if p = scan(c); len(p.Dropped) != 0 || len(p.Deposits) != 1 || p.Deposits[0].Reference != c.Expected[0].Reference {
		t.Fatal("index lag", p)
	}
}
