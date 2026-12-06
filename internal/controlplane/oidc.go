package controlplane

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// OIDCConfig describes the identity provider for single sign-on, such as
// Okta, Azure AD, Google Workspace or Keycloak.
type OIDCConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	// RedirectURL is this control plane's callback, for example
	// https://tarpit.example.com/v1/auth/oidc/callback.
	RedirectURL string
	// Label is shown on the dashboard's sign in button.
	Label string
}

// OIDC runs the sign-in flow with an identity provider.
type OIDC struct {
	label    string
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
}

// NewOIDC fetches the provider's discovery document and keys.
func NewOIDC(ctx context.Context, cfg OIDCConfig) (*OIDC, error) {
	if cfg.Issuer == "" || cfg.ClientID == "" || cfg.RedirectURL == "" {
		return nil, errors.New("oidc: issuer, client id and redirect url are required")
	}
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery: %w", err)
	}
	if cfg.Label == "" {
		cfg.Label = "Single sign-on"
	}
	return &OIDC{
		label: cfg.Label,
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.RedirectURL,
			Endpoint:     provider.Endpoint(),
			Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
	}, nil
}

// oidcCookie carries the login attempt's secrets between the redirect to
// the provider and the callback. It is short lived and HTTP only.
const oidcCookie = "tarpit_oidc"

type oidcFlow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"r"`
}

// oidcLogin sends the browser to the identity provider. It uses state,
// nonce and PKCE, so a stolen callback URL or code is useless on its own.
func (a *API) oidcLogin(w http.ResponseWriter, r *http.Request) {
	o := a.cfg.OIDC
	if o == nil {
		writeError(w, http.StatusNotFound, "single sign-on is not configured")
		return
	}
	state, err1 := newToken()
	nonce, err2 := newToken()
	if err := errors.Join(err1, err2); err != nil {
		a.internalError(w, "oidc login", err)
		return
	}
	flow := oidcFlow{State: state, Nonce: nonce, Verifier: oauth2.GenerateVerifier(), Next: safeNext(r.URL.Query().Get("next"))}
	raw, _ := json.Marshal(flow)
	// Lax cookies come back on the provider's top level redirect to our
	// callback, which is all this one needs.
	a.setCookie(w, oidcCookie, base64.RawURLEncoding.EncodeToString(raw), "/v1/auth/oidc/", 10*time.Minute)
	url := o.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(flow.Verifier))
	http.Redirect(w, r, url, http.StatusFound)
}

// oidcCallback finishes the flow, signs the user in and sends them back to
// the dashboard.
func (a *API) oidcCallback(w http.ResponseWriter, r *http.Request) {
	o := a.cfg.OIDC
	if o == nil {
		writeError(w, http.StatusNotFound, "single sign-on is not configured")
		return
	}
	fail := func(reason string, err error) {
		a.log.Warn("sso login failed", "reason", reason, "err", err)
		http.Redirect(w, r, "/login?error="+reason, http.StatusFound)
	}
	c, err := r.Cookie(oidcCookie)
	if err != nil {
		fail("expired", err)
		return
	}
	// The cookie is single use.
	a.setCookie(w, oidcCookie, "", "/v1/auth/oidc/", -1)
	var flow oidcFlow
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || json.Unmarshal(raw, &flow) != nil || flow.State == "" {
		fail("expired", err)
		return
	}
	if r.URL.Query().Get("state") != flow.State {
		fail("state", nil)
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		fail("provider", errors.New(e))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	tok, err := o.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		fail("exchange", err)
		return
	}
	rawID, ok := tok.Extra("id_token").(string)
	if !ok {
		fail("exchange", errors.New("no id_token in response"))
		return
	}
	idt, err := o.verifier.Verify(ctx, rawID)
	if err != nil {
		fail("token", err)
		return
	}
	if idt.Nonce != flow.Nonce {
		fail("token", errors.New("nonce mismatch"))
		return
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified *bool  `json:"email_verified"`
	}
	if err := idt.Claims(&claims); err != nil {
		fail("token", err)
		return
	}
	// Only a verified email may be matched to an invited user. Providers
	// that leave the claim out vouch for every address they issue.
	if claims.EmailVerified != nil && !*claims.EmailVerified {
		fail("unverified", nil)
		return
	}
	u, err := a.db.FindOrLinkOIDCUser(r.Context(), idt.Issuer+"|"+idt.Subject, claims.Email)
	if errors.Is(err, ErrNotFound) {
		fail("not-invited", nil)
		return
	}
	if err != nil {
		a.internalError(w, "oidc callback", err)
		return
	}
	if u.Disabled {
		fail("disabled", nil)
		return
	}
	if _, err := a.startSession(w, r, u.ID); err != nil {
		a.internalError(w, "oidc callback", err)
		return
	}
	http.Redirect(w, r, flow.Next, http.StatusFound)
}

// safeNext keeps post-login redirects on this site.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, `\`) {
		return "/"
	}
	return next
}
