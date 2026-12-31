package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"niceshoply/api/internal/extension/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// AuthorizeInput OAuth 安装授权输入（管理员批准）。
type AuthorizeInput struct {
	PluginID            string
	RedirectURI         string
	Scope               string
	State               string
	CodeChallenge       string
	CodeChallengeMethod string
	ActorID             string
	RequestID           string
	IP                  string
}

// AuthorizeResult 授权结果。
type AuthorizeResult struct {
	Code       string
	RedirectTo string
	ExpiresIn  int
}

// Authorize 为某插件生成一次性授权码（仅存 SHA-256 hash，TTL 5 分钟）。
// 请求 scope 必须 ⊆ installation.granted_capabilities 且 ⊆ Manifest capabilities。
func (s *Service) Authorize(ctx context.Context, in AuthorizeInput) (*AuthorizeResult, error) {
	tenantID := tenant.FromContext(ctx)
	var errs []domain.FieldError
	add := func(field, reason string) {
		errs = append(errs, domain.FieldError{Field: field, Reason: reason})
	}
	if !domain.PluginIDPattern.MatchString(in.PluginID) {
		if strings.TrimSpace(in.PluginID) == "" {
			add("plugin_id", "required")
		} else {
			add("plugin_id", "must be a reverse-domain lowercase identifier")
		}
	}
	if err := domain.ValidateRedirectURI(in.RedirectURI); err != nil {
		add("redirect_uri", err.Error())
	}
	scopes := domain.ParseScopes(in.Scope)
	if len(scopes) == 0 {
		add("scope", "must contain at least one scope")
	}
	if err := domain.ValidateState(in.State); err != nil {
		add("state", err.Error())
	}
	if err := domain.ValidateCodeChallenge(in.CodeChallengeMethod, in.CodeChallenge); err != nil {
		add("code_challenge", err.Error())
	}
	if len(errs) > 0 {
		return nil, errValidation("oauth authorize request validation failed", errs)
	}

	var out *AuthorizeResult
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var installationID, status string
		var granted []string
		var manifestRaw []byte
		err := q.QueryRow(ctx, `SELECT id::text, status, granted_capabilities, manifest FROM extension.installations WHERE tenant_id = $1::uuid AND plugin_id = $2 FOR UPDATE`, tenantID, in.PluginID).Scan(&installationID, &status, &granted, &manifestRaw)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("extension not installed: " + in.PluginID)
			}
			return err
		}
		if status == domain.StatusUninstalled {
			return apperr.New(apperr.CodeConflictState, "extension is uninstalled")
		}
		var m domain.Manifest
		if err := json.Unmarshal(manifestRaw, &m); err != nil {
			return fmt.Errorf("parse installation manifest: %w", err)
		}
		var scopeErrs []domain.FieldError
		for _, sc := range scopes {
			if !domain.AllowedCapabilities[sc] {
				scopeErrs = append(scopeErrs, domain.FieldError{Field: "scope", Reason: "unknown scope: " + sc})
				continue
			}
			if !domain.HasScope(granted, sc) {
				scopeErrs = append(scopeErrs, domain.FieldError{Field: "scope", Reason: "scope not granted: " + sc})
				continue
			}
			if !domain.HasScope(m.Capabilities, sc) {
				scopeErrs = append(scopeErrs, domain.FieldError{Field: "scope", Reason: "scope not declared in manifest: " + sc})
			}
		}
		if len(scopeErrs) > 0 {
			return errValidation("requested scope exceeds granted capabilities", scopeErrs)
		}
		code := domain.GenerateAuthCode()
		expiresIn := int(domain.AuthCodeTTL.Seconds())
		if _, err := q.Exec(ctx, `
			INSERT INTO extension.oauth_codes (tenant_id, id, installation_id, code_hash, redirect_uri, state,
				code_challenge, code_challenge_method, scopes, expires_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, 'S256', $8::jsonb, now() + ($9::int * interval '1 second'))`,
			tenantID, ids.New(), installationID, domain.HashToken(code), in.RedirectURI, in.State,
			in.CodeChallenge, mustJSON(scopes), expiresIn); err != nil {
			return err
		}
		redirectTo, err := buildRedirectTo(in.RedirectURI, code, in.State)
		if err != nil {
			return err
		}
		out = &AuthorizeResult{Code: code, RedirectTo: redirectTo, ExpiresIn: expiresIn}
		return s.audit(ctx, tenantID, audit.ActorAdmin, in.ActorID, "extension.oauth.authorized", installationID, in.RequestID, in.IP, map[string]any{
			"plugin_id": in.PluginID, "scopes": scopes, "redirect_uri": in.RedirectURI,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func buildRedirectTo(redirectURI, code, state string) (string, error) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("code", code)
	q.Set("state", state)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// TokenInput 令牌端点输入。
type TokenInput struct {
	GrantType    string
	ClientID     string
	Code         string
	RedirectURI  string
	CodeVerifier string
	RefreshToken string
}

// TokenPair 令牌响应。
type TokenPair struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	ExpiresIn    int
	Scope        string
}

// ExchangeToken 处理 authorization_code（PKCE S256）与 refresh_token（轮换 + 重放检测）。
func (s *Service) ExchangeToken(ctx context.Context, in TokenInput) (*TokenPair, error) {
	switch in.GrantType {
	case "authorization_code":
		return s.exchangeAuthCode(ctx, in)
	case "refresh_token":
		return s.exchangeRefresh(ctx, in)
	default:
		return nil, apperr.Validation("grant_type", "must be authorization_code or refresh_token")
	}
}

func (s *Service) exchangeAuthCode(ctx context.Context, in TokenInput) (*TokenPair, error) {
	if strings.TrimSpace(in.Code) == "" {
		return nil, apperr.Required("code")
	}
	if strings.TrimSpace(in.CodeVerifier) == "" {
		return nil, apperr.Required("code_verifier")
	}
	if strings.TrimSpace(in.ClientID) == "" {
		return nil, apperr.Required("client_id")
	}
	var out *TokenPair
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var codeID, tenantID, installationID, redirectURI, challenge string
		var scopesRaw []byte
		var expiresAt time.Time
		var usedAt *time.Time
		err := q.QueryRow(ctx, `
			SELECT id::text, tenant_id::text, installation_id::text, redirect_uri, code_challenge, scopes, expires_at, used_at
			FROM extension.oauth_codes WHERE code_hash = $1
			ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, domain.HashToken(in.Code)).
			Scan(&codeID, &tenantID, &installationID, &redirectURI, &challenge, &scopesRaw, &expiresAt, &usedAt)
		if err != nil {
			if db.IsNoRows(err) {
				return errInvalidGrant("invalid_grant: unknown authorization code")
			}
			return err
		}
		if usedAt != nil {
			return errInvalidGrant("invalid_grant: authorization code already used")
		}
		if !expiresAt.After(s.now().UTC()) {
			return errInvalidGrant("invalid_grant: authorization code expired")
		}
		if in.RedirectURI != "" && in.RedirectURI != redirectURI {
			return errInvalidGrant("invalid_grant: redirect_uri mismatch")
		}
		var pluginID, status string
		var granted []string
		var manifestRaw []byte
		if err := q.QueryRow(ctx, `SELECT plugin_id, status, granted_capabilities, manifest FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, installationID).Scan(&pluginID, &status, &granted, &manifestRaw); err != nil {
			if db.IsNoRows(err) {
				return errInvalidGrant("invalid_grant: installation not found")
			}
			return err
		}
		if in.ClientID != pluginID {
			return errInvalidGrant("invalid_grant: client_id mismatch")
		}
		if !domain.IsActiveStatus(status) {
			return apperr.New(apperr.CodeUnauthenticated, "installation is not enabled")
		}
		if !domain.VerifyPKCES256(in.CodeVerifier, challenge) {
			return errInvalidGrant("invalid_grant: PKCE verification failed")
		}
		var scopes []string
		if err := json.Unmarshal(scopesRaw, &scopes); err != nil {
			return fmt.Errorf("parse code scopes: %w", err)
		}
		if err := checkScopesStillGranted(scopes, granted, manifestRaw); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `UPDATE extension.oauth_codes SET used_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, codeID); err != nil {
			return err
		}
		pair, err := s.issueTokens(ctx, tenantID, installationID, scopes, "")
		if err != nil {
			return err
		}
		out = pair
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) exchangeRefresh(ctx context.Context, in TokenInput) (*TokenPair, error) {
	if strings.TrimSpace(in.RefreshToken) == "" {
		return nil, apperr.Required("refresh_token")
	}
	if strings.TrimSpace(in.ClientID) == "" {
		return nil, apperr.Required("client_id")
	}
	var out *TokenPair
	reused := false
	var expiredErr error
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var tokenID, tenantID, installationID string
		var scopesRaw []byte
		var expiresAt time.Time
		var revokedAt *time.Time
		err := q.QueryRow(ctx, `
			SELECT id::text, tenant_id::text, installation_id::text, scopes, expires_at, revoked_at
			FROM extension.tokens WHERE token_hash = $1 AND kind = 'refresh'
			ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, domain.HashToken(in.RefreshToken)).
			Scan(&tokenID, &tenantID, &installationID, &scopesRaw, &expiresAt, &revokedAt)
		if err != nil {
			if db.IsNoRows(err) {
				return errInvalidGrant("invalid_grant: unknown refresh token")
			}
			return err
		}
		if revokedAt != nil {
			// refresh token 重放：撤销该 installation 的整条令牌链。
			reused = true
			if _, err := q.Exec(ctx, `UPDATE extension.tokens SET revoked_at = now() WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tenantID, installationID); err != nil {
				return err
			}
			return nil
		}
		if !expiresAt.After(s.now().UTC()) {
			expiredErr = apperr.New(apperr.CodeTokenExpired, "refresh token expired")
			return nil
		}
		var pluginID, status string
		var granted []string
		var manifestRaw []byte
		if err := q.QueryRow(ctx, `SELECT plugin_id, status, granted_capabilities, manifest FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, installationID).Scan(&pluginID, &status, &granted, &manifestRaw); err != nil {
			if db.IsNoRows(err) {
				return errInvalidGrant("invalid_grant: installation not found")
			}
			return err
		}
		if in.ClientID != pluginID {
			return errInvalidGrant("invalid_grant: client_id mismatch")
		}
		if !domain.IsActiveStatus(status) {
			return apperr.New(apperr.CodeUnauthenticated, "installation is not enabled")
		}
		var scopes []string
		if err := json.Unmarshal(scopesRaw, &scopes); err != nil {
			return fmt.Errorf("parse token scopes: %w", err)
		}
		if err := checkScopesStillGranted(scopes, granted, manifestRaw); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `UPDATE extension.tokens SET revoked_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid AND revoked_at IS NULL`, tenantID, tokenID); err != nil {
			return err
		}
		pair, err := s.issueTokens(ctx, tenantID, installationID, scopes, tokenID)
		if err != nil {
			return err
		}
		out = pair
		return nil
	})
	if err != nil {
		return nil, err
	}
	if reused {
		return nil, errInvalidGrant("invalid_grant: refresh token reuse detected; token family revoked")
	}
	if expiredErr != nil {
		return nil, expiredErr
	}
	return out, nil
}

