package portal

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
	"gorm.io/gorm"
)

func (a *Application) brandDTO(ctx context.Context, b organization.Brand) gin.H {
	theme, e := a.Branding.ResolveTheme(ctx, nil, b.ID, "")
	if e != nil {
		return gin.H{"id": b.ID, "name": b.Name, "api_base_url": a.brandAPIEndpoint(ctx, b.ID), "theme": gin.H{}}
	}
	return gin.H{"id": b.ID, "name": b.Name, "api_base_url": a.brandAPIEndpoint(ctx, b.ID), "theme": theme.Theme}
}
func operatorIdentityDTO(op organization.Operator) gin.H {
	return gin.H{"id": op.ID, "name": op.Name, "kind": op.Kind, "brand_id": op.BrandID, "legal_name": op.LegalName, "lifecycle": op.Lifecycle}
}
func (a *Application) operatorDTO(ctx context.Context, op organization.Operator) gin.H {
	result := operatorIdentityDTO(op)
	result["partner_api"] = op.Kind == organization.Channel && op.ParentOperatorID != nil && *op.ParentOperatorID == a.Installation.OperatorID
	theme, e := a.Branding.ResolveTheme(ctx, nil, op.BrandID, channelThemeID(op))
	if e == nil {
		result["theme"] = theme.Theme
	}
	return result
}
func (a *Application) sessionResponse(c *gin.Context) {
	id := subject(c)
	if id == nil {
		c.JSON(200, gin.H{"kind": "anonymous"})
		return
	}
	ctx := c.Request.Context()
	if id.Session.Kind == "customer" {
		b, e := a.Organization.GetBrand(ctx, nil, id.Customer.Customer.BrandID)
		if e != nil {
			handleError(c, e)
			return
		}
		op, e := a.Organization.GetOperator(ctx, nil, id.Customer.Ownership.OperatorID)
		if e != nil {
			handleError(c, e)
			return
		}
		email, e := a.Organization.CustomerEmail(ctx, nil, id.Customer.Customer.ID)
		if e != nil {
			handleError(c, e)
			return
		}
		c.JSON(200, gin.H{"kind": "customer", "customer": gin.H{"id": id.Customer.Customer.ID, "email": email, "display_name": id.Customer.Customer.DisplayName, "locale": id.Customer.Customer.DisplayLocale}, "brand": a.brandDTO(ctx, b), "operator": a.operatorDTO(ctx, op), "csrf_token": a.csrf(id.Token, id.Session.BrandID)})
		return
	}
	workspaces, e := a.Organization.MembershipsForStaff(ctx, nil, id.Staff.ID)
	if e != nil {
		handleError(c, e)
		return
	}
	items := []any{}
	for _, ws := range workspaces {
		if !a.canEnterStaffBrand(brand(c).ID, ws.Operator.BrandID) {
			continue
		}
		transition, err := a.operatorTransition(ctx, ws.Operator)
		if err != nil {
			handleError(c, err)
			return
		}
		operator := a.operatorDTO(ctx, ws.Operator)
		operator["operation_api"] = a.operationHost(c) && ws.Membership.Role == "owner"
		items = append(items, gin.H{"operator": operator, "transition": transition, "permissions": navigationPermissions(ws.Permissions, ws.Operator.Kind)})
	}
	c.JSON(200, gin.H{"kind": "staff", "staff": gin.H{"id": id.Staff.ID, "email": id.Staff.Email, "display_name": id.Staff.DisplayName, "locale": id.Staff.DisplayLocale}, "workspaces": items, "requires_password_change": id.Staff.MustChangePassword, "csrf_token": a.csrf(id.Token, id.Session.BrandID)})
}

// setDisplayLocale uses the authenticated principal only. An assignment is
// idempotent and does not invalidate sessions or write a business ledger entry.
func (a *Application) setDisplayLocale(c *gin.Context) {
	var in struct {
		Locale string `json:"locale"`
	}
	if !body(c, &in) {
		return
	}
	switch in.Locale {
	case "zh", "en", "ja", "ru", "hi", "ms", "th":
	default:
		fail(c, 400, "invalid_input", "请求内容格式错误", false)
		return
	}
	id := subject(c)
	table, account := "portal_staff", id.Staff.ID
	if id.Session.Kind == "customer" {
		table, account = "organization_customers", id.Customer.Customer.ID
	}
	if err := a.DB.WithContext(c.Request.Context()).Table(table).Where("id=? AND display_locale<>?", account, in.Locale).UpdateColumn("display_locale", in.Locale).Error; err != nil {
		handleError(c, err)
		return
	}
	c.JSON(200, in)
}

