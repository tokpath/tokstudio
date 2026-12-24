package portal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"golang.org/x/oauth2"
)

type CasdoorConfig struct {
	Issuer, ClientID, Secret string
	EmergencyUntil           time.Time
}

func (cfg CasdoorConfig) enabled() bool { return cfg.Issuer != "" }

func (a *Application) emergencyAllowed(c *gin.Context) bool {
	return a.Config.Casdoor.enabled() && time.Now().Before(a.Config.Casdoor.EmergencyUntil) && a.staffCredentialHost(c)
}

// Legacy staff credentials must never be requested on a tenant-controlled domain.
func (a *Application) staffCredentialHost(c *gin.Context) bool {
	host := bareHost(a.requestHost(c))
	return a.recoveryHost(brand(c).ID) && (a.internalHostname(host) ||
		a.Config.InternalHost == "" && a.officialHostname(host))
}

func (a *Application) emergencyOwner(c *gin.Context, staffID string) bool {
	if !a.emergencyAllowed(c) || staffID != a.Installation.OwnerStaffID {
		return false
	}
	var owner bool
	err := a.DB.WithContext(c.Request.Context()).Raw("SELECT EXISTS(SELECT 1 FROM organization_staff_memberships WHERE staff_id=? AND operator_id=? AND status='active' AND role='owner')", staffID, a.Installation.OperatorID).Scan(&owner).Error
	return err == nil && owner
}

func (a *Application) authRouteAllowed(c *gin.Context) bool {
	path := c.FullPath()
	enabled := a.Config.Casdoor.enabled()
	if strings.HasPrefix(path, "/v1/auth/casdoor/") {
		return enabled
	}
	if !enabled {
		return true
	}
	switch path {
	case "/v1/me/account/email-changes":
		return false
	case "/v1/auth/login":
		return a.emergencyAllowed(c)
	case "/v1/auth/me", "/v1/auth/logout", "/v1/auth/locale":
		return true
	}
	return !strings.HasPrefix(path, "/v1/auth/")
}

type casdoorFlow struct {
	Origin, BrandID, Kind, Browser, Verifier, Nonce, Invitation, InviteCode, Next, Subject string
	Account                                                                                string // Display only. Only the verified issuer and subject establish an identity.
}

func (a *Application) casdoorClient() oauth2.Config {
	cfg := a.Config.Casdoor
	return oauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.Secret,
		Endpoint:    oauth2.Endpoint{AuthURL: cfg.Issuer + "/login/oauth/authorize", TokenURL: cfg.Issuer + "/api/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams},
		RedirectURL: strings.TrimRight(a.Config.WebOrigin, "/") + "/api/v1/auth/casdoor/callback",
		Scopes:      []string{"openid", "profile"}}
}

func (a *Application) casdoorCookie(c *gin.Context, purpose string) *http.Cookie {
	secure := a.Config.IsProduction() || c.Request.TLS != nil
	name := "tokstudio_" + purpose
	if secure {
		name = "__Host-" + name
	}
	return &http.Cookie{Name: name, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: 600}
}

func (a *Application) casdoorKey(purpose, ref string) string {
	cfg := a.Config.Casdoor
	return a.temporaryKey("casdoor", purpose, pc.HashToken(cfg.Issuer+"\x00"+cfg.ClientID+"\x00"+ref))
}

func (a *Application) clearCasdoorCookies(c *gin.Context) {
	if !a.Config.Casdoor.enabled() {
		return
	}
	for _, purpose := range []string{"signup", "state"} {
		cookie := a.casdoorCookie(c, purpose)
		if ref, _ := c.Cookie(cookie.Name); ref != "" {
			if purpose == "signup" {
				a.deleteTemporary(c.Request.Context(), a.casdoorKey(purpose, ref))
			}
			cookie.MaxAge = -1
			http.SetCookie(c.Writer, cookie)
		}
	}
}

func (a *Application) casdoorOrigin(c *gin.Context) string {
	scheme := "https://"
	if !a.Config.IsProduction() && c.Request.TLS == nil {
		scheme = "http://"
	}
	host := a.requestHost(c)
	u, err := url.Parse(scheme + host)
	if err != nil || u.User != nil || u.Host != host || u.Hostname() == "" || (a.Config.IsProduction() && u.Port() != "") {
		return ""
	}
	return scheme + host
}

func (a *Application) saveCasdoor(ctx context.Context, purpose string, flow casdoorFlow, ttl time.Duration) (string, error) {
	ref, err := pc.RandomToken("oidc_")
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(flow)
	if err != nil {
		return "", err
	}
	return ref, a.writeTemporarySecret(ctx, a.casdoorKey(purpose, ref), string(raw), time.Now().Add(ttl))
}

// GETDEL prevents two concurrent callbacks from consuming the same transaction.
func (a *Application) takeCasdoor(ctx context.Context, purpose, ref string) (casdoorFlow, error) {
	var flow casdoorFlow
	if ref == "" || len(ref) > 256 || a.Redis == nil {
		return flow, organization.ErrInvalidVerification
	}
	raw, err := a.Redis.GetDel(ctx, a.casdoorKey(purpose, ref)).Bytes()
	if errors.Is(err, redis.Nil) {
		return flow, organization.ErrInvalidVerification
	}
	var sealed string
	if err != nil || json.Unmarshal(raw, &sealed) != nil {
		return flow, errTemporaryUnavailable
	}
	value, err := pc.Open(a.Config.AppKey, sealed)
	if err != nil || json.Unmarshal([]byte(value), &flow) != nil {
		return flow, organization.ErrInvalidVerification
	}
	return flow, nil
}

