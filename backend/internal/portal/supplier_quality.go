package portal

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

func (a *Application) supplierQuality(c *gin.Context) {
	// Same platform-only visibility as the supplier connection list. An OEM
	// report viewer cannot inspect routes shared by other businesses.
	if _, _, ok := a.staffScope(c, "providers"); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	report, err := a.Usage.SupplierQuality(ctx, c.DefaultQuery("period", "7d"))
	if err != nil {
		handleError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(http.StatusOK, report)
}
