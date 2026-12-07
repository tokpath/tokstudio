package portal

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/payments"
)

const maxOnboardingRows = 200
const onboardingPreviewTTL = 30 * time.Minute

type onboardingTargetInput struct {
	OperatorID string            `json:"operator_id"`
	Multiplier string            `json:"multiplier"`
	Overrides  map[string]string `json:"overrides,omitempty"`
}

type onboardingDefaults struct {
	RetailMultiplier string                  `json:"retail_multiplier"`
	List             *bool                   `json:"list"`
	Targets          []onboardingTargetInput `json:"targets"`
	EffectiveAt      time.Time               `json:"effective_at"`
}

type onboardingRowInput struct {
	onboardingDefaults
	ModelID           string                   `json:"model_id"`
	PublicModelID     string                   `json:"public_model_id"`
	ReferenceProvider string                   `json:"reference_provider"`
	ReferenceModel    string                   `json:"reference_model"`
	Operations        []modelruntime.Operation `json:"operations"`
	Overrides         map[string]string        `json:"overrides"`
	UpdateExisting    bool                     `json:"update_existing"`
}

type onboardingPreviewInput struct {
	ConnectionID string               `json:"connection_id"`
	Defaults     onboardingDefaults   `json:"defaults"`
	Rows         []onboardingRowInput `json:"rows"`
	Audit        bool                 `json:"audit"`
}

type onboardingExisting struct {
	PublicModelVersion uint64   `json:"public_model_version"`
	Enabled            bool     `json:"enabled"`
	RouteIDs           []string `json:"route_ids"`
	RoutingStrategy    string   `json:"routing_strategy"`
	Listed             bool     `json:"listed"`
}

type onboardingTargetResult struct {
	OperatorID    string `json:"operator_id"`
	Name          string `json:"name"`
	Authorization string `json:"authorization"`
	Listing       string `json:"listing"`
}

type onboardingRowReview struct {
	ModelID            string                            `json:"model_id"`
	SourceModelID      string                            `json:"source_model_id,omitempty"`
	UpstreamModelID    string                            `json:"upstream_model_id,omitempty"`
	PublicModelID      string                            `json:"public_model_id"`
	ReferenceProvider  string                            `json:"reference_provider,omitempty"`
	ReferenceModel     string                            `json:"reference_model,omitempty"`
	Operations         []modelruntime.Operation          `json:"operations"`
	CapabilityEvidence map[modelruntime.Operation]string `json:"capability_evidence"`
	Status             string                            `json:"status"`
	Issues             []string                          `json:"issues"`
	IssueDetails       []onboardingNotice                `json:"issue_details,omitempty"`
	Differences        []string                          `json:"differences"`
	DifferenceDetails  []onboardingNotice                `json:"difference_details,omitempty"`
	Prices             []onboardingPriceReview           `json:"prices"`
	Targets            []onboardingTargetResult          `json:"targets"`
	EffectiveAt        *time.Time                        `json:"effective_at,omitempty"`
	Existing           *onboardingExisting               `json:"existing,omitempty"`
	Official           *modelpricing.DirectoryModel      `json:"official,omitempty"`
}

type onboardingPreviewResult struct {
	ID            string                     `json:"preview_id"`
	ConnectionID  string                     `json:"connection_id"`
	ReviewedAt    time.Time                  `json:"reviewed_at"`
	ExpiresAt     time.Time                  `json:"expires_at"`
	Audit         bool                       `json:"audit"`
	FXQuote       *payments.ReferenceFXQuote `json:"fx_quote,omitempty"`
	FXIssue       string                     `json:"fx_issue,omitempty"`
	FXIssueCode   string                     `json:"fx_issue_code,omitempty"`
	FXIssueDetail *onboardingNotice          `json:"fx_issue_detail,omitempty"`
	Monetary      *ledger.MonetarySnapshot   `json:"monetary,omitempty"`
	Rows          []onboardingRowReview      `json:"rows"`
}

type onboardingFlagPlan struct {
	Version uint64 `json:"version"`
	BuyerID string `json:"buyer_id,omitempty"`
}

type onboardingBookPlan struct {
	Price     catalog.PriceVersion `json:"price"`
	Notice    bool                 `json:"notice"`
	Automatic []string             `json:"automatic"`
}

type onboardingRowPlan struct {
	ConnectionModelID      string                 `json:"connection_model_id"`
	ConnectionModelVersion uint64                 `json:"connection_model_version"`
	CatalogFingerprint     string                 `json:"catalog_fingerprint"`
	SupplierModelID        string                 `json:"supplier_model_id"`
	NewSupplier            *catalog.SupplierModel `json:"new_supplier,omitempty"`
	NewPublic              *catalog.PublicModel   `json:"new_public,omitempty"`
	AppendRoute            bool                   `json:"append_route"`
	RememberAlias          bool                   `json:"remember_alias"`
	Listing                *onboardingFlagPlan    `json:"listing,omitempty"`
	Authorizations         []onboardingFlagPlan   `json:"authorizations"`
	Prices                 []onboardingBookPlan   `json:"prices"`
}

type onboardingPreviewSnapshot struct {
	Result            onboardingPreviewResult      `json:"result"`
	ConnectionVersion uint64                       `json:"connection_version"`
	CredentialVersion uint64                       `json:"credential_version"`
	ActorID           string                       `json:"actor_id"`
	OperatorID        string                       `json:"operator_id"`
	Plans             map[string]onboardingRowPlan `json:"plans"`
}

type onboardingPublishInput struct {
	PreviewID string   `json:"preview_id"`
	ModelIDs  []string `json:"model_ids"`
}

