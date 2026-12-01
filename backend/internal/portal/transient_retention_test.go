package portal

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
)

func TestPostgresTransientRetentionKeepsBusinessReceipts(t *testing.T) {
	f := setupPortal(t)
	now := time.Now().UTC()
	expired := now.Add(-time.Hour)
	active := now.Add(time.Hour)
	for _, at := range []time.Time{expired, active} {
		v := emailVerification{
			ID: uuid.NewString(), BrandID: f.a.Installation.BrandID, Kind: "password_reset", Email: "retention@example.test",
			GenerationID: uuid.NewString(), CreatedAt: at.Add(-25 * time.Hour), ExpiresAt: at.Add(-24 * time.Hour), PurgeAfter: at,
		}
		if err := f.a.DB.Create(&v).Error; err != nil {
			t.Fatal(err)
		}
	}
	invite := commandRow{Scope: "staff-invite:" + f.a.Installation.OperatorID, BusinessKey: uuid.NewString(), Fingerprint: "test",
		Response: json.RawMessage(`{"id":"invitation-id","status":"invitation_created","access_url":"test link"}`), CreatedAt: now.Add(-73 * time.Hour)}
	order := commandRow{Scope: "order:" + uuid.NewString(), BusinessKey: uuid.NewString(), Fingerprint: "test",
		Response: json.RawMessage(`{"id":"order-id"}`), CreatedAt: now.Add(-73 * time.Hour)}
	if err := f.a.DB.Create([]*commandRow{&invite, &order}).Error; err != nil {
		t.Fatal(err)
	}
	mailPayload, _ := json.Marshal(portalMailPayload{VerificationID: uuid.NewString(), ExpiresAt: &expired})
	mailJob, err := f.a.Jobs.Enqueue(t.Context(), jobs.Input{Queue: "portal-mail", Kind: "verification", BusinessKey: uuid.NewString(), Payload: mailPayload})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Model(&jobs.Job{}).Where("id=?", mailJob.ID).Updates(map[string]any{"status": "dead", "created_at": expired}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.a.purgeExpiredTransientPortalData(t.Context(), now, 100); err != nil {
		t.Fatal(err)
	}
	var rows []emailVerification
	if err := f.a.DB.Find(&rows).Error; err != nil || len(rows) != 1 || !rows[0].PurgeAfter.After(now) {
		t.Fatal("retention removed a usable resend record or retained an expired one", len(rows), err)
	}
	var hasLink bool
	if err := f.a.DB.Raw("SELECT jsonb_exists(response,'access_url') FROM portal_commands WHERE scope=? AND business_key=?", invite.Scope, invite.BusinessKey).Row().Scan(&hasLink); err != nil || hasLink {
		t.Fatal("retention did not redact the expired invitation while preserving its receipt", hasLink, err)
	}
	var count int64
	if err := f.a.DB.Model(&commandRow{}).Where("scope=? AND business_key=?", order.Scope, order.BusinessKey).Count(&count).Error; err != nil || count != 1 {
		t.Fatal("retention removed a business command", count, err)
	}
	if err := f.a.DB.Model(&jobs.Job{}).Where("id=?", mailJob.ID).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("retention kept a dead, expired verification job", count, err)
	}
}
