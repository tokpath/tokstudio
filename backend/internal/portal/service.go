// Package portal owns HTTP presentation, browser sessions and application
// orchestration. Domain records are accessed only through domain services.
package portal

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/branding"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/outbox"
	"github.com/tokpath/tokstudio/backend/internal/paymentmethods"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
	"github.com/tokpath/tokstudio/backend/internal/platform/observability"
	"github.com/tokpath/tokstudio/backend/internal/remediation"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

//go:embed migrate/*.sql transition/*.sql
var migrations embed.FS

func Migrations() (string, fs.FS) { f, _ := fs.Sub(migrations, "migrate"); return "portal", f }
func AllMigrations() []db.ModuleMigrations {
	out := []db.ModuleMigrations{}
	add := func(name string, f fs.FS) { out = append(out, db.ModuleMigrations{Module: name, FS: f}) }
	add(organization.Migrations())
	add(ledger.Migrations())
	add(branding.Migrations())
	add(jobs.Migrations())
	add(outbox.Migrations())
	add(mail.Migrations())
	add(catalog.CommerceMigrations())
	add(modelpricing.Migrations())
	add(cooperation.Migrations())
	add(commerce.Migrations())
	add(paymentmethods.Migrations())
	add(incentives.Migrations())
	add(payments.Migrations())
	add(usage.Migrations())
	add(operations.Migrations())
	add(remediation.Migrations())
	add(Migrations())
	add(atg.Migrations())
	// Cross-module retirement is intentionally last. Previously applied
	// migrations remain verifiable for both fresh and upgraded installations.
	next, _ := fs.Sub(migrations, "transition")
	add("transition", next)
	return out
}

type Installation struct {
	ID, BrandID, OperatorID, OwnerStaffID string
	CreatedAt                             time.Time
}

func (Installation) TableName() string { return "portal_installation" }

type Staff struct {
	DisplayLocale                                string `json:"-" gorm:"->"`
	ID, Email, DisplayName, PasswordHash, Status string
	Version                                      int64
	EmailVerified                                bool
	MustChangePassword                           bool
	CreatedAt                                    time.Time
}

func (Staff) TableName() string { return "portal_staff" }

type Application struct {
	workerHeartbeat atomic.Int64

	modelDiagnosticOnce sync.Once
	modelDiagnostics    *modelDiagnosticQueue

	ModelPricing    *modelpricing.Service
	DomainVerifier  branding.DomainVerifier
	Metrics         *observability.Metrics
	Redis           *redis.Client
	ObjectStore     *objectstore.Store
	Config          Config
	DB              *gorm.DB
	Organization    *organization.Service
	Branding        *branding.Service
	Ledger          *ledger.Service
	ATG             *atg.Service
	Incentives      *incentives.Service
	Catalog         catalog.CommerceCatalog
	CatalogChanges  *catalog.ChangeController
	Payments        *payments.Service
	Usage           *usage.Service
	Jobs            *jobs.Service
	Mail            *mail.Service
	Runtime         *modelruntime.Bifrost
	Remediation     *remediation.Service
	Installation    Installation
	Retail          RetailSite
	Operations      *operations.Service
	GoogleExchanger GoogleExchanger
}

func New(ctx context.Context, c Config, gdb *gorm.DB) (*Application, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if err := db.Readiness(ctx, gdb, AllMigrations()); err != nil {
		return nil, err
	}
	if err := db.EnsureMonthlyPartitions(ctx, gdb); err != nil {
		return nil, err
	}
	return newApplication(ctx, c, gdb)
}