func (a *Application) casdoorStart(c *gin.Context) {
	var in struct {
		Kind       string `json:"kind"`
		Invitation string `json:"invitation"`
		InviteCode string `json:"invite_code"`
		Next       string `json:"next"`
	}
	if !body(c, &in) {
		return
	}
	if _, ok := key(c); !ok {
		return
	}
	ctx := c.Request.Context()
	if err := a.throttle(ctx, "casdoor:"+c.ClientIP()); err != nil {
		handleError(c, err)
		return
	}
	origin := a.casdoorOrigin(c)
	if origin == "" || len(in.Invitation) > 2048 || len(in.InviteCode) > 64 || len(in.Next) > 2048 ||
		(in.Kind != "customer" && in.Kind != "staff") || (in.Kind == "customer" && (a.internalHostname(bareHost(a.requestHost(c))) || in.Invitation != "")) {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	cookie := a.casdoorCookie(c, "state")
	cookie.Value = oauth2.GenerateVerifier()
	flow := casdoorFlow{Origin: origin, BrandID: brand(c).ID, Kind: in.Kind, Browser: pc.HashToken(cookie.Value),
		Nonce: oauth2.GenerateVerifier(), Verifier: oauth2.GenerateVerifier(), Invitation: in.Invitation, InviteCode: in.InviteCode, Next: safeCustomerNext(in.Next)}
	if in.Kind == "staff" && strings.HasPrefix(in.Next, "/manage/") {
		flow.Next = in.Next
	}
	state, err := a.saveCasdoor(ctx, "state", flow, 10*time.Minute)
	if err != nil {
		handleError(c, err)
		return
	}
	a.clearCasdoorCookies(c)
	http.SetCookie(c.Writer, cookie)
	client := a.casdoorClient()
	c.JSON(200, gin.H{"url": client.AuthCodeURL(state, oidc.Nonce(flow.Nonce), oauth2.S256ChallengeOption(flow.Verifier))})
}

func (a *Application) casdoorExchange(ctx context.Context, flow *casdoorFlow, code string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	ctx = oidc.ClientContext(ctx, &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
	client := a.casdoorClient()
	tokens, err := client.Exchange(ctx, code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		return "", err
	}
	raw, _ := tokens.Extra("id_token").(string)
	issuer := a.Config.Casdoor.Issuer
	verifier := oidc.NewVerifier(issuer, oidc.NewRemoteKeySet(ctx, issuer+"/.well-known/jwks"), &oidc.Config{ClientID: client.ClientID})
	id, err := verifier.Verify(ctx, raw)
	if err != nil || id.Nonce != flow.Nonce || flow.Nonce == "" || strings.TrimSpace(id.Subject) == "" || len(id.Subject) > 255 {
		return "", organization.ErrInvalidCredentials
	}
	var claims struct {
		AuthorizedParty string `json:"azp"`
	}
	if id.Claims(&claims) != nil || ((len(id.Audience) > 1 || claims.AuthorizedParty != "") && claims.AuthorizedParty != client.ClientID) {
		return "", organization.ErrInvalidCredentials
	}
	if flow.Kind == "staff" && flow.Invitation == "" {
		var profile struct {
			Email    string `json:"email"`
			Username string `json:"preferred_username"`
			Name     string `json:"name"`
		}
		if id.Claims(&profile) == nil {
			for _, label := range []string{profile.Email, profile.Username, profile.Name} {
				if label = strings.TrimSpace(label); label != "" && len(label) <= 254 {
					flow.Account = label
					break
				}
			}
		}
	}
	return id.Subject, nil
}

// Only the fixed, registered callback exchanges codes. The original brand
// receives a short-lived, browser-bound ticket, never the provider's tokens.
func (a *Application) casdoorCallback(c *gin.Context) {
	c.Header("Referrer-Policy", "no-referrer")
	ctx := c.Request.Context()
	if a.casdoorOrigin(c) != strings.TrimRight(a.Config.WebOrigin, "/") {
		handleError(c, organization.ErrForbidden)
		return
	}
	flow, err := a.takeCasdoor(ctx, "state", c.Query("state"))
	if err != nil {
		c.Redirect(303, "/login?casdoor=failed")
		return
	}
	failed := flow.Origin + "/login?casdoor=failed"
	if c.Query("code") == "" || c.Query("error") != "" {
		c.Redirect(303, failed)
		return
	}
	flow.Subject, err = a.casdoorExchange(ctx, &flow, c.Query("code"))
	if err != nil {
		c.Redirect(303, failed)
		return
	}
	flow.Nonce, flow.Verifier = "", ""
	ticket, err := a.saveCasdoor(ctx, "return", flow, time.Minute)
	if err != nil {
		c.Redirect(303, failed)
		return
	}
	c.Redirect(303, flow.Origin+"/api/v1/auth/casdoor/finish?ticket="+url.QueryEscape(ticket))
}

func (a *Application) casdoorFinish(c *gin.Context) {
	c.Header("Referrer-Policy", "no-referrer")
	ctx := c.Request.Context()
	cookie := a.casdoorCookie(c, "state")
	binding, _ := c.Cookie(cookie.Name)
	flow, err := a.takeCasdoor(ctx, "return", c.Query("ticket"))
	if err != nil || binding == "" || flow.Browser != pc.HashToken(binding) || flow.Origin != a.casdoorOrigin(c) || flow.BrandID != brand(c).ID || flow.Subject == "" {
		c.Redirect(303, "/login?casdoor=failed")
		return
	}
	cookie.MaxAge = -1
	http.SetCookie(c.Writer, cookie)
	dest, err := a.casdoorLogin(c, flow)
	if err != nil {
		c.Redirect(303, "/login?casdoor=failed")
		return
	}
	c.Redirect(303, dest)
}
