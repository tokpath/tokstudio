package portal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const operationKeyPrefix = "tho_"

type operationKey struct {
	ID           string     `json:"id"`
	OperatorID   string     `json:"operator_id"`
	MembershipID string     `json:"membership_id"`
	Name         string     `json:"name"`
	TokenHash    string     `json:"-"`
	Hint         string     `json:"hint"`
	Status       string     `json:"status"`
	Methods      []string   `json:"methods" gorm:"serializer:json;type:jsonb"`
	Version      int64      `json:"version"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	LastUsedAt   *time.Time `json:"last_used_at"`
}

func (operationKey) TableName() string { return "portal_operation_keys" }

type operationIdentity struct {
	key        operationKey
	op         organization.Operator
	member     organization.Membership
	actions    []string
	transition string
	direct     bool
	frozen     bool
}

func (i operationIdentity) has(action string) bool {
	return action == "member" || action == "owner" && i.member.Role == "owner" || action != "owner" && (slices.Contains(i.actions, "*") || slices.Contains(i.actions, action))
}

func (i operationIdentity) mayGrant(m *operationMethod) bool {
	if m == nil {
		return false
	}
	switch m.Scope {
	case "all":
	case "pool":
		return i.has("sales.manage") || i.op.Kind == organization.Platform && i.has("catalog.manage")
	case "requests":
		if i.op.Kind == organization.Platform {
			return i.has("platform.manage")
		}
		return i.has("customers.read") || i.has("payments.manage")
	case "platform":
		if i.op.Kind != organization.Platform {
			return false
		}
	case "direct":
		if !i.direct {
			return false
		}
	case "retail":
		if i.op.Kind == organization.Platform {
			return false
		}
	case "channel":
		if i.op.Kind != organization.Channel {
			return false
		}
	case "parent", "brand":
		if i.op.Kind == organization.Channel {
			return false
		}
	case "oem":
		if i.op.Kind != organization.OEM {
			return false
		}
	default:
		return false
	}
	return slices.ContainsFunc(strings.Split(m.Permission, "|"), i.has)
}

func (i operationIdentity) allows(m *operationMethod) bool {
	if !i.mayGrant(m) || !slices.Contains(i.key.Methods, m.Method) {
		return false
	}
	if m.Method == "partnerKey.revoke" || m.Method == "partnerKey.list" {
		return i.transition != "completed"
	}
	if m.writes() && !channelCommandAllowed(i.transition, m.Path) {
		return false
	}
	if i.transition == "completed" && (m.Path == "customers" || m.Path == "requests" || m.Path == "partner-keys") {
		return false
	}
	if i.frozen || i.op.Lifecycle == "closed" || i.op.Lifecycle == "terminated" {
		switch strings.Split(m.Path, "/")[0] {
		case "system", "activity", "reports", "exports", "ledger", "orders", "history", "notifications", "contracts", "invoices", "procurement-invoices", "assets", "takeovers", "payments", "restrictions", "atg", "exits":
			return !m.writes() || m.Path == "atg/resolve" || m.Path == "atg/payouts" || m.Path == "notifications/read" || m.Path == "notifications/read-all" || m.Path == "exports" || m.Path == "restrictions"
		default:
			return false
		}
	}
	return true
}

func (a *Application) operationHost(c *gin.Context) bool {
	host := bareHost(a.requestHost(c))
	if a.Config.InternalHost != "" {
		return a.internalHostname(host)
	}
	return a.officialHostname(host) && !strings.EqualFold(host, "www.tokpath.com")
}

func (a *Application) operationEnvironment() string {
	if strings.EqualFold(a.Config.OfficialHost, "test.tokpath.com") || a.Config.TestLoopback {
		return "test"
	}
	return a.Config.Env
}

func (a *Application) operationIdentity(ctx context.Context, db *gorm.DB, key operationKey, lock bool) (operationIdentity, error) {
	i := operationIdentity{key: key}
	q := db.WithContext(ctx).Table("organization_staff_memberships m").Select("m.*").
		Joins("JOIN portal_staff s ON m.staff_id=s.id AND s.status='active' AND NOT s.must_change_password").
		Where("m.id=? AND m.operator_id=? AND m.status='active'", key.MembershipID, key.OperatorID)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "SHARE"})
	}
	err := q.Take(&i.member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = organization.ErrForbidden
	}
	if err != nil {
		return i, err
	}
	i.op, err = a.Organization.GetOperator(ctx, db, key.OperatorID)
	if err != nil {
		return i, err
	}
	i.direct = i.op.Kind == organization.Channel && i.op.ParentOperatorID != nil && *i.op.ParentOperatorID == a.Installation.OperatorID
	i.actions, err = a.Organization.MembershipActions(ctx, db, i.member)
	if err != nil {
		return i, err
	}
	if i.op.Kind == organization.Channel {
		err = db.WithContext(ctx).Raw("SELECT t.state FROM organization_takeover_locks l JOIN remediation_takeovers t ON t.id=l.takeover_id WHERE l.operator_id=?", i.op.ID).Scan(&i.transition).Error
		if err != nil {
			return i, err
		}
	}
	if err = a.Organization.RequireUnfrozen(ctx, db, i.op.BrandID, i.op.ID, "", "all_new_business"); errors.Is(err, organization.ErrFrozen) {
		i.frozen = true
		err = nil
	}
	return i, err
}

func invalidOperationKey() error {
	return &partnerError{Status: 401, Code: "invalid_admin_key", Message: "运营 Key 无效或已停用"}
}

func (a *Application) authenticateOperation(ctx context.Context, db *gorm.DB, hash string, lock bool) (operationIdentity, error) {
	var key operationKey
	q := db.WithContext(ctx).Where("token_hash=? AND status='active'", hash)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "SHARE"})
	}
	if e := q.Take(&key).Error; e != nil {
		if errors.Is(e, gorm.ErrRecordNotFound) {
			e = invalidOperationKey()
		}
		return operationIdentity{}, e
	}
	return a.operationIdentity(ctx, db, key, lock)
}

func (a *Application) operationOwner(c *gin.Context) (operationIdentity, bool) {
	if !a.operationHost(c) {
		handleError(c, organization.ErrForbidden)
		return operationIdentity{}, false
	}
	actor, space := subject(c).Staff.ID, c.Param("operatorId")
	ctx := c.Request.Context()
	if e := a.Organization.RequireOperatorOwner(ctx, nil, actor, space); e != nil {
		handleError(c, e)
		return operationIdentity{}, false
	}
	var m organization.Membership
	if e := a.DB.WithContext(ctx).Table("organization_staff_memberships").Where("staff_id=? AND operator_id=? AND status='active' AND role='owner'", actor, space).Take(&m).Error; e != nil {
		handleError(c, e)
		return operationIdentity{}, false
	}
	i, e := a.operationIdentity(ctx, a.DB, operationKey{OperatorID: space, MembershipID: m.ID}, false)
	if e != nil || i.member.Role != "owner" || !a.canEnterStaffBrand(brand(c).ID, i.op.BrandID) {
		handleError(c, organization.ErrForbidden)
		return i, false
	}
	return i, true
}

func (a *Application) operationTokenHash(c *gin.Context) (string, error) {
	auth, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	if !a.operationHost(c) || !ok || len(c.Request.Header.Values("Authorization")) != 1 || !strings.HasPrefix(auth, operationKeyPrefix) || len(auth) != len(operationKeyPrefix)+48 {
		return "", invalidOperationKey()
	}
	return pc.HashToken(auth), nil
}