// newApplication binds services to an already validated connection.
func newApplication(ctx context.Context, c Config, gdb *gorm.DB) (*Application, error) {
	a := &Application{Config: c, DB: gdb, Metrics: observability.New()}
	if e := gdb.WithContext(ctx).First(&a.Installation, "id='platform'").Error; e != nil {
		return nil, errors.New("new system is not bootstrapped: run cmd/migrate with bootstrap credentials")
	}
	if err := gdb.WithContext(ctx).Table("atg_cutover").Where("id=?", "retail").Find(&a.Retail).Error; err != nil {
		return nil, err
	}
	if c.RedisURL != "" {
		options, e := redis.ParseURL(c.RedisURL)
		if e != nil {
			return nil, e
		}
		a.Redis = redis.NewClient(options)
	}
	if c.S3Bucket != "" {
		store, e := NewObjectStore(ctx, c)
		if e != nil {
			return nil, e
		}
		a.ObjectStore = store
	}
	a.Organization = organization.New(gdb)
	if err := a.Organization.AdoptOfficialGoogleEnv(ctx, a.storefrontBrand(), c.AppKey, c.GoogleClientID, c.GoogleClientSecret, c.GoogleRedirect); err != nil {
		return nil, err
	}
	a.Ledger = ledger.New(gdb)
	a.Branding = branding.NewWithDirectory(gdb, a.Organization)
	a.Branding.SetAssetStore(a.ObjectStore)
	a.DomainVerifier = branding.DNSAndTLSVerifier{}
	if c.CloudflareToken != "" || c.CloudflareZone != "" {
		verifier, e := branding.NewCloudflareVerifier(branding.CloudflareSettings{APIToken: c.CloudflareToken, ZoneID: c.CloudflareZone, CNAME: c.CloudflareCNAME}, nil)
		if e != nil {
			return nil, e
		}
		a.DomainVerifier = verifier
	}
	a.DomainVerifier = branding.RouteVerifier{Provider: a.DomainVerifier, Key: c.AppKey}
	a.ModelPricing = &modelpricing.Service{DB: gdb, AllowTestLoopback: c.TestLoopback}
	a.Catalog = catalog.CommerceCatalog{
		DB: gdb, Operators: cooperation.CatalogDirectory{Organization: a.Organization},
		PlatformOperatorID: a.Installation.OperatorID, EncryptionKey: c.AppKey,
	}
	a.Incentives = incentives.New(gdb)

	a.Jobs = jobs.New(gdb)
	a.Mail = mail.NewService(gdb, c.AppKey, mail.SMTPOptions{Host: c.SMTPHost, Port: c.SMTPPort, Username: c.SMTPUsername, Password: c.SMTPPassword, From: c.SMTPFrom, Security: c.SMTPSecurity, Production: c.IsProduction()}, a.Installation.BrandID)
	a.Payments = &payments.Service{DB: gdb, FXTransport: payments.NewTransport(c.TestLoopback)}
	a.ATG = &atg.Service{DB: gdb, Ledger: a.Ledger, Organization: a.Organization, Incentives: a.Incentives, Rates: a.Payments, Secret: c.AppKey}
	a.ATG.InstallKVoucher(&payments.KVoucher{HTTP: payments.NewTransport(false), Sandbox: !c.IsProduction() || c.OfficialHost == "test.tokpath.com"})
	a.Incentives.SetRegistrationCoverage(a.ATG)
	runtime, err := modelruntime.NewBifrost(ctx, modelruntime.BifrostConfig{AllowTestLoopback: c.TestLoopback, Providers: []string{"openai", "anthropic", "gemini", "openrouter", "elevenlabs"}, Credentials: a.Catalog, EndpointGuard: a.guardEndpoint, ResourceGuard: a.guardResource})
	if err != nil {
		return nil, err
	}
	a.Runtime = runtime
	a.Usage = usage.New(gdb, usage.Dependencies{Ledger: a.Ledger, Organization: a.Organization, Catalog: a.Catalog, Runtime: runtime, EncryptionKey: c.AppKey, ResultStore: a.ObjectStore, ResponseReplayCache: a.Redis, AdmissionLimiter: usage.RedisLimiter{Client: a.Redis}})
	a.Catalog.SupplierDeletionPendingRequests = a.Usage.SupplierDeletionPendingRequests
	a.Operations = &operations.Service{DB: gdb, EncryptionKey: c.AppKey, Authorize: a.Organization, Recipients: recipientDirectory{a}, Source: operations.DomainSource{Ledger: a.Ledger, Usage: a.Usage}, Results: a.Usage, InvoiceStore: a.ObjectStore, ExportStore: a.ObjectStore}
	a.Operations.VerifyExportTool = a.verifyExportTool
	a.ATG.USDTAlert = a.usdtAlert
	a.Operations.Restrictions = a.Organization
	a.Remediation = remediation.New(gdb, remediation.Dependencies{Organization: a.Organization, Ledger: a.Ledger, Incentives: a.Incentives})
	a.Organization.SetOperatorExitChecker(a.Remediation)
	a.Operations.Invoices = operations.ATGInvoiceSource{}
	a.Operations.ProcurementInvoices = operations.ATGInvoiceSource{}
	a.CatalogChanges = &catalog.ChangeController{Catalog: a.Catalog, Audience: a.Organization, Notices: a.Operations, ValidateChange: a.validateCatalogChange}
	return a, nil
}
func (a *Application) Close() {
	if a.modelDiagnostics != nil {
		ctx, cancel := context.WithTimeout(context.Background(), modelDiagnosticWriteLimit)
		a.modelDiagnostics.close(ctx)
		cancel()
	}
	if a.Redis != nil {
		_ = a.Redis.Close()
	}
	if a.Runtime != nil {
		a.Runtime.Close()
	}
}

