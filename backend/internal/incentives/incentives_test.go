package incentives

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/paymentmethods"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func d(value string) ledger.Decimal { return ledger.MustDecimal(value) }
func integrationDB(t *testing.T) *gorm.DB {
	return integrationDBBefore(t, "")
}

func integrationDBBefore(t *testing.T, before string) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("TOKENHUB_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TOKENHUB_TEST_DATABASE_URL not set; real PostgreSQL integration was not run")
	}
	base, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	baseSQL, err := base.DB()
	if err != nil {
		t.Fatal(err)
	}
	schema := "incentives_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err = base.Exec(`CREATE SCHEMA "` + schema + `"`).Error; err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := gorm.Open(postgres.Open(u.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(16)
	t.Cleanup(func() {
		_ = sqlDB.Close()
		if err := base.Exec(`DROP SCHEMA "` + schema + `" CASCADE`).Error; err != nil {
			t.Error(err)
		}
		_ = baseSQL.Close()
	})
	_, o := organization.Migrations()
	_, l := ledger.Migrations()
	_, c := commerce.Migrations()
	_, methods := paymentmethods.Migrations()
	_, p := payments.Migrations()
	_, i := Migrations()
	for _, migrations := range []fs.FS{o, l, c, methods, p} {
		applyFixtureMigrations(t, db, migrations, "", "")
	}
	applyFixtureMigrations(t, db, i, "", before)
	return db
}

// Apply the selected migration range in filename order. The start is inclusive
// and the end is exclusive, with empty bounds selecting all remaining files.
func applyFixtureMigrations(t *testing.T, db *gorm.DB, migrations fs.FS, from, before string) {
	t.Helper()
	entries, err := fs.ReadDir(migrations, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") || name < from || (before != "" && name >= before) {
			continue
		}
		body, err := fs.ReadFile(migrations, name)
		if err != nil {
			t.Fatal(err)
		}
		if err = db.Transaction(func(tx *gorm.DB) error { return tx.Exec(string(body)).Error }); err != nil {
			t.Fatalf("migration %s: %v", name, err)
		}
	}
}

// These adapters isolate incentive contracts; production coverage is supplied
// by cooperation. Ledger grants/payments and all incentive state below are real.
type coverageDouble struct{ rewardFailure atomic.Bool }

func (*coverageDouble) ReserveRegistration(_ context.Context, _ *gorm.DB, p RegistrationPromise) (Commitment, error) {
	return Commitment{Reference: p.IntentID, Version: 1}, nil
}
func (c *coverageDouble) FulfillRegistration(context.Context, *gorm.DB, RegistrationPromise, ledger.Decimal) error {
	if c.rewardFailure.Load() {
		return errors.New("test injected reward delivery outage")
	}
	return nil
}
func (*coverageDouble) ReleaseRegistration(context.Context, *gorm.DB, RegistrationPromise) error {
	return nil
}

type ready struct{}

func (ready) Check(context.Context, *gorm.DB, organization.Operator, organization.BusinessFeature) ([]organization.Requirement, error) {
	return []organization.Requirement{{Code: "test_fixture_dependencies", Ready: true}}, nil
}

type fixture struct {
	ctx                    context.Context
	db                     *gorm.DB
	s                      *Service
	org                    *organization.Service
	ledger                 *ledger.Service
	coverage               *coverageDouble
	operator, brand, owner string
	policy                 Policy
}

func setup(t *testing.T) fixture {
	f := setupOnDB(t, integrationDB(t))
	policy, err := f.s.SetPolicy(f.ctx, nil, f.owner, f.operator, PolicyInput{ThresholdATG: d("60"), DirectRate: d("0.15"), IndirectRate: d("0.05"), KOLCrossActivityLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.policy = policy
	return f
}

func setupOnDB(t *testing.T, db *gorm.DB) fixture {
	t.Helper()
	if err := db.Exec("UPDATE ledger_monetary_settings SET atg_per_unit=0.8,effective_at=clock_timestamp()-interval '1 minute' WHERE id='platform'").Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	org := organization.New(db)
	owner := uuid.NewString()
	platform, err := org.BootstrapPlatform(ctx, nil, organization.BootstrapInput{BrandName: "Brand", OperatorName: "Platform", OwnerStaffID: owner})
	if err != nil {
		t.Fatal(err)
	}
	for _, feature := range []organization.BusinessFeature{organization.Registration, organization.NewPurchase, organization.Activity} {
		status, err := org.GetBusinessStatus(ctx, nil, platform.Operator.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = org.SetBusinessStatus(ctx, nil, organization.SetBusinessStatusInput{ActorStaffID: owner, OperatorID: platform.Operator.ID, Feature: feature, Enabled: true, ExpectedVersion: status.Version, EvidenceReference: "test fixture opening"}, ready{}); err != nil {
			t.Fatal(err)
		}
	}
	s := New(db)
	cap := &coverageDouble{}
	return fixture{ctx: ctx, db: db, s: s, org: org, ledger: ledger.New(db), coverage: cap, operator: platform.Operator.ID, brand: platform.Brand.ID, owner: owner}
}
func (f fixture) register(t *testing.T, email, code string) organization.RegistrationResult {
	t.Helper()
	v, err := f.org.BeginRegistration(f.ctx, nil, organization.RegistrationIntentRequest{BrandID: f.brand, Email: email, InviteCode: code, Password: "test-only-strong-password"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.org.VerifyEmail(f.ctx, nil, v.Intent.ID, v.VerificationToken); err != nil {
		t.Fatal(err)
	}
	r, err := f.org.CompleteRegistration(f.ctx, nil, organization.CompleteRegistrationInput{IntentID: v.Intent.ID, VerificationToken: v.VerificationToken})
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func (f fixture) purchase(t *testing.T, customer, paid string) {
	t.Helper()
	if err := f.db.Transaction(func(tx *gorm.DB) error {
		at, err := f.s.BusinessInstant(f.ctx, tx)
		if err != nil {
			return err
		}
		return f.s.RecordPurchase(f.ctx, tx, f.operator, customer, d(paid), at.At)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestZeroThresholdAndPaidPurchases(t *testing.T) {
	f := setup(t)
	id := f.register(t, "buy@example.test", "").Customer.ID
	_, err := f.s.SetPolicy(f.ctx, nil, f.owner, f.operator, PolicyInput{ExpectedVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	f.purchase(t, id, "70")
	if q, _, err := f.s.PromotionStatus(f.ctx, nil, f.operator, id, time.Now()); err != nil || q.AcquiredAt != nil || q.PaidATG.String() != "70" {
		t.Fatal(q, err)
	}
	if _, err = f.s.SetPolicy(f.ctx, nil, f.owner, f.operator, PolicyInput{ExpectedVersion: 2, ThresholdATG: d("80")}); err != nil {
		t.Fatal(err)
	}
	f.purchase(t, id, "10")
	if q, _, err := f.s.PromotionStatus(f.ctx, nil, f.operator, id, time.Now()); err != nil || q.AcquiredAt == nil || q.PaidATG.String() != "80" {
		t.Fatal(q, err)
	}
}