type onboardingPublishRow struct {
	ModelID       string                   `json:"model_id"`
	PublicModelID string                   `json:"public_model_id"`
	Status        string                   `json:"status"`
	Issues        []string                 `json:"issues"`
	IssueDetails  []onboardingNotice       `json:"issue_details,omitempty"`
	Targets       []onboardingTargetResult `json:"targets"`
	EffectiveAt   *time.Time               `json:"effective_at,omitempty"`
	RouteID       string                   `json:"route_id,omitempty"`
}

type onboardingPublishResult struct {
	PreviewID string                 `json:"preview_id"`
	Rows      []onboardingPublishRow `json:"rows"`
}

type onboardingPublication struct {
	PreviewID  string
	ModelID    string
	OperatorID string
	ActorID    string
	Position   int
	Result     json.RawMessage `gorm:"type:jsonb"`
	Snapshot   json.RawMessage `gorm:"type:jsonb"`
}

func (onboardingPublication) TableName() string { return "portal_onboarding_publications" }

var errOnboardingExpired = errors.New("model onboarding preview has expired")

func (a *Application) onboardingPreview(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "catalog")
	if !ok {
		return
	}
	if err := a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "sales.manage"); err != nil {
		handleError(c, err)
		return
	}
	var in onboardingPreviewInput
	if !body(c, &in) {
		return
	}
	out, err := a.prepareOnboarding(c.Request.Context(), op.ID, actor, in)
	if err != nil {
		handleError(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (a *Application) onboardingPublish(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "catalog")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := a.Organization.RequirePermission(ctx, nil, actor, op.ID, "sales.manage"); err != nil {
		handleError(c, err)
		return
	}
	var in onboardingPublishInput
	if !body(c, &in) {
		return
	}
	result, err := a.publishOnboarding(ctx, op, actor, in)
	if errors.Is(err, errOnboardingExpired) {
		fail(c, http.StatusConflict, "onboarding_preview_expired", "本次预览已过期，请重新生成预览。", false)
		return
	}
	if err != nil {
		handleError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func onboardingPreviewKey(a *Application, operator, actor, id string) string {
	return a.temporaryKey("model-onboarding-preview", operator, actor, id)
}

func validOnboardingID(value string) bool {
	return value != "" && value != "*" && len(value) <= 255 && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

func (in onboardingPreviewInput) validate() error {
	if !validOnboardingID(in.ConnectionID) || len(in.Rows) > maxOnboardingRows || len(in.Rows) == 0 && !in.Audit {
		return catalog.ErrInvalidInput
	}
	if !validOnboardingTargets(in.Defaults.Targets) || !validOnboardingMultiplier(in.Defaults.RetailMultiplier) {
		return catalog.ErrInvalidInput
	}
	seen := make(map[string]bool, len(in.Rows))
	targetCount := 0
	for _, row := range in.Rows {
		if !validOnboardingID(row.ModelID) || seen[row.ModelID] || len(row.Operations) > 8 ||
			row.PublicModelID != "" && !validOnboardingID(row.PublicModelID) ||
			row.ReferenceProvider != "" && !validOnboardingID(row.ReferenceProvider) ||
			row.ReferenceModel != "" && !validOnboardingID(row.ReferenceModel) ||
			!validOnboardingTargets(row.Targets) || !validOnboardingMultiplier(row.RetailMultiplier) ||
			!validOnboardingOverrides(row.Overrides) {
			return catalog.ErrInvalidInput
		}
		seen[row.ModelID] = true
		targets := row.Targets
		if targets == nil {
			targets = in.Defaults.Targets
		}
		targetCount += len(targets)
	}
	if targetCount > maxModelFlagBatchTargets {
		return catalog.ErrInvalidInput
	}
	return nil
}

func validOnboardingTargets(targets []onboardingTargetInput) bool {
	if len(targets) > modelFlagPageSize {
		return false
	}
	seen := make(map[string]bool, len(targets))
	for _, t := range targets {
		id, err := uuid.Parse(t.OperatorID)
		if err != nil || id.String() != t.OperatorID || seen[t.OperatorID] || !validOnboardingMultiplier(t.Multiplier) || !validOnboardingOverrides(t.Overrides) {
			return false
		}
		seen[t.OperatorID] = true
	}
	return true
}

func (row onboardingRowInput) inherit(defaults onboardingDefaults) onboardingRowInput {
	if row.RetailMultiplier == "" {
		row.RetailMultiplier = defaults.RetailMultiplier
		if row.RetailMultiplier == "" {
			row.RetailMultiplier = "1"
		}
	}
	if row.List == nil {
		row.List = defaults.List
	}
	if row.EffectiveAt.IsZero() {
		row.EffectiveAt = defaults.EffectiveAt
	}
	row.EffectiveAt = row.EffectiveAt.UTC().Truncate(time.Microsecond)
	defaultTargets := make(map[string]onboardingTargetInput, len(defaults.Targets))
	for _, target := range defaults.Targets {
		defaultTargets[target.OperatorID] = target
	}
	if row.Targets == nil {
		row.Targets = defaults.Targets
	}
	targets := make([]onboardingTargetInput, len(row.Targets))
	for i, target := range row.Targets {
		base := defaultTargets[target.OperatorID]
		if target.Multiplier == "" {
			target.Multiplier = base.Multiplier
			if target.Multiplier == "" {
				target.Multiplier = "1"
			}
		}
		if target.Overrides == nil {
			target.Overrides = base.Overrides
		}
		targets[i] = target
	}
	row.Targets = targets
	return row
}
