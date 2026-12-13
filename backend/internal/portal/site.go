package portal

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
)

// With a single hostname (local and preview), staff can select any of their
// assigned workspaces. On a storefront a staff session cannot reach another
// brand's operator by substituting a URL parameter.
func (a *Application) internalHostname(host string) bool {
	return a.Config.InternalHost != "" && strings.EqualFold(a.Config.InternalHost, host)
}
func (a *Application) recoveryHost(brandID string) bool {
	return brandID == a.Installation.BrandID || a.Config.InternalHost == "" && brandID == a.storefrontBrand()
}
func (a *Application) canEnterStaffBrand(site, target string) bool {
	return a.recoveryHost(site) || site == target
}
func (a *Application) staffAtBrand(ctx context.Context, staff, site string) bool {
	if a.recoveryHost(site) {
		return true
	}
	var ok bool
	return a.DB.WithContext(ctx).Raw(`SELECT EXISTS(SELECT 1 FROM organization_staff_memberships m
  JOIN organization_operators o ON o.id=m.operator_id WHERE m.staff_id=? AND m.status='active' AND o.brand_id=?)`, staff, site).Scan(&ok).Error == nil && ok
}

// Compatibility is limited to the configured first storefront. Never forward
// a customer's model key or a management credential to another HTTP host.
func (a *Application) allowLegacyChannel(c *gin.Context, site string) bool {
	return (a.Config.InternalHost == "" || a.Config.LegacyPartnerHost) && site == a.Retail.BrandID && a.officialHostname(bareHost(a.requestHost(c)))
}
