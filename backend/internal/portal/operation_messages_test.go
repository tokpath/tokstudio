package portal

import (
	"bytes"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/operations"
)

func TestPostgresOperationsNotificationAndMail(t *testing.T) {
	f, p, a := opsRetail(t)
	actor := f.a.Installation.OwnerStaffID
	person := reviewStaff(t, f, actor, a.space, "peer@example.test", "operations")
	v := gin.H{"recipient_id": actor, "category": "mandatory", "title": "Example", "body": "Personal announcement", "dry_run": true}
	a.ok(t, "notice.announce", v)
	count := func(expected float64) {
		t.Helper()
		if n := a.ok(t, "notice.unreadCount", nil)["count"]; n != expected {
			t.Fatal(n)
		}
	}
	count(0)
	delete(v, "dry_run")
	k := uuid.NewString()
	id := a.call(t, "notice.announce", v, 200, k)["notice_id"]
	if id == nil || id != a.call(t, "notice.announce", v, 200, k)["notice_id"] {
		t.Fatal("announcement replay")
	}
	count(1)
	v["recipient_id"] = person.ID
	other := a.ok(t, "notice.announce", v)["notice_id"]
	_, e := f.a.Operations.Emit(t.Context(), nil, operations.Notification{OperatorID: a.space, RecipientID: person.ID, BusinessKey: "risk:synthetic", Category: "mandatory", Severity: "info", Title: "Peer only", Body: "private"})
	opsCheck(t, e)
	if n := len(a.ok(t, "notice.list", nil)["items"].([]any)); n != 1 {
		t.Fatal("exposed peer messages")
	}
	notices := a.ok(t, "notice.list", gin.H{"view": "announcements", "recipient_id": person.ID})
	if len(notices["items"].([]any)) != 1 {
		t.Fatal(notices)
	}
	opsFind(t, notices, "id", other)
	a.call(t, "notice.read", gin.H{"notice_id": other}, 403)
	a.ok(t, "notice.read", gin.H{"notice_id": id})
	count(0)
	v["recipient_id"] = actor
	a.ok(t, "notice.announce", v)
	k = uuid.NewString()
	a.call(t, "notice.readAll", nil, 200, k)
	count(0)
	a.ok(t, "notice.announce", v)
	a.call(t, "notice.readAll", nil, 200, k)
	count(1)
	if n, e := f.a.Operations.UnreadNotificationCount(t.Context(), person.ID, a.space); e != nil || n != 2 {
		t.Fatal(n, e)
	}
	if len(f.box.messages) != 0 {
		t.Fatal("ordinary notice sent mail")
	}
	config := gin.H{"mode": "custom", "expected_version": 0, "enabled": true, "host": "smtp.example.test", "port": 465, "username": "mock", "password": "private-test-value", "security": "tls", "from": "sender@example.test"}
	config["dry_run"] = true
	p.ok(t, "mail.configure", config)
	if p.ok(t, "mail.get", nil)["password_set"] != false {
		t.Fatal("mail leaked out of preview")
	}
	delete(config, "dry_run")
	r := p.ok(t, "mail.configure", config)
	if v := p.ok(t, "mail.get", nil); v["password_set"] != true || v["version"] != r["version"] || bytes.Contains(opJSON(v), []byte("private-test-value")) {
		t.Fatal("mail settings")
	}
	inherited := a.ok(t, "mail.get", nil)
	if inherited["inherited"] != true || inherited["username"] != "" || inherited["password_set"] != false {
		t.Fatal("default settings visible")
	}
	config["host"] = "mail.oem.example.test"
	v = a.ok(t, "mail.configure", config)
	a.call(t, "mail.configure", config, 409)
	config["expected_version"] = v["version"]
	config["password"] = ""
	config["host"] = "mail.changed.example.test"
	if err := a.call(t, "mail.configure", config, 400); err["code"] != "mail_credentials_required" {
		t.Fatal(err)
	}
	config["host"] = "mail.oem.example.test"
	v = a.ok(t, "mail.configure", config)
	if v["password_set"] != true {
		t.Fatal("preserved password lost")
	}
	k = uuid.NewString()
	for range 2 {
		test := a.call(t, "mail.test", nil, 200, k)
		if test["submission"] != "accepted" || test["delivery"] != "unknown" {
			t.Fatal(test)
		}
	}
	if len(f.box.messages) != 1 || f.box.messages[0].To != "owner@example.test" {
		t.Fatal("wrong test recipient or replay")
	}
	if a.ok(t, "mail.configure", gin.H{"mode": "platform", "expected_version": v["version"]})["inherited"] != true {
		t.Fatal("inheritance")
	}
}
