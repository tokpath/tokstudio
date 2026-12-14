package portal

import (
	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func promotionFunctionOperation(base, customer string) operation {
	return operation{Name: "function", Label: "管理推广功能", Method: "POST", Path: base, Permission: "marketing.manage", Fields: []field{

		defaultField("customer_id", "当前客户", "hidden", customer),
		selectField("status", "后续分佣", "active|正常应计", "suspended|暂停应计（可恢复）", "terminated|永久停止（不可恢复）"),
		defaultField("release_blocked", "暂缓佣金使用", "boolean", false),
		f("evidence", "处理说明", "textarea"),
	}, Description: "暂停或永久停止才会阻止后续分佣。", Confirmation: "已取得的资格、佣金和邀请关系保留。永久停止后不能恢复。"}
}

func grantKOLQualificationOperation(base, customer string) operation {
	return operation{
		Name:         "grant_kol",
		Label:        "授予 KOL 资格",
		Method:       "POST",
		Path:         base + "/customers/" + customer + "/kol-qualification",
		Permission:   "marketing.manage",
		Fields:       []field{f("evidence", "授予原因", "textarea")},
		Description:  "客户可免消费门槛取得 KOL 资格。系统会记录授予原因、操作人和生效时间。",
		Confirmation: "确认授予当前客户 KOL 资格？资格立即生效，仅适用于之后的消费，并遵守当前推广功能状态。",
	}
}

func (a *Application) grantCustomerKOLQualification(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "marketing")
	if !ok || !validContextID(c) {
		return
	}
	if op.Kind == organization.Platform {
		handleError(c, organization.ErrForbidden)
		return
	}
	var input struct {
		Evidence string `json:"evidence"`
	}
	if !body(c, &input) {
		return
	}
	ctx, customer := c.Request.Context(), c.Param("id")
	// Check current ownership even when an idempotency key replays a result.
	owner, err := a.Organization.CurrentOwnership(ctx, nil, customer)
	if err != nil {
		handleError(c, err)
		return
	}
	if owner.OperatorID != op.ID {
		handleError(c, organization.ErrForbidden)
		return
	}
	scope := "operator:" + op.ID + ":grant-kol:" + actor + ":" + customer
	raw, err := a.command(c, scope, input, func(tx *gorm.DB) (any, error) {
		_, err := a.Incentives.GrantQualification(ctx, tx, actor, op.ID, customer, input.Evidence)
		return commandResult(customer, "qualified"), err
	})
	jsonResponse(c, raw, err)
}
