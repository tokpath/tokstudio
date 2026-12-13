package remediation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrTakeoverBlocked = errors.New("channel takeover awaits outstanding operations or refreshed approval")

type TakeoverInput struct {
	TermsSummary      string `json:"terms_summary"`
	ActorID           string `json:"actor_id"`
	ChannelID         string `json:"channel_id"`
	BrandOperatorID   string `json:"brand_operator_id"`
	BusinessKey       string `json:"business_key"`
	ContractReference string `json:"-"`
	Evidence          string `json:"evidence"`
}
type Takeover struct {
	Blockers            []TakeoverBlocker `json:"blockers" gorm:"-"`
	ChannelName         string            `json:"channel_name" gorm:"-"`
	TermsSummary        string            `json:"terms_summary"`
	ID                  string            `json:"id"`
	ChannelID           string            `json:"channel_id"`
	BrandOperatorID     string            `json:"brand_operator_id"`
	BusinessKey         string            `json:"business_key"`
	Fingerprint         string            `json:"-"`
	State               string            `json:"state"`
	ContractReference   string            `json:"-"`
	Evidence            string            `json:"evidence"`
	RequestedBy         string            `json:"requested_by"`
	ApprovedBy          *string           `json:"approved_by,omitempty"`
	PreviousStatus      json.RawMessage   `gorm:"type:jsonb" json:"-"`
	StatusVersion       int64             `json:"status_version"`
	Snapshot            json.RawMessage   `gorm:"type:jsonb" json:"snapshot"`
	SnapshotFingerprint string            `json:"snapshot_fingerprint"`
	CreatedAt           time.Time         `json:"created_at"`
	CompletedAt         *time.Time        `json:"completed_at,omitempty"`
}

func (Takeover) TableName() string { return "remediation_takeovers" }

type TakeoverAsset struct {
	AccountID  string         `json:"account_id"`
	CustomerID string         `json:"customer_id"`
	Purpose    string         `json:"purpose"`
	Unit       string         `json:"unit"`
	Balance    ledger.Decimal `json:"balance"`
	Held       ledger.Decimal `json:"held"`
	Version    int64          `json:"version"`
}
type TakeoverSnapshot struct {
	Customers     map[string]int64 `json:"customers"`
	Assets        []TakeoverAsset  `json:"assets"`
	StockATG      ledger.Decimal   `json:"stock_atg"`
	ServiceATG    ledger.Decimal   `json:"service_atg"`
	CommissionATG ledger.Decimal   `json:"commission_atg"`
}
type TakeoverBlocker struct {
	Resource string `json:"resource"`
	Label    string `json:"label"`
	Count    int64  `json:"count"`
}

