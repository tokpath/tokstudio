package portal

import (
	"context"
	"net/url"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (a *Application) channelCustomerInvitation(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "customers")
	if !ok {
		return
	}
	if op.Kind != organization.Channel {
		fail(c, 404, "not_found", "此入口仅用于渠道客户邀请", false)
		return
	}
	out, err := a.channelInviteInfo(c.Request.Context(), op, actor)
	if err != nil {
		handleError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(200, out)
}
func (a *Application) channelInviteInfo(ctx context.Context, op organization.Operator, actor string) (gin.H, error) {

	code, enabled, err := a.Organization.ChannelInvite(ctx, nil, actor, op.ID)
	if err != nil {
		return nil, err
	}
	brand, err := a.Organization.GetBrand(ctx, nil, op.BrandID)
	if err != nil {
		return nil, err
	}
	link := ""
	if endpoint := a.brandAPIEndpoint(ctx, op.BrandID); endpoint != "" {
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, err
		}
		u.Path, u.RawPath, u.RawQuery, u.Fragment = "/register", "", url.Values{"invite": {code}}.Encode(), ""
		link = u.String()
	}
	registrationOpen := false
	if enabled && link != "" {
		err := a.Organization.RequireBusiness(ctx, nil, op.ID, organization.Registration)
		if err != nil && !businessUnavailable(err) {
			return nil, err
		}
		registrationOpen = err == nil
	}
	return gin.H{"invite_code": code, "invite_url": link, "brand_name": brand.Name, "enabled": enabled, "registration_open": registrationOpen}, nil
}