func navigationPermissions(domain []string, kind organization.OperatorKind) []string {
	out := append([]string{}, domain...)
	allowed := map[string]bool{}
	for _, permission := range domain {
		allowed[permission] = true
		if permission == "*" {
			return []string{"*"}
		}
	}
	resources := []string{"overview", "customers", "orders", "payments", "pricing", "gifts", "marketing", "commissions", "ledger", "withdrawals", "invoices", "reports", "exports", "operators", "contracts", "procurement", "procurement-invoices", "takeovers", "exits", "branding", "domains", "channel-themes", "staff", "restrictions", "notifications", "business-status", "providers", "catalog", "routes", "requests", "jobs", "mail", "bifrost", "supplier-costs", "calls"}
	for _, resource := range resources {
		if resource == "mail" && kind == organization.Channel || resource == "procurement-invoices" && kind == organization.Platform {
			continue
		}
		if resource == "notifications" {
			out = append(out, "notifications.read")
			continue
		}

		if allowed[permissionFor(resource)] || resource == "overview" && allowed["reports.summary"] || (resource == "orders" || resource == "procurement" || resource == "calls") && allowed["payments.manage"] || resource == "takeovers" && allowed["ledger.read"] {
			out = append(out, resource+".read")
		}
	}
	return out
}
func (a *Application) throttle(ctx context.Context, scope string) error {
	return a.limitAuth(ctx, []string{scope}, 20)
}
func (a *Application) login(c *gin.Context) {
	var in struct{ Kind, Email, Password string }
	if !body(c, &in) {
		return
	}
	if _, ok := key(c); !ok {
		return
	}
	ctx := c.Request.Context()
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if err := a.throttle(ctx, "login:"+c.ClientIP()+":"+email); err != nil {
		handleError(c, err)
		return
	}
	if a.Config.Casdoor.enabled() || a.internalHostname(bareHost(a.requestHost(c))) {
		in.Kind = "staff"
	}
	if in.Kind == "" {
		var candidate Staff
		staffErr := a.DB.WithContext(ctx).First(&candidate, "email=? AND status='active'", email).Error
		if staffErr != nil && !errors.Is(staffErr, gorm.ErrRecordNotFound) {
			handleError(c, staffErr)
			return
		}
		staffMatch := staffErr == nil && organization.CheckPassword(candidate.PasswordHash, in.Password) && a.staffAtBrand(ctx, candidate.ID, brand(c).ID)
		_, customerErr := a.Organization.AuthenticateCredentials(ctx, nil, brand(c).ID, email, in.Password)
		if customerErr != nil && !errors.Is(customerErr, organization.ErrInvalidCredentials) && !errors.Is(customerErr, organization.ErrBusinessClosed) && !errors.Is(customerErr, organization.ErrFrozen) {
			handleError(c, customerErr)
			return
		}
		customerMatch := customerErr == nil
		if staffMatch && customerMatch {
			c.JSON(200, gin.H{"kind": "workspace_choice", "choices": []string{"customer", "staff"}})
			return
		}
		if staffMatch {
			in.Kind = "staff"
		} else if customerMatch {
			in.Kind = "customer"
		}
	}
	var id identity
	now := time.Now().UTC()
	var e error
	if in.Kind == "customer" {
		var result organization.LoginResult
		result, e = a.Organization.Login(ctx, nil, brand(c).ID, email, in.Password)
		if e == nil {
			id.Customer = result.Principal
			id.Token = result.AccessToken
			id.Session = browserSession{TokenHash: pc.HashToken(id.Token), Kind: "customer", BrandID: brand(c).ID, SubjectID: result.Principal.Customer.ID, CredentialVersion: result.Principal.CredentialVersion, ExpiresAt: result.ExpiresAt, CreatedAt: now}
		}
	} else if in.Kind == "staff" {
		e = a.DB.WithContext(ctx).First(&id.Staff, "email=? AND status='active'", email).Error
		if e == nil && (!organization.CheckPassword(id.Staff.PasswordHash, in.Password) || !a.staffAtBrand(ctx, id.Staff.ID, brand(c).ID)) {
			e = organization.ErrInvalidCredentials
		}
		if e == nil && a.Config.Casdoor.enabled() {
			if id.Staff.MustChangePassword || !a.emergencyOwner(c, id.Staff.ID) {
				e = organization.ErrForbidden
			}
		}
		if e == nil {
			id.Token, e = pc.RandomToken("ths_")
			id.Session = browserSession{TokenHash: pc.HashToken(id.Token), Kind: "staff", BrandID: brand(c).ID, SubjectID: id.Staff.ID, CredentialVersion: id.Staff.Version, ExpiresAt: now.Add(12 * time.Hour), CreatedAt: now}
			if a.Config.Casdoor.enabled() {
				id.Session.AuthSource = "emergency"
				id.Session.ExpiresAt = a.Config.Casdoor.EmergencyUntil
			}
		}
	} else {
		e = organization.ErrInvalidCredentials
	}
	if e != nil {
		fail(c, 401, "invalid_credentials", "邮箱或密码错误，或此身份不可用", false)
		return
	}
	if e = a.DB.WithContext(ctx).Create(&id.Session).Error; e != nil {
		handleError(c, e)
		return
	}
	a.setCookie(c, id.Token, id.Session.ExpiresAt)
	c.Set("identity", &id)
	a.sessionResponse(c)
}
func (a *Application) logout(c *gin.Context) {
	id := subject(c)
	if id == nil {
		a.originGuard(c)
		if c.IsAborted() {
			return
		}
		if _, ok := key(c); !ok {
			return
		}
		a.clearCasdoorCookies(c)
		a.setCookie(c, "", time.Now().Add(-time.Hour))
		c.JSON(200, commandResult("session", "logged_out"))
		return
	}
	if !a.authorizeBrowserCommand(c) {
		return
	}
	e := a.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if id.Session.Kind == "customer" {
			if err := a.Organization.Logout(c.Request.Context(), tx, id.Token); err != nil {
				return err
			}
		}
		return tx.Delete(&browserSession{}, "token_hash=?", id.Session.TokenHash).Error
	})
	if e != nil {
		handleError(c, e)
		return
	}
	a.clearCasdoorCookies(c)
	a.setCookie(c, "", time.Now().Add(-time.Hour))
	c.JSON(200, commandResult("session", "logged_out"))
}

