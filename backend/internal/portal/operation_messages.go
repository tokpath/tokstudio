package portal

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
)

func (o *operationCall) messages() (gin.H, error) {
	ctx, op, p, actor := o.ctx, o.op, o.p, o.actor
	s := *o.a.Operations
	s.DB = o.tx
	switch o.spec.Method {
	case "notice.unreadCount":
		n, e := s.UnreadNotificationCount(ctx, actor, op.ID)
		return gin.H{"count": n}, e
	case "notice.list":
		q := o.tx.Where("operator_id=? AND hidden_at IS NULL", op.ID)
		if p.str("view") == "announcements" {
			if !o.has("operations.manage") {
				return nil, organization.ErrForbidden
			}
			// Announcements from both human and tool commands have UUID business
			// keys. Never expose other members' private system inbox entries.
			q = q.Where("business_key ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'")
			q = o.filter(q, "recipient_id")
		} else {
			if p.has("recipient_id") && p.str("recipient_id") != actor {
				return nil, organization.ErrForbidden
			}
			q = q.Where("recipient_id=?", actor)
		}
		if p.has("unread") {
			q = q.Where("(read_at IS NULL)=?", p.flag("unread"))
		}
		return opRows(o, o.filter(q, "category"), func(v operations.Notification) gin.H {
			item := opObject(v)
			delete(item, "business_key")
			item["system_generated"] = v.SystemGenerated()
			return item
		})
	case "notice.read":
		id := p.str("notice_id")
		return gin.H{"notice_id": id}, s.ReadNotification(ctx, actor, op.ID, id)
	case "notice.readAll":
		n, e := s.ReadAllNotifications(ctx, actor, op.ID)
		return gin.H{"count": n}, e
	case "notice.announce":
		var in operations.Notification
		if e := p.decode(&in); e != nil {
			return nil, e
		}
		in.OperatorID, in.BusinessKey = op.ID, o.businessID
		if in.Reference == "" {
			in.Reference = "staff-notice:" + in.BusinessKey
		}
		if in.Severity == "" {
			in.Severity = "info"
		}
		v, e := s.Announce(ctx, actor, in)
		if e != nil {
			return nil, e
		}
		out := gin.H{"channel": "in_app", "recipient_id": v.RecipientID}
		if !o.preview() {
			out["notice_id"] = v.ID
		}
		o.target = v.RecipientID
		return out, nil
	case "mail.get":
		v, e := o.a.Mail.SettingsForBrand(ctx, op.BrandID)
		if e != nil {
			return nil, e
		}
		return opObject(v), nil
	case "mail.configure":
		var in mail.SettingsInput
		if e := p.decode(&in); e != nil {
			return nil, e
		}
		if in.Mode == "platform" {
			if len(p.business()) != 2 || op.Kind == organization.Platform {
				return nil, opInvalid("mode")
			}
		} else if !p.has("enabled") {
			return nil, opInvalid("enabled")
		}
		if in.Password != nil && *in.Password == "" {
			in.Password = nil
		}
		svc := o.a.Mail.InTransaction(o.tx)
		before, e := svc.SettingsForBrand(ctx, op.BrandID)
		if e != nil {
			return nil, e
		}
		if e = checkOpVersion(p, before.Version); e != nil {
			return nil, e
		}
		v, e := svc.UpdateForBrand(ctx, in, op.BrandID)
		if e != nil {
			return nil, e
		}
		return gin.H{"version": v.Version, "password_set": v.PasswordSet, "available": v.Available, "mode": v.Mode, "inherited": v.Inherited}, nil
	case "mail.test":
		if e := o.a.throttle(ctx, "mail-test:"+op.ID+":"+actor); e != nil {
			return nil, e
		}
		var staff Staff
		if e := o.tx.Select("email").Where("id=? AND status='active' AND email_verified", actor).Take(&staff).Error; e != nil {
			return nil, e
		}
		brand, e := o.a.Organization.GetBrand(ctx, o.tx, op.BrandID)
		if e != nil {
			return nil, e
		}
		settings, e := o.a.Mail.InTransaction(o.tx).SettingsForBrand(ctx, op.BrandID)
		if e != nil {
			return nil, e
		}
		if !settings.Available {
			return nil, mail.ErrUnavailable
		}
		o.remote = func() (gin.H, error) {
			call, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			if e := o.a.sendMailCheck(call, op, brand.Name, staff.Email, httpx.RequestLocale(o.c.Request), o.businessID); e != nil {
				return nil, &partnerError{Status: 400, Code: "mail_test_failed", Message: mailTestFailure(e)}
			}
			return gin.H{"message_id": o.businessID, "submission": "accepted", "delivery": "unknown", "status": "accepted"}, nil
		}
		return gin.H{}, nil
	}
	return nil, organization.ErrForbidden
}