// BeginTakeover records an explicit brand decision, pauses the channel's new
// business and allows accepted work to settle. It never turns a short procurement
// shortage into an automatic, unapproved seizure of a channel's business.
func (s *Service) BeginTakeover(ctx context.Context, in TakeoverInput) (Takeover, error) {
	var out Takeover
	in.ContractReference = "takeover-plan:" + in.ChannelID + ":" + in.BusinessKey
	if !validID(in.ChannelID) || !validID(in.BrandOperatorID) || in.BusinessKey == "" || len(in.BusinessKey) > 150 || in.ContractReference == "" || in.Evidence == "" {
		return out, ErrInvalid
	}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := s.Organization.RequirePermission(ctx, t, in.ActorID, in.BrandOperatorID, "cooperation.manage"); e != nil {
			return e
		}
		if e := s.lockTakeoverOperators(t, in.ChannelID, in.BrandOperatorID); e != nil {
			return e
		}
		channel, e := s.Organization.GetOperator(ctx, t, in.ChannelID)
		if e != nil {
			return e
		}
		brand, e := s.Organization.GetBrand(ctx, t, channel.BrandID)
		if e != nil {
			return e
		}
		parent, err := s.Organization.GetOperator(ctx, t, in.BrandOperatorID)
		if err != nil {
			return err
		}
		if parent.Kind != organization.OEM || channel.Kind != organization.Channel || channel.ParentOperatorID == nil || *channel.ParentOperatorID != in.BrandOperatorID || brand.OwnerOperatorID != in.BrandOperatorID {
			return ErrScope
		}
		e = t.First(&out, "channel_id=? AND business_key=?", in.ChannelID, in.BusinessKey).Error
		if e == nil {
			if out.Fingerprint != fingerprint(in) {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		var n int64
		if e = t.Model(&Takeover{}).Where("channel_id=? AND state<>'cancelled'", in.ChannelID).Count(&n).Error; e != nil {
			return e
		}
		if n > 0 {
			return ErrState
		}
		status, e := s.Organization.GetBusinessStatus(ctx, t, in.ChannelID)
		if e != nil {
			return e
		}
		previous, _ := json.Marshal(status)
		at, e := instant(t)
		if e != nil {
			return e
		}
		out = Takeover{ID: uuid.NewString(), ChannelID: in.ChannelID, BrandOperatorID: in.BrandOperatorID, BusinessKey: in.BusinessKey, Fingerprint: fingerprint(in), State: "preparing", ContractReference: in.ContractReference, TermsSummary: in.TermsSummary, Evidence: in.Evidence, RequestedBy: in.ActorID, PreviousStatus: previous, StatusVersion: status.Version + 1, CreatedAt: at}
		if e = t.Create(&out).Error; e != nil {
			return e
		}
		if e = s.Organization.LockChannelForTakeover(ctx, t, in.ChannelID, out.ID); e != nil {
			return e
		}
		if e = t.Table("organization_operator_statuses").Where("operator_id=? AND version=?", in.ChannelID, status.Version).Updates(map[string]any{"registration": false, "new_purchase": false, "renewal": false, "model_usage": false, "activity": false, "version": status.Version + 1, "updated_at": at}).Error; e != nil {
			return e
		}
		return s.event(t, in.BrandOperatorID, out.ID, "takeover.preparing", in.ActorID, in.Evidence, out)
	})
	return out, e
}
func (s *Service) lockTakeoverOperators(t *gorm.DB, from, to string) error {
	ids := []string{from, to}
	sort.Strings(ids)
	var rows []struct{ ID string }
	return t.Table("organization_operators").Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id IN ?", ids).Order("id").Find(&rows).Error
}
func (s *Service) lockTakeover(ctx context.Context, t *gorm.DB, actor, brand, id string) (Takeover, error) {
	var out Takeover
	if e := s.Organization.RequirePermission(ctx, t, actor, brand, "cooperation.manage"); e != nil {
		return out, e
	}
	if e := t.First(&out, "id=? AND brand_operator_id=?", id, brand).Error; e != nil {
		return out, e
	}
	if e := s.lockTakeoverOperators(t, out.ChannelID, out.BrandOperatorID); e != nil {
		return out, e
	}
	e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&out, "id=?", id).Error
	return out, e
}
func (s *Service) takeoverSnapshot(ctx context.Context, t *gorm.DB, p Takeover) (TakeoverSnapshot, error) {
	out := TakeoverSnapshot{Customers: map[string]int64{}, Assets: []TakeoverAsset{}}
	if err := s.requireTakeoverReceiptSettlement(ctx, t, p.ChannelID); err != nil {
		return out, err
	}
	for _, operator := range []string{p.ChannelID, p.BrandOperatorID} {
		if e := s.Incentives.LockBusiness(ctx, t, operator); e != nil {
			return out, e
		}
	}
	var owns []struct {
		CustomerID string
		Version    int64
	}
	if e := t.Table("organization_service_ownerships").Clauses(clause.Locking{Strength: "UPDATE"}).Select("customer_id,version").Where("operator_id=? AND ended_at IS NULL", p.ChannelID).Order("customer_id").Find(&owns).Error; e != nil {
		return out, e
	}
	for _, own := range owns {
		out.Customers[own.CustomerID] = own.Version
	}
	transfer := organization.ResponsibilityTransferInput{FromOperatorID: p.ChannelID, ToOperatorID: p.BrandOperatorID, TakeoverID: p.ID, ActorID: p.RequestedBy, Evidence: p.Evidence, Customers: out.Customers}
	if e := s.Incentives.PreflightTransferResponsibility(ctx, t, transfer); e != nil {
		if errors.Is(e, incentives.ErrTransferBlocked) {
			return out, fmt.Errorf("%w: %v", ErrTakeoverBlocked, e)
		}
		return out, e
	}
	ids := []string{}
	for id := range out.Customers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) > 0 {
		if e := t.Table("ledger_accounts").Select("id AS account_id,owner_id AS customer_id,purpose,unit,balance,held,version").Where("operator_id=? AND owner_id IN ?", p.ChannelID, ids).Order("owner_id,purpose,id").Find(&out.Assets).Error; e != nil {
			return out, e
		}
	}
	for _, a := range out.Assets {
		if a.Held.Sign() != 0 {
			return out, ErrTakeoverBlocked
		}
		if a.Unit != "ATG" {
			if a.Balance.Sign() != 0 {
				return out, ErrTakeoverBlocked
			}
			continue
		}
		if a.Purpose == "customer:commission_atg" {
			out.CommissionATG = out.CommissionATG.Add(a.Balance)
		} else {
			out.ServiceATG = out.ServiceATG.Add(a.Balance)
		}
	}
	stock, e := s.Ledger.Stock(ctx, t, p.ChannelID)
	if e != nil {
		return out, e
	}
	if e = t.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", stock.ID).Take(&stock).Error; e != nil {
		return out, e
	}
	if stock.Held.Sign() > 0 {
		return out, ErrTakeoverBlocked
	}
	out.StockATG = stock.Balance
	return out, nil
}
func (s *Service) RefreshTakeover(ctx context.Context, actor, brand, id string) (Takeover, error) {
	var out Takeover
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		var e error
		out, e = s.lockTakeover(ctx, t, actor, brand, id)
		if e != nil {
			return e
		}
		if out.State != "preparing" && out.State != "awaiting_approval" {
			return ErrState
		}
		snapshot, e := s.takeoverSnapshot(ctx, t, out)
		if e != nil {
			if errors.Is(e, ErrTakeoverBlocked) {
				out.Blockers, e = s.takeoverBlockers(ctx, t, out.ChannelID)
				return e
			}
			return fmt.Errorf("takeover snapshot: %w", e)
		}
		out.Snapshot, _ = json.Marshal(snapshot)
		out.SnapshotFingerprint = fingerprint(snapshot)
		out.State = "awaiting_approval"
		return t.Save(&out).Error
	})
	return out, e
}