type challenge struct {
	ID, IntentID, BrandID, Kind, DisplayName, ProofHash string
	ExpiresAt                                           time.Time
	CompletedAt                                         *time.Time
	CreatedAt                                           time.Time
}

func (challenge) TableName() string { return "portal_challenges" }

type queuedMessage struct {
	ID, SubjectID, Ciphertext, Status string
	DeliveredAt                       *time.Time
	ExpiresAt, CreatedAt              time.Time
}

func (queuedMessage) TableName() string { return "portal_messages" }
func (a *Application) queueEmailChange(tx *gorm.DB, c *gin.Context, ch organization.VerificationChallenge) error {
	proof, e := pc.RandomToken("verify_")
	if e != nil {
		return e
	}
	now := time.Now().UTC()
	record := challenge{ID: uuid.NewString(), IntentID: ch.Intent.ID, BrandID: ch.Intent.BrandID, Kind: "email_change", ProofHash: pc.HashToken(proof), ExpiresAt: ch.Intent.ExpiresAt, CreatedAt: now}
	if e = tx.Create(&record).Error; e != nil {
		return e
	}
	// The opaque browser token carries only this portal challenge and its proof;
	// organization verification material is encrypted exclusively in the mailbox.
	token := record.ID + "." + proof + "." + ch.VerificationToken
	scheme := "https"
	if !a.Config.IsProduction() && c.Request.TLS == nil {
		scheme = "http"
	}
	link := scheme + "://" + a.requestHost(c) + "/verify-email?token=" + url.QueryEscape(token)
	locale := httpx.RequestLocale(c.Request)
	title := httpx.LocalizedText(locale, "验证新的邮箱地址")
	message := mail.Message{ID: uuid.NewString(), To: ch.Intent.Email, BrandID: ch.Intent.BrandID, Brand: brand(c).Name, Subject: title, Text: title + ":\n" + link + httpx.LocalizedText(locale, "\n链接过期后请重新发起。若非本人操作，请忽略。")}
	return a.enqueueMail(tx, record.ID, "verification", ch.Intent.ExpiresAt, message)
}

