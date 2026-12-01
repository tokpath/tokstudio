package incentives

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func TestPostgresManualQualificationStartsAtGrantAndDoesNotReplayEarlierCommission(t *testing.T) {
	f := setup(t)
	target := f.register(t, "manual-qualification@example.test", "")
	unrelated := f.register(t, "unrelated-qualification@example.test", "")
	child := f.register(t, "manual-qualification-child@example.test", target.InviteCode)
	order := f.buy(t, child.Customer.ID, "manual-grant-order", "100", ActivitySelection{})
	earlier := f.consume(t, child.Customer.ID, "40", true)
	var before, after time.Time
	if err := f.db.Raw("SELECT clock_timestamp()").Scan(&before).Error; err != nil {
		t.Fatal(err)
	}
	q, err := f.s.GrantQualification(f.ctx, nil, f.owner, f.operator, target.Customer.ID, "approved promotion partnership")
	if err != nil || q.AcquiredAt == nil || q.AcquisitionSource != "manual" || !q.ConfirmedMoney.IsZero() {
		t.Fatal("unexpected qualification", q, err)
	}
	if err = f.db.Raw("SELECT clock_timestamp()").Scan(&after).Error; err != nil {
		t.Fatal(err)
	}
	if q.AcquiredAt.Before(before) || q.AcquiredAt.After(after) || q.AcquiredPolicyID == nil || *q.AcquiredPolicyID != f.policy.ID {
		t.Fatal("incorrect acquisition time or policy", q, before, after)
	}
	if other, err := f.s.GetQualification(f.ctx, nil, f.operator, unrelated.Customer.ID); err != nil || other.AcquiredAt != nil {
		t.Fatal("qualification affected another customer", other, err)
	}
	// Replaying an already-settled usage event after the grant still uses its
	// original business time for eligibility.
	for _, event := range earlier {
		if err = f.s.AccrueGrantEvent(f.ctx, nil, GrantEventInput{
			EventID: event.ID, OperatorID: f.operator, CustomerID: child.Customer.ID, OrderID: order.ID,
			Kind: event.Kind, PaidMoney: event.PaidMoney, OccurredAt: event.CreatedAt,
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.consume(t, child.Customer.ID, "60")
	entries, err := f.s.CommissionEntries(f.ctx, nil, f.operator, target.Customer.ID)
	if err != nil || len(entries) != 1 || entries[0].AmountMoney.Cmp(d("9")) != 0 || entries[0].CreatedAt.Before(*q.AcquiredAt) {
		t.Fatal("expected only commission for paid usage following the grant", entries, err)
	}
}

func TestPostgresManualQualificationConcurrentRetryKeepsOneAuditAndRiskState(t *testing.T) {
	f := setupOnDB(t, integrationDB(t))
	target := f.register(t, "manual-qualification-review@example.test", "").Customer
	state, err := f.s.SetFunctionState(f.ctx, nil, f.owner, f.operator, target.ID, "terminated", "confirmed violation", true)
	if err != nil {
		t.Fatal(err)
	}
	reviewAt := time.Now().Add(time.Hour)
	if _, err = f.org.SetScopeFreeze(f.ctx, nil, organization.ScopeFreezeInput{
		ActorStaffID: f.owner, OperatorID: f.operator, ScopeKind: "customer", ScopeID: target.ID, Action: "activity",
		Enabled: true, Evidence: "review record", Explanation: "activity under review", ReviewDueAt: &reviewAt,
	}); err != nil {
		t.Fatal(err)
	}
	type result struct {
		qualification Qualification
		err           error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			q, err := f.s.GrantQualification(f.ctx, nil, f.owner, f.operator, target.ID, "  approved relationship  ")
			results <- result{qualification: q, err: err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	q := first.qualification
	if first.err != nil || second.err != nil || q.AcquiredAt == nil || second.qualification.AcquiredAt == nil ||
		q.AcquisitionSource != "manual" || second.qualification.AcquisitionSource != "manual" || !q.AcquiredAt.Equal(*second.qualification.AcquiredAt) {
		t.Fatal("concurrent retries did not return the same acquisition", first, second)
	}
	current, err := f.s.FunctionStateForOperator(f.ctx, nil, f.owner, f.operator, target.ID)
	if err != nil || current.ID != state.ID || current.Status != "terminated" || !current.ReleaseBlocked {
		t.Fatal("grant changed promotion controls", current, err)
	}
	if err = f.org.RequireUnfrozen(f.ctx, nil, f.brand, f.operator, target.ID, string(organization.Activity)); !errors.Is(err, organization.ErrFrozen) {
		t.Fatal("grant changed the activity freeze", err)
	}
	audit, _, err := f.s.ListAuditEvents(f.ctx, nil, f.owner, f.operator, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var grants []AuditEvent
	for _, event := range audit {
		if event.Action == manualQualificationEvent {
			grants = append(grants, event)
		}
	}
	if len(grants) != 1 || grants[0].OperatorID != f.operator || grants[0].SubjectID != target.ID || grants[0].ActorID != f.owner || grants[0].Evidence != "approved relationship" || grants[0].CreatedAt.Before(*q.AcquiredAt) {
		t.Fatal("expected one scoped grant audit with actor, reason and timestamp", grants)
	}
	var data struct {
		AcquiredAt time.Time `json:"acquired_at"`
	}
	if err = json.Unmarshal(grants[0].Data, &data); err != nil || !data.AcquiredAt.Equal(*q.AcquiredAt) {
		t.Fatal("audit does not preserve the effective time", data, err)
	}
	if err = f.db.Exec("UPDATE incentives_qualification_accounts SET acquisition_source='automatic' WHERE operator_id=? AND customer_id=?", f.operator, target.ID).Error; err == nil {
		t.Fatal("acquisition source could be rewritten")
	}
}

func TestPostgresManualQualificationPreservesEarlierAutomaticAcquisition(t *testing.T) {
	f := setup(t)
	if _, err := f.s.SetPolicy(f.ctx, nil, f.owner, f.operator, PolicyInput{ExpectedVersion: 1, ThresholdMoney: d("200"), RewardValiditySeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	customer := f.register(t, "automatic-before-manual@example.test", "").Customer
	f.buy(t, customer.ID, "automatic-before-manual-order", "100", ActivitySelection{})
	f.consume(t, customer.ID, "100")
	policy, err := f.s.SetPolicy(f.ctx, nil, f.owner, f.operator, PolicyInput{ExpectedVersion: 2, ThresholdMoney: d("100"), RewardValiditySeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	q, err := f.s.GrantQualification(f.ctx, nil, f.owner, f.operator, customer.ID, "requested after qualification threshold changed")
	if err != nil || q.AcquiredAt == nil || !q.AcquiredAt.Equal(policy.EffectiveAt) || q.AcquisitionSource != "automatic" || q.ConfirmedMoney.Cmp(d("100")) != 0 {
		t.Fatal("natural qualification was overwritten or delayed", q, err)
	}
	var manualEvents int64
	if err = f.db.Table("incentives_events").Where("operator_id=? AND aggregate_id=? AND kind=?", f.operator, customer.ID, manualQualificationEvent).Count(&manualEvents).Error; err != nil || manualEvents != 0 {
		t.Fatal("existing automatic acquisition recorded as a manual grant", manualEvents, err)
	}
}

func TestPostgresManualQualificationRequiresAuthorizedActiveCustomerOutsideTakeover(t *testing.T) {
	f := setup(t)
	channel, code := f.channel(t)
	local := f.register(t, "local-qualification@example.test", "").Customer
	foreign := channel.register(t, "channel-qualification@example.test", code).Customer
	invite, err := f.org.InviteStaff(f.ctx, nil, f.owner, f.operator, "support-qualification@example.test", "support")
	if err != nil {
		t.Fatal(err)
	}
	support := uuid.NewString()
	if _, err = f.org.AcceptStaffInvitation(f.ctx, nil, invite.Token, organization.VerifiedStaff{ID: support, Email: invite.Email, EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	for _, input := range []struct{ actor, operator, customer string }{
		{support, f.operator, local.ID},
		{f.owner, channel.operator, foreign.ID},
		{f.owner, f.operator, foreign.ID},
	} {
		if _, err = f.s.GrantQualification(f.ctx, nil, input.actor, input.operator, input.customer, "attempt outside authorized scope"); !errors.Is(err, organization.ErrForbidden) {
			t.Fatal("cross-scope grant accepted", input, err)
		}
	}
	if _, err = f.s.GrantQualification(f.ctx, nil, f.owner, f.operator, local.ID, " \n "); !errors.Is(err, ErrInvalidInput) {
		t.Fatal("grant without a reason accepted", err)
	}
	if err = f.db.Table("organization_customers").Where("id=?", local.ID).Update("status", "closing").Error; err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.GrantQualification(f.ctx, nil, f.owner, f.operator, local.ID, "not permitted during account closure"); !errors.Is(err, organization.ErrBusinessClosed) {
		t.Fatal("inactive customer was granted qualification", err)
	}
	if err = f.db.Transaction(func(tx *gorm.DB) error {
		return f.org.LockChannelForTakeover(f.ctx, tx, channel.operator, uuid.NewString())
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.GrantQualification(f.ctx, nil, channel.owner, channel.operator, foreign.ID, "not permitted during takeover"); !errors.Is(err, organization.ErrBusinessClosed) {
		t.Fatal("takeover restrictions were bypassed", err)
	}
	var acquired int64
	if err = f.db.Table("incentives_qualification_accounts").Where("customer_id IN ? AND acquired_at IS NOT NULL", []string{local.ID, foreign.ID}).Count(&acquired).Error; err != nil || acquired != 0 {
		t.Fatal("rejected grant mutated qualification", acquired, err)
	}
}

func TestPostgresQualificationSourceMigrationPreservesAcquisitionHistory(t *testing.T) {
	const migration = "0019_qualification_acquisition_source.sql"
	f := setupOnDB(t, integrationDBBefore(t, migration))
	q := f.register(t, "legacy-qualification@example.test", "").Customer
	p, err := f.s.CurrentPolicy(f.ctx, nil, f.operator)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.db.Exec("INSERT INTO incentives_qualification_accounts(operator_id,customer_id,acquired_at,acquired_policy_id,confirmed_money) VALUES (?,?,?,?,?)", f.operator, q.ID, q.RegisteredAt, p.ID, "80").Error; err != nil {
		t.Fatal(err)
	}
	_, migrations := Migrations()
	body, err := fs.ReadFile(migrations, migration)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.db.Exec(string(body)).Error; err != nil {
		t.Fatal(err)
	}
	current, err := f.s.GetQualification(f.ctx, nil, f.operator, q.ID)
	if err != nil || current.AcquiredAt == nil || !current.AcquiredAt.Equal(q.RegisteredAt) || current.AcquiredPolicyID == nil || *current.AcquiredPolicyID != p.ID || current.AcquisitionSource != "automatic" || current.ConfirmedMoney.Cmp(d("80")) != 0 {
		t.Fatal("migration rewrote existing acquisition", current, err)
	}
}

func TestPostgresCurrentIncentivePoliciesSupportReadOnlyTransactions(t *testing.T) {
	f := setup(t)
	if err := f.db.Transaction(func(tx *gorm.DB) error {
		if _, err := f.s.CurrentPolicy(f.ctx, tx, f.operator); err != nil {
			return err
		}
		_, err := f.s.CurrentWithdrawalPolicy(f.ctx, tx, f.operator)
		return err
	}, &sql.TxOptions{ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
}