// Upgrade commits schema changes, the initial operator and the one-time
// inventory transfer together. A rejected cutover must leave a usable previous
// schema, including credentials and the scheduling triggers it needs.
func Upgrade(ctx context.Context, c Config, gdb *gorm.DB) (Installation, error) {
	var installed Installation
	err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var before string
		if err := db.ApplyWithPreflight(tx, AllMigrations(), func(locked *gorm.DB) error {
			return readLegacyPriceFingerprint(locked, &before)
		}); err != nil {
			return err
		}
		var err error
		installed, err = Bootstrap(ctx, c, tx)
		if err != nil {
			return err
		}
		if err := InstallRetail(ctx, tx, installed); err != nil {
			return err
		}
		if before != "" {
			var after string
			if err := tx.Raw(cutoverPriceFingerprint).Row().Scan(&after); err != nil {
				return err
			}
			if before != after {
				return errors.New("ATG cutover changed the platform price scope, model billing, pool prices or official rates")
			}
		}
		return nil
	})
	return installed, err
}
func Bootstrap(ctx context.Context, c Config, gdb *gorm.DB) (Installation, error) {
	var installed Installation
	err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended('portal.bootstrap',0))").Error; e != nil {
			return e
		}
		e := tx.First(&installed, "id='platform'").Error
		if e == nil {
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		email := strings.ToLower(strings.TrimSpace(c.BootstrapEmail))
		if !mail.ValidAddress(email) {
			return errors.New("initial TOKENHUB_BOOTSTRAP_STAFF_EMAIL is required")
		}
		hash, e := organization.HashPassword(c.BootstrapPassword)
		if e != nil {
			return e
		}
		if c.BrandName == "" || c.OperatorName == "" || c.LegalName == "" {
			return errors.New("initial brand, operator and legal names must be explicitly configured")
		}
		staff := Staff{ID: uuid.NewString(), Email: email, DisplayName: c.BootstrapName, PasswordHash: hash, Status: "active", Version: 1, EmailVerified: true, CreatedAt: time.Now().UTC()}
		if staff.DisplayName == "" {
			staff.DisplayName = email
		}
		if e = tx.Create(&staff).Error; e != nil {
			return e
		}
		created, e := organization.New(gdb).BootstrapPlatform(ctx, tx, organization.BootstrapInput{BrandName: c.BrandName, OperatorName: c.OperatorName, LegalName: c.LegalName, OwnerStaffID: staff.ID})
		if e != nil {
			return e
		}
		installed = Installation{ID: "platform", BrandID: created.Brand.ID, OperatorID: created.Operator.ID, OwnerStaffID: staff.ID, CreatedAt: time.Now().UTC()}
		return tx.Create(&installed).Error
	})
	return installed, err
}