func checkScopesStillGranted(scopes, granted []string, manifestRaw []byte) error {
	var m domain.Manifest
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		return fmt.Errorf("parse installation manifest: %w", err)
	}
	for _, sc := range scopes {
		if !domain.AllowedCapabilities[sc] || !domain.HasScope(granted, sc) || !domain.HasScope(m.Capabilities, sc) {
			return errInvalidGrant("invalid_grant: scope no longer granted: " + sc)
		}
	}
	return nil
}

func (s *Service) issueTokens(ctx context.Context, tenantID, installationID string, scopes []string, rotatedFrom string) (*TokenPair, error) {
	now := s.now().UTC()
	access := domain.GenerateAccessToken()
	refresh := domain.GenerateRefreshToken()
	scopeJSON := mustJSON(scopes)
	q := s.D.Q(ctx)
	if _, err := q.Exec(ctx, `
		INSERT INTO extension.tokens (tenant_id, id, installation_id, kind, token_hash, scopes, expires_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'access', $4, $5::jsonb, $6)`,
		tenantID, ids.New(), installationID, domain.HashToken(access), scopeJSON, now.Add(domain.AccessTokenTTL)); err != nil {
		return nil, err
	}
	var rotated any
	if rotatedFrom != "" {
		rotated = rotatedFrom
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO extension.tokens (tenant_id, id, installation_id, kind, token_hash, scopes, expires_at, rotated_from)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'refresh', $4, $5::jsonb, $6, $7::uuid)`,
		tenantID, ids.New(), installationID, domain.HashToken(refresh), scopeJSON, now.Add(domain.RefreshTokenTTL), rotated); err != nil {
		return nil, err
	}
	return &TokenPair{
		AccessToken:  access,
		RefreshToken: refresh,
		TokenType:    "Bearer",
		ExpiresIn:    int(domain.AccessTokenTTL.Seconds()),
		Scope:        domain.JoinScopes(scopes),
	}, nil
}

// AuthenticateAccessToken 解析扩展 access token：校验未撤销/未过期/installation=enabled。
// tenant 只来自令牌绑定的 installation 行。
func (s *Service) AuthenticateAccessToken(ctx context.Context, token string) (*TokenContext, error) {
	token = strings.TrimSpace(token)
	if token == "" || !strings.HasPrefix(token, domain.PrefixAccessToken) {
		return nil, errInvalidGrant("invalid access token")
	}
	var tenantID, installationID string
	var scopesRaw []byte
	var expiresAt time.Time
	var revokedAt *time.Time
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT tenant_id::text, installation_id::text, scopes, expires_at, revoked_at
		FROM extension.tokens WHERE token_hash = $1 AND kind = 'access'
		ORDER BY created_at DESC LIMIT 1`, domain.HashToken(token)).
		Scan(&tenantID, &installationID, &scopesRaw, &expiresAt, &revokedAt)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, errInvalidGrant("invalid access token")
		}
		return nil, err
	}
	if revokedAt != nil {
		return nil, errInvalidGrant("access token revoked")
	}
	if !expiresAt.After(s.now().UTC()) {
		return nil, apperr.New(apperr.CodeTokenExpired, "access token expired")
	}
	var pluginID, status string
	if err := s.D.Q(ctx).QueryRow(ctx, `SELECT plugin_id, status FROM extension.installations WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, installationID).Scan(&pluginID, &status); err != nil {
		if db.IsNoRows(err) {
			return nil, errInvalidGrant("invalid access token")
		}
		return nil, err
	}
	if !domain.IsActiveStatus(status) {
		return nil, errPluginDisabled("extension is not enabled")
	}
	var scopes []string
	if err := json.Unmarshal(scopesRaw, &scopes); err != nil {
		return nil, fmt.Errorf("parse token scopes: %w", err)
	}
	if scopes == nil {
		scopes = []string{}
	}
	return &TokenContext{TenantID: tenantID, InstallationID: installationID, PluginID: pluginID, Scopes: scopes}, nil
}

// Revoke 撤销令牌：撤销该令牌所属 installation 的全部令牌（access + refresh）。
// byInstallationID 非空时表示扩展自身调用，只能撤销本 installation 的令牌；未知/无权限令牌为幂等无副作用。
func (s *Service) Revoke(ctx context.Context, token, byInstallationID, actorID, requestID, ip string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return apperr.Required("token")
	}
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		var installationID, kind string
		err := q.QueryRow(ctx, `SELECT installation_id::text, kind FROM extension.tokens WHERE tenant_id = $1::uuid AND token_hash = $2 LIMIT 1`, tenantID, domain.HashToken(token)).Scan(&installationID, &kind)
		if err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return err
		}
		if byInstallationID != "" && byInstallationID != installationID {
			return nil
		}
		tag, err := q.Exec(ctx, `UPDATE extension.tokens SET revoked_at = now() WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tenantID, installationID)
		if err != nil {
			return err
		}
		if byInstallationID == "" && tag.RowsAffected() > 0 {
			return s.audit(ctx, tenantID, audit.ActorAdmin, actorID, "extension.oauth.revoked", installationID, requestID, ip, map[string]any{
				"revoked_tokens": tag.RowsAffected(), "revoked_kind": kind,
			})
		}
		return nil
	})
}
