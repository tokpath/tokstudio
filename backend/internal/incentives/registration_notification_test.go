package incentives

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func TestPostgresRegistrationDeliveryNotifiesOnlyRewardRecipients(t *testing.T) {
	const kind = "registration.rewards_delivered"
	f := setup(t)
	f.s.SetRegistrationCoverage(f.coverage)
	inviter := f.register(t, "reward-inviter@example.test", "")
	policy := f.policy
	for _, tc := range []struct {
		name                     string
		inviteeATG, inviterATG   string
		wantInvitee, wantInviter bool
		qualifiedInviter         bool
	}{
		{name: "no-rewards", inviteeATG: "0", inviterATG: "0"},
		{name: "inviter-only", inviteeATG: "0", inviterATG: "2", wantInviter: true},
		{name: "invitee-only", inviteeATG: "5", inviterATG: "0", wantInvitee: true},
		{name: "both-recipients", inviteeATG: "5", inviterATG: "2", wantInvitee: true, wantInviter: true},
		{name: "kol-inviter", inviteeATG: "0", inviterATG: "2", qualifiedInviter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			policy, err = f.s.SetPolicy(f.ctx, nil, f.owner, f.operator, PolicyInput{
				ExpectedVersion: policy.Version, ThresholdATG: d("60"),
				InviteeATG: d(tc.inviteeATG), InviterATG: d(tc.inviterATG),
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.qualifiedInviter {
				if _, err := f.s.GrantQualification(f.ctx, nil, f.owner, f.operator, inviter.Customer.ID, "registration reward fixture"); err != nil {
					t.Fatal(err)
				}
			}
			v, err := f.org.BeginRegistration(f.ctx, nil, organization.RegistrationIntentRequest{
				BrandID: f.brand, Email: tc.name + "@example.test", InviteCode: inviter.InviteCode, Password: "test-only-strong-password",
			})
			if err != nil {
				t.Fatal(err)
			}
			promise, err := f.s.PrepareRegistrationPromise(f.ctx, nil, v.Intent)
			if err != nil {
				t.Fatal(err)
			}
			if tc.qualifiedInviter && (!promise.InviterATG.IsZero() || promise.CoverageReference != "") {
				t.Fatal("an existing KOL should not reserve inventory for an ordinary inviter gift")
			}
			if _, err := f.org.VerifyEmail(f.ctx, nil, v.Intent.ID, v.VerificationToken); err != nil {
				t.Fatal(err)
			}
			registered, err := f.org.CompleteRegistration(f.ctx, nil, organization.CompleteRegistrationInput{IntentID: v.Intent.ID, VerificationToken: v.VerificationToken}, f.s)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.DeliverRegistrationRewards(f.ctx, nil, v.Intent.ID); err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.wantInvitee {
				want = append(want, registered.Customer.ID)
			}
			if tc.wantInviter {
				want = append(want, inviter.Customer.ID)
			}
			slices.Sort(want)
			var events []Event
			if err := f.db.Where("aggregate_id=? AND kind=?", v.Intent.ID, kind).Find(&events).Error; err != nil {
				t.Fatal(err)
			}
			if len(want) == 0 {
				if len(events) != 0 {
					t.Fatal("a registration without rewards emitted a delivery event")
				}
				// A zero-reward event already in the outbox must also be safe to replay.
				legacy := Event{ID: uuid.NewString(), OperatorID: f.operator, AggregateID: v.Intent.ID, Kind: kind, Payload: json.RawMessage(`{}`), CreatedAt: time.Now().UTC()}
				if err := f.db.Create(&legacy).Error; err != nil {
					t.Fatal(err)
				}
				events = append(events, legacy)
			}
			if len(events) != 1 {
				t.Fatalf("delivery events = %d, want 1", len(events))
			}
			var got []string
			publications := 0
			sink := EventEnqueuerFunc(func(ctx context.Context, tx *gorm.DB, event Event) error {
				publications++
				audience, err := f.s.NotificationEventAudience(ctx, tx, event)
				for _, recipient := range audience {
					got = append(got, recipient.RecipientID)
				}
				return err
			})
			for range 2 {
				if err := f.s.PublishEvent(f.ctx, nil, events[0].ID, sink); err != nil {
					t.Fatal(err)
				}
			}
			if publications != 1 || !slices.Equal(got, want) {
				t.Fatalf("notification publications = %d, recipients = %v, want one publication to %v", publications, got, want)
			}
		})
	}
}