func (s *Service) ExecuteTakeover(ctx context.Context, actor, brand, id, expectedSnapshot string) (Takeover, error) {
	var out Takeover
	if expectedSnapshot == "" {
		return out, ErrInvalid
	}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		var e error
		out, e = s.lockTakeover(ctx, t, actor, brand, id)
		if e != nil {
			return e
		}
		if out.State == "completed" {
			if out.SnapshotFingerprint != expectedSnapshot {
				return ErrConflict
			}
			return nil
		}
		if out.State != "awaiting_approval" || out.SnapshotFingerprint != expectedSnapshot {
			return ErrTakeoverBlocked
		}
		snapshot, e := s.takeoverSnapshot(ctx, t, out)
		if e != nil {
			return fmt.Errorf("takeover execution snapshot: %w", e)
		}
		if fingerprint(snapshot) != expectedSnapshot {
			return ErrTakeoverBlocked
		}
		out.State = "executing"
		out.ApprovedBy = &actor
		if e = t.Save(&out).Error; e != nil {
			return e
		}
		at, e := instant(t)
		if e != nil {
			return e
		}
		transfer := organization.ResponsibilityTransferInput{FromOperatorID: out.ChannelID, ToOperatorID: brand, TakeoverID: out.ID, ActorID: actor, Evidence: out.ContractReference + " | " + out.Evidence, Customers: snapshot.Customers, AccountIDs: map[string]string{}, HoldIDs: map[string]string{}}
		ids := []string{}
		for customer := range snapshot.Customers {
			ids = append(ids, customer)
		}
		sort.Strings(ids)
		for _, customer := range ids {
			m, e := s.Ledger.TransferCustomerAssets(ctx, t, ledger.CustomerTransfer{FromOperatorID: out.ChannelID, ToOperatorID: brand, TakeoverID: out.ID, CustomerID: customer, ActorID: actor, Evidence: transfer.Evidence, At: at})
			if e != nil {
				return e
			}
			for from, to := range m.AccountIDs {
				transfer.AccountIDs[from] = to
			}
			for from, to := range m.HoldIDs {
				transfer.HoldIDs[from] = to
			}
		}
		if e = s.Incentives.TransferResponsibility(ctx, t, transfer); e != nil {
			return fmt.Errorf("takeover incentives: %w", e)
		}
		if _, e = s.Organization.ApplyChannelTakeoverOwnership(ctx, t, organization.TakeoverOwnershipInput{ChannelID: out.ChannelID, BrandOwnerOperatorID: brand, ExpectedVersions: snapshot.Customers, EvidenceReference: out.ContractReference}); e != nil {
			return fmt.Errorf("takeover ownership: %w", e)
		}
		// Unissued stock goes back to the parent. Already delivered customer
		// balances change ownership and must not be deducted a second time.
		if snapshot.StockATG.Sign() > 0 {
			if _, e = s.Ledger.MoveStock(ctx, t, out.ChannelID, actor, "return:"+out.ID, "return_out", out.ID, "", snapshot.StockATG.Neg()); e != nil {
				return e
			}
			if _, e = s.Ledger.MoveStock(ctx, t, brand, actor, "return:"+out.ID, "return_in", out.ID, "", snapshot.StockATG); e != nil {
				return e
			}
		}
		if e = t.Table("atg_campaigns").Where("operator_id=? AND enabled", out.ChannelID).Updates(map[string]any{"enabled": false, "version": gorm.Expr("version+1")}).Error; e != nil {
			return e
		}
		if e = t.Table("organization_supply_agreements").Where("buyer_id=?", out.ChannelID).Update("status", "exited").Error; e != nil {
			return e
		}
		if e = t.Table("organization_operators").Where("id=?", out.ChannelID).Update("lifecycle", "terminated").Error; e != nil {
			return e
		}
		out.State = "completed"
		out.CompletedAt = &at
		if e = t.Save(&out).Error; e != nil {
			return e
		}
		return s.event(t, brand, out.ID, "takeover.completed", actor, transfer.Evidence, map[string]any{"takeover": out, "customers": ids, "account_mapping": transfer.AccountIDs, "hold_mapping": transfer.HoldIDs})
	})
	return out, e
}
func (s *Service) Takeovers(ctx context.Context, actor, scope string) ([]Takeover, error) {
	if e := s.Organization.RequireTakeoverRead(ctx, nil, actor, scope); e != nil {
		return nil, e
	}
	op, e := s.Organization.GetOperator(ctx, nil, scope)
	if e != nil {
		return nil, e
	}
	rows := []Takeover{}
	query := s.DB.WithContext(ctx).Where("brand_operator_id=?", scope)
	if op.Kind == organization.Channel {
		query = s.DB.WithContext(ctx).Where("channel_id=?", scope)
	}
	if e = query.Order("created_at DESC,id").Find(&rows).Error; e != nil {
		return nil, e
	}
	for i := range rows {
		channel, e := s.Organization.GetOperator(ctx, nil, rows[i].ChannelID)
		if e != nil {
			return nil, e
		}
		rows[i].ChannelName = channel.Name
	}
	return rows, nil
}
func (s *Service) takeoverBlockers(ctx context.Context, t *gorm.DB, channel string) ([]TakeoverBlocker, error) {
	out := []TakeoverBlocker{}
	checks, e := s.CheckOperatorExit(ctx, t, channel)
	if e != nil {
		return nil, e
	}
	for _, c := range checks {
		if !c.Ready {
			out = append(out, TakeoverBlocker{c.Code, c.Description, 1})
		}
	}
	if len(out) == 0 {
		out = append(out, TakeoverBlocker{"", "等待在途业务完成后重新检查", 1})
	}
	return out, nil
}

func (s *Service) CancelTakeover(ctx context.Context, actor, brand, id, evidence string) (Takeover, error) {
	var out Takeover
	if evidence == "" {
		return out, ErrInvalid
	}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		var e error
		out, e = s.lockTakeover(ctx, t, actor, brand, id)
		if e != nil {
			return e
		}
		if out.State == "cancelled" {
			return nil
		}
		if out.State != "preparing" && out.State != "awaiting_approval" {
			return ErrState
		}
		// Do not silently restart model calls, sales or procurement when a takeover
		// is cancelled. Their explicit operational gates are re-opened by an owner.
		if e = t.Exec("DELETE FROM organization_takeover_locks WHERE operator_id=? AND takeover_id=?", out.ChannelID, out.ID).Error; e != nil {
			return e
		}
		out.State = "cancelled"
		if e = t.Save(&out).Error; e != nil {
			return e
		}
		return s.event(t, brand, id, "takeover.cancelled", actor, evidence, out)
	})
	return out, e
}
