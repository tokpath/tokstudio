// Package incentives owns registration rewards, referral policies and KOL qualification.
package incentives

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

var (
	ErrInvalidInput  = errors.New("incentives: invalid input")
	ErrNotFound      = errors.New("incentives: not found")
	ErrConflict      = errors.New("incentives: conflicting command or version")
	ErrNotEligible   = errors.New("incentives: customer or campaign is not eligible")
	ErrNotReady      = errors.New("incentives: policy or coverage adapter is not configured")
	ErrLimit         = errors.New("incentives: activity use limit is exhausted")
	ErrRewardPromise = errors.New("incentives: an active registration reward promise is required")
)

type Policy struct {
	ID                    string         `json:"id"`
	OperatorID            string         `json:"operator_id"`
	Version               int64          `json:"version"`
	ThresholdATG          ledger.Decimal `json:"threshold_atg"`
	DirectRate            ledger.Decimal `json:"direct_rate"`
	IndirectRate          ledger.Decimal `json:"indirect_rate"`
	InviteeATG            ledger.Decimal `json:"invitee_atg"`
	InviterATG            ledger.Decimal `json:"inviter_atg"`
	KOLCrossActivityLimit int            `json:"kol_cross_activity_limit"`
	EffectiveAt           time.Time      `json:"effective_at"`
	BusinessSequence      int64          `json:"business_sequence"`
}

// QualificationThreshold is disabled until the operator configures a positive amount.
func (p Policy) QualificationThreshold() *ledger.Decimal {
	if p.Version == 0 || p.ThresholdATG.Sign() <= 0 {
		return nil
	}
	return &p.ThresholdATG
}

type PolicyInput struct {
	Evidence              string         `json:"evidence"`
	ThresholdATG          ledger.Decimal `json:"threshold_atg"`
	DirectRate            ledger.Decimal `json:"direct_rate"`
	IndirectRate          ledger.Decimal `json:"indirect_rate"`
	InviteeATG            ledger.Decimal `json:"invitee_atg"`
	InviterATG            ledger.Decimal `json:"inviter_atg"`
	KOLCrossActivityLimit int            `json:"kol_cross_activity_limit"`
	ExpectedVersion       int64          `json:"expected_version"`
}
type Qualification struct {
	OriginalOperatorID string         `json:"original_operator_id" gorm:"default:(-)"`
	OperatorID         string         `json:"operator_id"`
	CustomerID         string         `json:"customer_id"`
	PaidATG            ledger.Decimal `json:"paid_atg"`
	AcquiredAt         *time.Time     `json:"acquired_at"`
	AcquiredPolicyID   *string        `json:"acquired_policy_id"`
	AcquisitionSource  string         `json:"acquisition_source"`
	PendingOffsetMoney ledger.Decimal `json:"pending_offset_money"`
}
type FunctionState struct {
	OriginalOperatorID string    `json:"original_operator_id" gorm:"default:(-)"`
	ID                 string    `json:"id"`
	OperatorID         string    `json:"operator_id"`
	CustomerID         string    `json:"customer_id"`
	Status             string    `json:"status"`
	EvidenceReference  string    `json:"evidence_reference"`
	ActorID            string    `json:"actor_id"`
	ReleaseBlocked     bool      `json:"release_blocked"`
	EffectiveAt        time.Time `json:"effective_at"`
	BusinessSequence   int64     `json:"business_sequence"`
}
type Commitment struct {
	Reference string
	Version   int64
}

type RegistrationPromise struct {
	OriginalOperatorID string         `json:"original_operator_id" gorm:"default:(-)"`
	IntentID           string         `json:"intent_id"`
	OperatorID         string         `json:"operator_id"`
	InviterID          *string        `json:"inviter_id"`
	PolicyID           string         `json:"policy_id"`
	InviteeATG         ledger.Decimal `json:"invitee_atg"`
	InviterATG         ledger.Decimal `json:"inviter_atg"`
	ActualInviterATG   ledger.Decimal `json:"actual_inviter_atg"`
	CoverageReference  string         `json:"coverage_reference"`
	CoverageVersion    int64          `json:"coverage_version"`
	ExpiresAt          time.Time      `json:"expires_at"`
	Status             string         `json:"status"`
	CustomerID         *string        `json:"customer_id"`
	RegisteredAt       *time.Time     `json:"registered_at"`
	LastError          string         `json:"last_error"`
	CreatedAt          time.Time      `json:"created_at"`
}
type RegistrationCoverage interface {
	ReserveRegistration(context.Context, *gorm.DB, RegistrationPromise) (Commitment, error)
	FulfillRegistration(context.Context, *gorm.DB, RegistrationPromise, ledger.Decimal) error
	ReleaseRegistration(context.Context, *gorm.DB, RegistrationPromise) error
}
type Event struct {
	ID          string          `json:"id"`
	OperatorID  string          `json:"operator_id"`
	AggregateID string          `json:"aggregate_id"`
	Kind        string          `json:"kind"`
	Payload     json.RawMessage `json:"payload" gorm:"type:jsonb"`
	CreatedAt   time.Time       `json:"created_at"`
	PublishedAt *time.Time      `json:"published_at"`
}
