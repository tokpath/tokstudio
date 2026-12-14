package usage

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"gorm.io/gorm"
)

// Exit without running any deferred cleanup, including in the middle of
// posting. The parent observes only what another process can recover from PG.
const usageProcessExit = 39

func TestUsageProcessHelper(t *testing.T) {
	step := os.Getenv("TOKENHUB_USAGE_EXIT")
	if step == "" {
		t.Skip("private subprocess helper")
	}
	db := dbtest.Attach(t, os.Getenv("TOKENHUB_USAGE_SCHEMA"))
	org := organization.New(db)
	cat := catalog.CommerceCatalog{DB: db, PlatformOperatorID: os.Getenv("TOKENHUB_USAGE_PLATFORM"), Operators: cooperation.CatalogDirectory{Organization: org}, EncryptionKey: "integration-only-encryption-key"}
	s := New(db, Dependencies{Ledger: ledger.New(db), Organization: org, Catalog: cat, EncryptionKey: cat.EncryptionKey, UsageTimeout: time.Minute})
	var key Key
	if err := db.Take(&key).Error; err != nil {
		t.Fatal(err)
	}
	input := request(t, false)
	if step == "admitted" {
		if _, created, err := s.Admit(t.Context(), key, step, input); err != nil || !created {
			t.Fatal(created, err)
		}
		os.Exit(usageProcessExit)
	}
	s.Runtime = testRuntimeFunc(func(_ context.Context, _ modelruntime.Attempt, _ modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		return modelruntime.Result{State: "completed", Usage: measured("12", "5")}, nil
	})
	if err := db.Callback().Update().Before("gorm:update").Register("test:process_loss", func(tx *gorm.DB) {
		if step == "received" && tx.Statement.Table == "usage_attempts" {
			os.Exit(usageProcessExit)
		}
		if r, ok := tx.Statement.Dest.(*Request); ok && step == "posting" && terminal(r.Status) {
			os.Exit(usageProcessExit)
		}
	}); err != nil {
		t.Fatal(err)
	}
	out, err := s.Execute(t.Context(), key, step, input, nil)
	if step != "posted" || err != nil || out.Request.Status != "completed" {
		t.Fatal(step, out.Request.Status, err)
	}
	os.Exit(usageProcessExit)
}

func TestPostgresSettlementAfterProcessExit(t *testing.T) {
	f := setup(t, "10", nil)
	var schema string
	if err := f.db.Raw("SELECT current_schema()").Row().Scan(&schema); err != nil {
		t.Fatal(err)
	}
	f.s.Runtime = testRuntimeFunc(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
		t.Fatal("replayed a lost request upstream")
		return modelruntime.Result{}, nil
	})
	for _, tc := range []struct {
		step, before, want, spent string
		hasEvidence               bool
	}{
		{"admitted", "accepted", "0", "0", false},
		{"received", "executing", "0", "0", false},
		{"posting", "executing", "0.017", "0.017", true},
		{"posted", "completed", "0.017", "0.034", true},
	} {
		t.Run(tc.step, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(f.ctx, 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUsageProcessHelper$")
			cmd.Env = append(os.Environ(), "TOKENHUB_USAGE_EXIT="+tc.step, "TOKENHUB_USAGE_SCHEMA="+schema, "TOKENHUB_USAGE_PLATFORM="+f.operator)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != usageProcessExit {
				t.Fatalf("%v %s", err, output)
			}
			var req Request
			if err = f.db.First(&req, requestByBusinessKey, f.key.Key.ID, SourceAPI, tc.step).Error; err != nil || req.Status != tc.before || (req.SettlementAttemptID != nil) != tc.hasEvidence {
				t.Fatal(req.Status, req.SettlementAttemptID != nil, err)
			}
			if !terminal(req.Status) {
				// Advance only the discovery clock, preserving the original identity,
				// settlement evidence, wallet postings, budget and route lease.
				col := "usage_deadline"
				if tc.hasEvidence {
					col = "settlement_recover_at"
				}
				if err = f.db.Model(&Request{}).Where("id=? AND accepted_at=?", req.ID, req.AcceptedAt).UpdateColumn(col, gorm.Expr("statement_timestamp()")).Error; err != nil {
					t.Fatal(err)
				}
			}
			due, err := f.s.PendingRequestsPage(ctx, "", 10)
			if err != nil || (!terminal(req.Status) && (len(due) != 1 || due[0].ID != req.ID)) || terminal(req.Status) && len(due) > 0 {
				t.Fatal(req.Status, len(due), err)
			}
			for range 2 {
				var done Request
				if tc.hasEvidence {
					done, err = f.s.ReconcileSettlement(ctx, req.ID)
				} else {
					done, err = f.s.ResolveTimeout(ctx, req.ID)
				}
				if err != nil || !terminal(done.Status) || done.ChargedATG.String() != tc.want {
					t.Fatal(done.Status, done.ChargedATG, err)
				}
				if repeat, _ := f.s.Execute(ctx, f.key.Key, tc.step, request(t, false), nil); !repeat.Replay || repeat.Request.ID != req.ID {
					t.Fatal("new request on replay")
				}
			}
			budget, err := f.s.KeyBudget(ctx, nil, f.key.Key, time.Time{})
			if err != nil || !budget.HeldATG.IsZero() || budget.SpentATG.String() != tc.spent {
				t.Fatal(err, budget)
			}
			bal, err := f.l.AccountInTransaction(ctx, nil, f.ordinaryAccount(t).ID)
			if err != nil || !bal.Held.IsZero() || bal.Balance.Add(budget.SpentATG).String() != "10" {
				t.Fatal(err, bal)
			}
			if err = f.l.Reconcile(ctx, nil, bal.ID); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s before recovery, charged %s, cumulative %s, held 0, no new supplier call", req.Status, tc.want, tc.spent)
		})
	}
}
