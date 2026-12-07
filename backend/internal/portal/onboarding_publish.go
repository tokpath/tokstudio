package portal

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

func (a *Application) publishOnboarding(ctx context.Context, operator organization.Operator, actor string, in onboardingPublishInput) (onboardingPublishResult, error) {
	out := onboardingPublishResult{PreviewID: in.PreviewID, Rows: []onboardingPublishRow{}}
	previewID, err := uuid.Parse(in.PreviewID)
	if err != nil || previewID.String() != in.PreviewID || len(in.ModelIDs) > maxOnboardingRows {
		return out, catalog.ErrInvalidInput
	}
	requested := make(map[string]bool, len(in.ModelIDs))
	for _, id := range in.ModelIDs {
		if !validOnboardingID(id) || requested[id] {
			return out, catalog.ErrInvalidInput
		}
		requested[id] = true
	}

	var snapshot onboardingPreviewSnapshot
	found, err := a.readTemporary(ctx, onboardingPreviewKey(a, operator.ID, actor, in.PreviewID), &snapshot)
	if err != nil || !found || !time.Now().Before(snapshot.Result.ExpiresAt) {
		prior, readErr := a.onboardingReceipts(ctx, operator.ID, actor, in.PreviewID, in.ModelIDs)
		if readErr != nil {
			return out, readErr
		}
		if len(prior) > 0 && (len(requested) == 0 || len(prior) == len(requested)) {
			out.Rows = prior
			return out, nil
		}
		if err != nil {
			return out, err
		}
		return out, errOnboardingExpired
	}
	if snapshot.ActorID != actor || snapshot.OperatorID != operator.ID || snapshot.Result.ID != in.PreviewID || snapshot.Result.Audit {
		return out, catalog.ErrCatalogForbidden
	}
	remaining := len(requested)
	for _, row := range snapshot.Result.Rows {
		if requested[row.ModelID] {
			remaining--
		}
	}
	if remaining != 0 {
		return out, catalog.ErrInvalidInput
	}

	for position, row := range snapshot.Result.Rows {
		if len(requested) > 0 && !requested[row.ModelID] {
			continue
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		plan, ready := snapshot.Plans[row.ModelID]
		if !ready || row.Status != "ready" {
			status := "unchanged"
			if row.Status != "existing" {
				status = "skipped"
			}
			result := reviewOnboardingOutcome(row, status)
			out.Rows = append(out.Rows, result)
			continue
		}
		out.Rows = append(out.Rows, a.publishOnboardingRow(ctx, operator.ID, actor, snapshot, row, plan, position))
	}
	return out, nil
}

func reviewOnboardingOutcome(review onboardingRowReview, status string) onboardingPublishRow {
	return onboardingPublishRow{
		ModelID: review.ModelID, PublicModelID: review.PublicModelID, Status: status,
		Issues: review.Issues, IssueDetails: review.IssueDetails, Targets: slices.Clone(review.Targets), EffectiveAt: review.EffectiveAt,
	}
}

func (a *Application) onboardingReceipts(ctx context.Context, operator, actor, preview string, ids []string) ([]onboardingPublishRow, error) {
	var receipts []onboardingPublication
	query := a.DB.WithContext(ctx).Select("result").Where("preview_id=? AND operator_id=? AND actor_id=?", preview, operator, actor)
	if len(ids) > 0 {
		query = query.Where("model_id IN ?", ids)
	}
	if err := query.Order("position").Find(&receipts).Error; err != nil {
		return nil, err
	}
	out := make([]onboardingPublishRow, len(receipts))
	for i, receipt := range receipts {
		if err := json.Unmarshal(receipt.Result, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (a *Application) publishOnboardingRow(ctx context.Context, operator, actor string, snapshot onboardingPreviewSnapshot, review onboardingRowReview, plan onboardingRowPlan, position int) onboardingPublishRow {
	out := reviewOnboardingOutcome(review, "published")
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scope := snapshot.Result.ID + ":" + review.ModelID
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "model-onboarding:"+scope).Error; err != nil {
			return err
		}
		var prior onboardingPublication
		err := tx.Select("result").Where("preview_id=? AND model_id=? AND operator_id=? AND actor_id=?", snapshot.Result.ID, review.ModelID, operator, actor).Take(&prior).Error
		if err == nil {
			return json.Unmarshal(prior.Result, &out)
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		cat := a.Catalog.WithDB(tx)
		cat.Operators = cooperation.CatalogDirectory{Organization: a.Organization, Tx: tx}
		if _, err := cat.LockRevisionForWrite(ctx); err != nil {
			return err
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		if !now.Before(snapshot.Result.ExpiresAt) {
			return errOnboardingExpired
		}
		effective := now
		scheduled := review.EffectiveAt != nil && (len(plan.Prices) > 0 || plan.Listing != nil || len(plan.Authorizations) > 0)
		if scheduled {
			effective = *review.EffectiveAt
			if !effective.After(now) {
				return catalog.ErrEffectiveTimeRequired
			}
		}
		if err := a.validateOnboardingRow(ctx, cat, snapshot, review, plan); err != nil {
			return err
		}
		evidence := "onboarding:" + scope
		out, err = a.applyOnboardingRow(ctx, cat, operator, snapshot.Result.ConnectionID, evidence, review, plan, effective, scheduled)
		if err != nil {
			return err
		}
		result, err := json.Marshal(out)
		if err != nil {
			return err
		}
		proof, err := json.Marshal(struct {
			ConnectionID      string                     `json:"connection_id"`
			ConnectionVersion uint64                     `json:"connection_version"`
			CredentialVersion uint64                     `json:"credential_version"`
			ReviewedAt        time.Time                  `json:"reviewed_at"`
			FXQuote           *payments.ReferenceFXQuote `json:"fx_quote"`
			Monetary          *ledger.MonetarySnapshot   `json:"monetary"`
			Review            onboardingRowReview        `json:"review"`
			Plan              onboardingRowPlan          `json:"plan"`
		}{snapshot.Result.ConnectionID, snapshot.ConnectionVersion, snapshot.CredentialVersion, snapshot.Result.ReviewedAt,
			snapshot.Result.FXQuote, snapshot.Result.Monetary, review, plan})
		if err != nil {
			return err
		}
		return tx.Create(&onboardingPublication{PreviewID: snapshot.Result.ID, ModelID: review.ModelID, OperatorID: operator, ActorID: actor, Position: position, Result: result, Snapshot: proof}).Error
	})
	if err == nil {
		return out
	}
	out = reviewOnboardingOutcome(review, "failed")
	switch {
	case errors.Is(err, errOnboardingExpired):
		out.Status = "conflict"
		out.setIssue("本次预览已过期，请重新生成预览。")
	case errors.Is(err, catalog.ErrEffectiveTimeRequired):
		out.Status = "conflict"
		out.setIssue("生效时间已过，请重新选择时间并生成预览。")
	case errors.Is(err, catalog.ErrCatalogVersion), errors.Is(err, catalog.ErrCatalogForbidden), errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, organization.ErrNotFound):
		out.Status = "conflict"
		out.setIssue("预览后模型、连接、价格或授权已变化，请重新生成预览。")
	case errors.Is(err, catalog.ErrPublicRoute), errors.Is(err, catalog.ErrPublicModelDisabled), errors.Is(err, catalog.ErrChangeNotice), errors.Is(err, catalog.ErrModelPricingPending), errors.Is(err, catalog.ErrInvalidInput), errors.Is(err, catalog.ErrPriceUnavailable), errors.Is(err, catalog.ErrUnboundedCoverage):
		out.setIssue("发布校验失败，请核对同一模型的路线、计量、价本及授权计划。")
	default:
		out.setIssue("未能保存此模型。可以重试本次发布。")
	}
	return out
}

func (a *Application) validateOnboardingRow(ctx context.Context, cat catalog.CommerceCatalog, snapshot onboardingPreviewSnapshot, review onboardingRowReview, plan onboardingRowPlan) error {
	operator := snapshot.OperatorID
	conn, err := cat.LockSupplierConnection(ctx, operator, snapshot.Result.ConnectionID)
	if err != nil {
		return err
	}
	if !conn.Enabled || conn.Version != snapshot.ConnectionVersion || conn.CredentialVersion != snapshot.CredentialVersion {
		return catalog.ErrCatalogVersion
	}
	models, err := cat.SupplierConnectionModels(ctx, operator, conn.ID)
	if err != nil {
		return err
	}
	item := selectOnboardingModel(models, plan.ConnectionModelID)
	if item == nil || item.ID != plan.ConnectionModelID || item.Version != plan.ConnectionModelVersion ||
		item.Model != review.UpstreamModelID || item.SourceModel != review.SourceModelID {
		return catalog.ErrCatalogVersion
	}
	suppliers, routes, err := cat.ConnectionModelBindings(ctx, operator, conn.CredentialID, item.Model)
	if err != nil {
		return err
	}
	buyers := make([]string, len(review.Targets))
	for i, target := range review.Targets {
		buyers[i] = target.OperatorID
	}
	state, err := a.onboardingCatalogState(ctx, cat, operator, review.PublicModelID, buyers, snapshot.Result.ReviewedAt, suppliers, routes)
	if err != nil {
		return err
	}
	if a.temporaryFingerprint("onboarding-catalog", state) != plan.CatalogFingerprint {
		return catalog.ErrCatalogVersion
	}
	if snapshot.Result.Monetary != nil {
		current, err := ledger.RequireMonetary(ctx, cat.DB)
		if err != nil {
			return err
		}
		if current.Version != snapshot.Result.Monetary.Version {
			return catalog.ErrCatalogVersion
		}
	}
	return nil
}

func (a *Application) applyOnboardingRow(ctx context.Context, cat catalog.CommerceCatalog, operator, connectionID, evidence string, review onboardingRowReview, plan onboardingRowPlan, effective time.Time, scheduled bool) (onboardingPublishRow, error) {
	out := reviewOnboardingOutcome(review, "published")
	if scheduled {
		out.Status = "scheduled"
	}
	out.EffectiveAt = &effective
	if plan.NewPublic != nil {
		if err := cat.SavePublicModel(ctx, operator, *plan.NewPublic, 0); err != nil {
			return out, err
		}
	}
	if plan.NewSupplier != nil {
		if err := cat.SaveSupplierModel(ctx, operator, *plan.NewSupplier, 0); err != nil {
			return out, err
		}
	}
	if plan.AppendRoute {
		id, err := cat.AppendSupplierRoute(ctx, operator, review.PublicModelID, plan.SupplierModelID)
		if err != nil {
			return out, err
		}
		out.RouteID = id
	}
	if plan.NewPublic != nil {
		if err := cat.SetPublicModelEnabled(ctx, operator, review.PublicModelID, true, 1); err != nil {
			return out, err
		}
	}
	controller := *a.CatalogChanges
	controller.Catalog = cat
	// The row transaction holds the catalog lock through all the planned
	// writes. Coverage is checked after the whole commercial setup is visible.
	books := make([]catalog.PriceVersion, 0, len(plan.Prices))
	controller.ValidateCoverage = func(_ context.Context, _ *gorm.DB, v catalog.PriceVersion) error {
		books = append(books, v)
		return nil
	}
	priceCtx := catalog.WithoutResolutionChanges(ctx)
	for _, book := range plan.Prices {
		price := book.Price
		price.EffectiveAt, price.Published = effective, true
		if book.Notice {
			if _, err := controller.SchedulePrice(priceCtx, operator, price, evidence); err != nil {
				return out, err
			}
		} else if err := cat.PublishPrice(priceCtx, operator, price, controller.ValidateCoverage); err != nil {
			return out, err
		}
		data, err := json.Marshal(book.Automatic)
		if err != nil {
			return out, err
		}
		if err := cat.DB.WithContext(ctx).Table("portal_onboarding_price_origins").Create(map[string]any{"price_id": price.ID, "automatic_components": string(data)}).Error; err != nil {
			return out, err
		}
	}
	if plan.Listing != nil {
		if scheduled {
			if _, err := controller.ScheduleListing(ctx, operator, review.PublicModelID, true, plan.Listing.Version, effective, evidence); err != nil {
				return out, err
			}
		} else if err := cat.SetListing(ctx, operator, review.PublicModelID, true, plan.Listing.Version); err != nil {
			return out, err
		}
	}
	for _, grant := range plan.Authorizations {
		if scheduled {
			if _, err := controller.ScheduleAuthorization(ctx, operator, grant.BuyerID, review.PublicModelID, true, grant.Version, effective, evidence); err != nil {
				return out, err
			}
		} else if err := cat.SetAuthorization(ctx, operator, grant.BuyerID, review.PublicModelID, true, grant.Version); err != nil {
			return out, err
		}
	}
	for _, book := range books {
		if err := a.pricePublished(ctx, cat.DB, book); err != nil {
			return out, err
		}
	}
	if len(books) == 0 && !scheduled && (plan.Listing != nil || len(plan.Authorizations) > 0) {
		if err := a.pricePublished(ctx, cat.DB, catalog.PriceVersion{ID: evidence, EffectiveAt: effective}); err != nil {
			return out, err
		}
	}
	if plan.RememberAlias {
		if err := cat.RememberSupplierConnectionAlias(ctx, operator, connectionID, plan.ConnectionModelID, review.PublicModelID,
			review.ReferenceProvider, review.ReferenceModel, plan.SupplierModelID); err != nil {
			return out, err
		}
	}
	for i := range out.Targets {
		if out.Targets[i].Authorization == "proposed" {
			out.Targets[i].Authorization = "authorized"
			if scheduled {
				out.Targets[i].Authorization = "scheduled"
			}
		}
	}
	return out, nil
}
