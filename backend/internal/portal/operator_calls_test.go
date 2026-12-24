package portal

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"strings"
	"testing"
	"time"
)

func TestPostgresOperatorCallsOnlyRetailScope(t *testing.T) {
	f := setupPortal(t)
	ch, owner, restricted := reviewChannel(t, f)
	op, key, cust, brand := ch.Operator.ID, uuid.NewString(), uuid.NewString(), uuid.NewString()
	id, foreign := uuid.NewString(), uuid.NewString()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	const pw = "Local-call-82"
	hash, e := organization.HashPassword(pw)
	check(e)
	check(f.a.DB.Model(&Staff{}).Where("id IN ?", []string{owner.ID, restricted.ID}).Update("password_hash", hash).Error)
	check(f.a.DB.Exec(`INSERT INTO usage_keys(id,customer_id,brand_id,name,prefix,token_hash,status,period,timezone,version,created_at,updated_at)
 VALUES(?,?,?,'Review App','fixture','hidden-credential','active','month','UTC',1,now(),now())`, key, cust, brand).Error)
	check(f.a.DB.Exec(`UPDATE tokenhub_model_pools SET names='{"ja":"高速","en":"Fast pool"}' WHERE id=(SELECT pool_id FROM usage_keys WHERE id=?)`, key).Error)
	now := time.Now().UTC().Add(-time.Minute)
	for request, scope := range map[string]string{id: op, foreign: f.a.Installation.OperatorID} {
		check(f.a.DB.Exec(`INSERT INTO usage_requests(id,customer_id,operator_id,brand_id,ownership_version,key_id,business_key,fingerprint,model_id,model_call_name,operation,streaming,status,accepted_at,usage_deadline,window_start,estimate_atg,price_snapshot,candidates,settlement)
 VALUES(?,?,?,?,1,?,?,'fixture','fixture','same-name','chat',false,'free',?,?,?,0,'{}','[{"secret":"hidden-route"}]','{"usage":{"measurements":[{"component":"output","unit":"token","quantity":"7"}],"evidence":{"raw":"hidden-input"}}}')`, request, cust, scope, brand, key, request, now, now, now).Error)
	}
	base := "/v1/operators/" + op
	f.login(t, "staff", owner.Email, pw)
	for query, count := range map[string]int{"": 1, "?key=Review&model=same&source=api&status=free&customer=" + cust: 1, "?source=playground": 0, "?record=" + foreign: 0, "?q=" + foreign: 0, "?key=unknown": 0, "?pool=fast": 1, "?pool=%E9%AB%98%E9%80%9F": 1, "?pool=unknown": 0, "?pool_id=" + uuid.NewString(): 0, "?key_id=" + key: 1, "?record=" + id: 1} {
		status, out, _ := f.call(t, "GET", base+"/reports/calls"+query, nil, "")
		mustOK(t, status, out)
		wire, _ := json.Marshal(out)
		items := out["items"].([]any)
		if len(items) != count || strings.Contains(string(wire), "hidden-") || strings.Contains(string(wire), "estimate_atg") || strings.Contains(string(wire), foreign) {
			t.Fatalf("%s %s", query, wire)
		}
		if count == 1 {
			r := items[0].(map[string]any)
			if r["id"] != id || !strings.Contains(string(wire), "Fast pool") || r["key_name"] != "Review App" || r["model_call_name"] != "same-name" || !strings.Contains(string(wire), `"quantity":"7"`) {
				t.Fatalf("missing dimensions %s", wire)
			}
		}
	}
	if status, _, _ := f.call(t, "GET", base+"/requests", nil, ""); status != 403 {
		t.Fatalf("platform audit exposed: %d", status)
	}
	f.login(t, "staff", restricted.Email, pw)
	if status, _, _ := f.call(t, "GET", base+"/reports/calls", nil, ""); status != 403 {
		t.Fatalf("denied role: %d", status)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	if status, _, _ := f.call(t, "GET", "/v1/operators/"+f.a.Installation.OperatorID+"/reports/calls", nil, ""); status != 403 {
		t.Fatalf("platform crossed into retail page: %d", status)
	}
}
