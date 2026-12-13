package incentives

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func TestPostgresManualQualificationStartsAtGrantForTargetCustomer(t *testing.T) {
	f := setup(t)
	target := f.register(t, "manual-qualification@example.test", "")
	unrelated := f.register(t, "unrelated-qualification@example.test", "")
	var before, after time.Time
	if err := f.db.Raw("SELECT clock_timestamp()").Scan(&before).Error; err != nil {
		t.Fatal(err)
	}
	q, err := f.s.GrantQualification(f.ctx, nil, f.owner, f.operator, target.Customer.ID, "approved promotion partnership")
	if err != nil || q.AcquiredAt == nil || q.AcquisitionSource != "manual" || !q.PaidATG.IsZero() {
		t.Fatal("unexpected qualification", q, err)
	}
	if err = f.db.Raw("SELECT clock_timestamp()").Scan(&after).Error; err != nil {
		t.Fatal(err)
	}
	if q.AcquiredAt.Before(before) || q.AcquiredAt.After(after) || q.AcquiredPolicyID == nil || *q.AcquiredPolicyID != f.policy.ID {
		t.Fatal("incorrect acquisition time or policy", q, before, after)
	}
	if other, _, err := f.s.PromotionStatus(f.ctx, nil, f.operator, unrelated.Customer.ID, time.Now()); err != nil || other.AcquiredAt != nil {
		t.Fatal("qualification affected another customer", other, err)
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
	if _, err := f.s.SetPolicy(f.ctx, nil, f.owner, f.operator, PolicyInput{ExpectedVersion: 1, ThresholdATG: d("200")}); err != nil {
		t.Fatal(err)
	}
	customer := f.register(t, "automatic-before-manual@example.test", "").Customer
	f.purchase(t, customer.ID, "100")
	policy, err := f.s.SetPolicy(f.ctx, nil, f.owner, f.operator, PolicyInput{ExpectedVersion: 2, ThresholdATG: d("100")})
	if err != nil {
		t.Fatal(err)
	}
	q, err := f.s.GrantQualification(f.ctx, nil, f.owner, f.operator, customer.ID, "requested after qualification threshold changed")
	if err != nil || q.AcquiredAt == nil || !q.AcquiredAt.Equal(policy.EffectiveAt) || q.AcquisitionSource != "automatic" || q.PaidATG.Cmp(d("100")) != 0 {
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
	applyFixtureMigrations(t, f.db, migrations, migration, "")
	current, _, err := f.s.PromotionStatus(f.ctx, nil, f.operator, q.ID, time.Now())
	if err != nil || current.AcquiredAt == nil || !current.AcquiredAt.Equal(q.RegisteredAt) || current.AcquiredPolicyID == nil || *current.AcquiredPolicyID != p.ID || current.AcquisitionSource != "automatic" || current.PaidATG.Cmp(d("64")) != 0 {
		t.Fatal("migration rewrote existing acquisition", current, err)
	}
}

func TestPostgresCurrentIncentivePoliciesSupportReadOnlyTransactions(t *testing.T) {
	f := setup(t)
	if err := f.db.Transaction(func(tx *gorm.DB) error {
		if _, err := f.s.CurrentPolicy(f.ctx, tx, f.operator); err != nil {
			return err
		}
		_, _, err := f.s.PromotionStatus(f.ctx, tx, f.operator, uuid.NewString(), time.Now())
		return err
	}, &sql.TxOptions{ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
}

func (f fixture) channel(t *testing.T) (fixture, string) {
	t.Helper()
	c, e := f.org.CreateOperator(f.ctx, nil, organization.CreateOperatorInput{ActorStaffID: f.owner, ParentOperatorID: f.operator, Kind: organization.Channel, Name: "Channel"})
	if e != nil {
		t.Fatal(e)
	}
	owner := uuid.NewString()
	invite, e := f.org.InviteStaff(f.ctx, nil, f.owner, c.Operator.ID, "channel-owner@example.test", "owner")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.org.AcceptStaffInvitation(f.ctx, nil, invite.Token, organization.VerifiedStaff{ID: owner, Email: invite.Email, EmailVerified: true}); e != nil {
		t.Fatal(e)
	}
	for _, feature := range []organization.BusinessFeature{organization.Registration, organization.NewPurchase, organization.Activity} {
		st, e := f.org.GetBusinessStatus(f.ctx, nil, c.Operator.ID)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.org.SetBusinessStatus(f.ctx, nil, organization.SetBusinessStatusInput{ActorStaffID: owner, OperatorID: c.Operator.ID, Feature: feature, Enabled: true, ExpectedVersion: st.Version, EvidenceReference: "test readiness"}, ready{}); e != nil {
			t.Fatal(e)
		}
	}
	p, e := f.s.SetPolicy(f.ctx, nil, owner, c.Operator.ID, PolicyInput{ThresholdATG: d("60"), DirectRate: d("0.15"), IndirectRate: d("0.05")})
	if e != nil {
		t.Fatal(e)
	}
	f.operator = c.Operator.ID
	f.owner = owner

	f.policy = p
	return f, c.InviteCode
}
