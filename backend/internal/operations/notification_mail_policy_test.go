package operations

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRenewalEmailCycleFollowsCustomerAcrossOperatorTransfer(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		name := "pending mail moves"
		if accepted {
			name = "accepted mail stays unique"
		}
		t.Run(name, func(t *testing.T) {
			s, _, sender, from, customer := opsFixture(t)
			ctx := t.Context()
			subscription := upcomingFundingFixture(from, customer)
			if err := s.NotifyAdvanceRenewalShortfall(ctx, nil, subscription); err != nil {
				t.Fatal(err)
			}
			original, err := s.ListNotifications(ctx, customer, from, nil, 10)
			if err != nil || len(original) != 1 {
				t.Fatal(original, err)
			}
			if accepted {
				if ds, err := s.RunNotifications(ctx, 10); err != nil || len(ds) != 1 || ds[0].State != "accepted" {
					t.Fatal(ds, err)
				}
			} else {
				if err := s.DB.Table("operations_deliveries").Where("notification_id=?", original[0].ID).Updates(map[string]any{"state": "processing", "lease_until": time.Now().Add(time.Minute)}).Error; err != nil {
					t.Fatal(err)
				}
			}

			to := uuid.NewString()
			subscription.OperatorID = to
			s.Recipients = operationRecipients{to, customer}
			if !accepted {
				if err := s.NotifyAdvanceRenewalShortfall(ctx, nil, subscription); !errors.Is(err, ErrNotReady) {
					t.Fatal("new delivery raced a live SMTP lease", err)
				}
				if err := s.DB.Table("operations_deliveries").Where("notification_id=?", original[0].ID).Update("lease_until", time.Now().Add(-time.Second)).Error; err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := s.NotifyAdvanceRenewalShortfall(ctx, nil, subscription); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.ListNotifications(ctx, customer, from, nil, 10); !errors.Is(err, ErrForbidden) {
				t.Fatal("previous operator's inbox was exposed", err)
			}
			current, err := s.ListNotifications(ctx, customer, to, nil, 10)
			if err != nil || len(current) != 1 || current[0].ID == original[0].ID {
				t.Fatal("current operator did not get its own single inbox entry", current, err)
			}
			if _, err := s.RunNotifications(ctx, 10); err != nil {
				t.Fatal(err)
			}
			oldDelivery, err := s.GetDelivery(ctx, nil, original[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			newDelivery, err := s.GetDelivery(ctx, nil, current[0].ID)
			if err != nil || sender.calls.Load() != 1 {
				t.Fatal("same renewal phase sent again or lost its pending mail", sender.calls.Load(), err)
			}
			if accepted && (oldDelivery.State != "accepted" || newDelivery.ErrorCode != "renewal_cycle_already_accepted") {
				t.Fatal("accepted email did not keep its history", oldDelivery, newDelivery)
			}
			if !accepted && (oldDelivery.ErrorCode != "recipient_scope_changed" || newDelivery.State != "accepted") {
				t.Fatal("queued email did not follow the customer", oldDelivery, newDelivery)
			}
		})
	}
}

func TestNotificationMailPolicyMigrationPreservesInboxAndValidRenewalMail(t *testing.T) {
	const migrationPath = "0017_notification_mail_policy.sql"
	db := operationsDBBefore(t, migrationPath)
	if err := db.Exec(`CREATE TABLE commerce_events (id uuid PRIMARY KEY,aggregate_id uuid,kind text,payload jsonb);
CREATE TABLE commerce_subscriptions (id uuid PRIMARY KEY,customer_id uuid);`).Error; err != nil {
		t.Fatal(err)
	}
	operator, recipient, subscription := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if err := db.Exec("INSERT INTO commerce_subscriptions VALUES (?,?)", subscription, recipient).Error; err != nil {
		t.Fatal(err)
	}
	due := time.Now().UTC().Truncate(time.Microsecond)
	insert := func(kind string, cycle time.Time, state string) string {
		t.Helper()
		notice, event := uuid.NewString(), uuid.NewString()
		if err := db.Exec("INSERT INTO commerce_events VALUES (?,?,?,jsonb_build_object('cycle_due_at',?::timestamptz))", event, subscription, kind, cycle).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`INSERT INTO operations_notifications (id,operator_id,recipient_id,business_key,category,severity,title,body,reference,fingerprint,created_at,read_at)
VALUES (?,?,?,?,'mandatory','info','Existing title','Existing body',?,'legacy-fingerprint',clock_timestamp(),clock_timestamp())`, notice, operator, recipient, "commerce:"+event, "subscription:"+subscription).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(`INSERT INTO operations_deliveries (notification_id,state,message_ciphertext,next_attempt_at,lease_until)
VALUES (?,?,'previously queued data',clock_timestamp(),clock_timestamp())`, notice, state).Error; err != nil {
			t.Fatal(err)
		}
		return notice
	}
	processing := insert("order.delivered", due, "processing")
	needsAttention := insert("renewal.confirmation_required", due, "needs_attention")
	duplicate := insert(renewalInsufficientFunds, due, "pending")
	accepted := insert(renewalInsufficientFunds, due, "accepted")
	ordinaryAccepted := insert("order.created", due, "accepted")
	nextCycle := due.Add(24 * time.Hour)
	pending := insert(renewalInsufficientFunds, nextCycle, "pending")

	migration, err := migrations.ReadFile("migrate/" + migrationPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Exec(string(migration)).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, state, emailKey string
	}{
		{processing, "suppressed", ""}, {needsAttention, "suppressed", ""}, {duplicate, "suppressed", ""},
		{accepted, "accepted", failedFundingKey + renewalCycleKey(subscription, due)}, {ordinaryAccepted, "accepted", ""},
		{pending, "pending", failedFundingKey + renewalCycleKey(subscription, nextCycle)},
	} {
		var n Notification
		if err = db.First(&n, "id=?", tc.id).Error; err != nil || n.ReadAt == nil || n.Title != "Existing title" || n.EmailKey != tc.emailKey {
			t.Fatal("notification identity, content or read evidence was lost", n, err)
		}
		var d struct {
			Delivery
			MessageCiphertext string
		}
		if err = db.Table("operations_deliveries").Where("notification_id=?", tc.id).Take(&d).Error; err != nil || d.State != tc.state {
			t.Fatal("wrong migrated delivery state", d.Delivery, err)
		}
		if d.State == "suppressed" && (d.ErrorCode != "in_app_only" || d.MessageCiphertext != "" || d.LeaseUntil != nil) {
			t.Fatal("in-app-only delivery can still be resumed", d.Delivery)
		}
	}
}