func (a *Application) enqueueMail(tx *gorm.DB, subjectID, kind string, expiresAt time.Time, message mail.Message) error {
	raw, _ := json.Marshal(message)
	if e := a.writeTemporarySecret(tx.Statement.Context, a.temporaryKey("portal-mail", message.ID), string(raw), expiresAt); e != nil {
		return e
	}
	msg := queuedMessage{ID: message.ID, SubjectID: subjectID, Status: "pending", ExpiresAt: expiresAt, CreatedAt: time.Now().UTC()}
	if e := tx.Create(&msg).Error; e != nil {
		return e
	}
	payload, _ := json.Marshal(map[string]string{"message_id": msg.ID})
	_, e := a.Jobs.EnqueueTx(tx, jobs.Input{Queue: "portal-mail", Kind: kind, BusinessKey: msg.ID, Payload: payload, MaxAttempts: 12})
	return e
}
func (a *Application) verifiedChallenge(c *gin.Context, tx *gorm.DB, token, kind string) (challenge, string, error) {
	var ch challenge
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ch, "", organization.ErrInvalidVerification
	}
	q := tx.Where("id=? AND brand_id=? AND expires_at>?", parts[0], brand(c).ID, time.Now())
	if kind != "" {
		q = q.Where("kind=?", kind)
	}
	e := q.Take(&ch).Error
	if e != nil || ch.ProofHash != pc.HashToken(parts[1]) {
		return ch, "", organization.ErrInvalidVerification
	}
	return ch, parts[2], nil
}

// Google and partner registrations have no earlier email challenge. Reserve
// rewards for the final owner and inviter inside the new customer's transaction.
func (a *Application) rewardImmediateRegistration(ctx context.Context, tx *gorm.DB, created organization.RegistrationResult) error {
	intent := organization.RegistrationIntent{
		ID: created.Ownership.EvidenceReference, BrandID: created.Customer.BrandID,
		OperatorID: created.Ownership.OperatorID, InviterID: created.InviterID,
		Purpose: "registration", Status: "verified", ExpiresAt: created.Customer.RegisteredAt.Add(30 * time.Minute),
	}
	if _, err := a.Incentives.PrepareRegistrationPromise(ctx, tx, intent); err != nil {
		return err
	}
	return a.Incentives.OnRegistered(ctx, tx, created)
}

func (a *Application) verify(c *gin.Context) {
	var in verificationInput
	if !body(c, &in) {
		return
	}
	var input any = in
	if in.Token != "" && in.RegistrationID == "" && in.Code == "" && in.registrationConfirmation == (registrationConfirmation{}) {
		input = struct{ Token string }{Token: in.Token}
	}
	var verified emailVerification
	var used emailVerificationCode
	raw, e := a.command(c, "verify:"+brand(c).ID, input, func(tx *gorm.DB) (any, error) {
		if in.Token == "" {
			customer, err := a.completeRegistrationCode(c, tx, in, &verified, &used)
			if err != nil {
				return nil, err
			}
			return commandResult(customer, "verified"), nil
		}
		if in.RegistrationID != "" || in.Code != "" || in.registrationConfirmation != (registrationConfirmation{}) {
			return nil, organization.ErrInvalidInput
		}
		ch, proof, e := a.verifiedChallenge(c, tx, in.Token, "")
		if e != nil {
			return nil, e
		}
		if ch.Kind == "email_change" {
			if _, e = a.Organization.VerifyEmail(c.Request.Context(), tx, ch.IntentID, proof); e != nil {
				return nil, e
			}
			if e = a.Organization.CompleteEmailChange(c.Request.Context(), tx, ch.IntentID, proof); e != nil {
				return nil, e
			}
			return commandResult(ch.ID, "email_changed"), nil
		}
		if ch.Kind != "registration" {
			return nil, organization.ErrInvalidVerification
		}
		if _, e = a.Organization.VerifyRegistration(c.Request.Context(), tx, ch.IntentID, proof); e != nil {
			return nil, e
		}
		result, e := a.Organization.CompleteRegistration(c.Request.Context(), tx, organization.CompleteRegistrationInput{IntentID: ch.IntentID, VerificationToken: proof, DisplayName: ch.DisplayName}, a.Incentives)
		if e != nil {
			return nil, e
		}
		if e = tx.Model(&challenge{}).Where("id=?", ch.ID).Update("completed_at", time.Now()).Error; e != nil {
			return nil, e
		}
		return commandResult(result.Customer.ID, "verified"), nil
	})
	if e == nil {
		a.consumeVerificationCode(c.Request.Context(), verified, used)
	}
	verificationCompleted(c, raw, e)
}
func (a *Application) passwordResetComplete(c *gin.Context) {
	var in struct {
		Token    string `json:"token,omitempty"`
		ID       string `json:"id,omitempty"`
		Code     string `json:"code,omitempty"`
		Password string `json:"password"`
	}
	if !body(c, &in) {
		return
	}
	var input any = in
	if in.Token != "" && in.ID == "" && in.Code == "" {
		input = struct{ Token, Password string }{Token: in.Token, Password: in.Password}
	}
	var verified emailVerification
	var used emailVerificationCode
	raw, e := a.command(c, "password-complete:"+brand(c).ID, input, func(tx *gorm.DB) (any, error) {
		if in.Token == "" {
			return a.completePasswordResetCode(c, tx, in.ID, in.Code, in.Password, input, &verified, &used)
		}
		if in.ID != "" || in.Code != "" {
			return nil, organization.ErrInvalidInput
		}
		ch, proof, e := a.verifiedChallenge(c, tx, in.Token, "")
		if e != nil {
			return nil, e
		}
		if ch.Kind == "staff_password_reset" {
			if !a.recoveryHost(ch.BrandID) {
				return nil, organization.ErrInvalidVerification
			}
			if e = a.completeStaffPasswordReset(tx, ch, in.Password); e != nil {
				return nil, e
			}
			return commandResult(ch.ID, "password_reset"), nil
		}
		if ch.Kind != "password_reset" {
			return nil, organization.ErrInvalidVerification
		}
		if _, e = a.Organization.VerifyEmail(c.Request.Context(), tx, ch.IntentID, proof); e != nil {
			return nil, e
		}
		if e = a.Organization.CompletePasswordReset(c.Request.Context(), tx, ch.IntentID, proof, in.Password); e != nil {
			return nil, e
		}
		return commandResult(ch.ID, "password_changed"), nil
	})
	if e == nil {
		a.consumeVerificationCode(c.Request.Context(), verified, used)
	}
	verificationCompleted(c, raw, e)
}

// RunMailJobs performs network delivery outside the claim/completion transaction.
// A crash after SMTP acceptance can resend the same stable Message-ID.
func (a *Application) RunMailJobs(ctx context.Context, owner string, limit int) error {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	for i := 0; i < limit; i++ {
		rows, e := a.Jobs.Claim(ctx, "portal-mail", owner, 30*time.Second, 1)
		if e != nil {
			return e
		}
		if len(rows) == 0 {
			return nil
		}
		for _, job := range rows {
			var payload portalMailPayload
			var msg queuedMessage
			var message mail.Message
			e = json.Unmarshal(job.Payload, &payload)
			if e == nil && payload.VerificationID != "" {
				if e = a.runVerificationMail(ctx, owner, job, payload); e != nil && !errors.Is(e, jobs.ErrLeaseLost) {
					return e
				}
				continue
			}
			if e == nil {
				e = a.DB.WithContext(ctx).First(&msg, "id=?", payload.MessageID).Error
			}
			deliver := e == nil && msg.Status == "pending" && msg.ExpiresAt.After(time.Now())
			if deliver {
				var plain string
				if msg.Ciphertext != "" {
					// Already queued messages issued before the temporary store migration.
					plain, e = pc.Open(a.Config.AppKey, msg.Ciphertext)
				} else {
					var found bool
					plain, found, e = a.readTemporarySecret(ctx, a.temporaryKey("portal-mail", msg.ID))
					if e == nil && !found {
						e = errTemporaryUnavailable
					}
				}
				if e == nil {
					e = json.Unmarshal([]byte(plain), &message)
				}
				if e == nil {
					mailCtx, cancel := context.WithDeadline(ctx, msg.ExpiresAt)
					e = a.Mail.Send(mailCtx, message)
					cancel()
				}
			}
			if e != nil && (msg.ExpiresAt.IsZero() || msg.ExpiresAt.After(time.Now())) {
				_ = a.Jobs.Fail(ctx, job.ID, owner, job.Fence, "mail delivery unavailable")
				continue
			}
			outcome := map[string]any{"status": "expired", "ciphertext": ""}
			if deliver && e == nil {
				outcome["status"], outcome["delivered_at"] = "accepted", time.Now().UTC()
			}
			e = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				if e := a.Jobs.CompleteTx(tx, job.ID, owner, job.Fence); e != nil {
					return e
				}
				return tx.Model(&queuedMessage{}).Where("id=? AND status='pending'", msg.ID).Updates(outcome).Error
			})
			if e != nil {
				return e
			}
			a.deleteTemporary(ctx, a.temporaryKey("portal-mail", msg.ID))
		}
	}
	return nil
}
