// Package app 实现身份与 OIDC 应用服务：会员注册/登录、刷新轮换、管理后台 RBAC、OIDC 授权码 + PKCE、JWKS。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"niceshoply/api/internal/identity/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/ratelimit"
	"niceshoply/api/internal/platform/redisx"
	"niceshoply/api/internal/platform/secure"
	"niceshoply/api/internal/platform/tenant"
)

var emailRE = regexp.MustCompile(`^[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}$`)

// Service 身份应用服务。
type Service struct {
	D            *db.DB
	Cfg          config.Config
	Now          func() time.Time
	loginLimiter ratelimit.Store
	mu           sync.Mutex
	signers      map[string]*secure.Signer
}

// New 创建身份服务。
// 配置了 REDIS_URL（非空且非 "off"）时登录限流使用 Redis 分布式固定窗口（ADR-021 a，DEBT-M1-005），
// Redis 不可达/超时时自动回退进程内限流；未配置或 URL 非法时保持进程内限流（0.1.0 行为）。
func New(d *db.DB, cfg config.Config) *Service {
	var limiter ratelimit.Store = ratelimit.New(5, time.Minute)
	if rdb, err := redisx.New(cfg.RedisURL, cfg.RedisKeyPrefix); err != nil {
		slog.Warn("identity: invalid REDIS_URL; login rate limiter stays in-process", "error", err)
	} else if rdb != nil {
		limiter = ratelimit.NewRedisLimiter(rdb, 5, time.Minute)
	}
	return &Service{
		D: d, Cfg: cfg, Now: time.Now,
		loginLimiter: limiter,
		signers:      map[string]*secure.Signer{},
	}
}

func (s *Service) now() time.Time { return s.Now().UTC() }

// NormalizeEmail 归一化邮箱。
func NormalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

// ValidEmail 校验邮箱格式。
func ValidEmail(e string) bool { return len(e) <= 254 && emailRE.MatchString(e) }

// IssueOptions 令牌签发选项。
type IssueOptions struct {
	ClientID    string
	Scopes      []string
	Nonce       string
	WithIDToken bool
}

// ---------- 签名密钥 ----------

// EnsureSigner 读取（或首次生成并持久化）租户的 Ed25519 签名密钥。
func (s *Service) EnsureSigner(ctx context.Context, tenantID string) (*secure.Signer, error) {
	s.mu.Lock()
	if sg, ok := s.signers[tenantID]; ok {
		s.mu.Unlock()
		return sg, nil
	}
	s.mu.Unlock()

	var kid string
	var seed []byte
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT kid, private_key FROM identity.signing_keys
		WHERE tenant_id = $1::uuid AND is_active = TRUE
		ORDER BY created_at DESC LIMIT 1`, tenantID).Scan(&kid, &seed)
	if err != nil && !db.IsNoRows(err) {
		return nil, err
	}
	if err == nil {
		sg, err := secure.SignerFromSeed(seed)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.signers[tenantID] = sg
		s.mu.Unlock()
		return sg, nil
	}
	// 首次：生成并持久化（仅主密钥写入；并发时以先写入者为准）
	sg, err := secure.GenerateSigner()
	if err != nil {
		return nil, err
	}
	tag, err := s.D.Q(ctx).Exec(ctx, `
		INSERT INTO identity.signing_keys (tenant_id, kid, private_key, algorithm, is_active)
		VALUES ($1::uuid, $2, $3, 'EdDSA', TRUE)
		ON CONFLICT (tenant_id, kid) DO NOTHING`, tenantID, sg.KID, sg.Seed())
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		// 其他实例已写入，重新读取
		return s.EnsureSigner(ctx, tenantID)
	}
	s.mu.Lock()
	s.signers[tenantID] = sg
	s.mu.Unlock()
	return sg, nil
}

// ---------- 令牌签发 ----------

func (s *Service) issueCustomerTokens(ctx context.Context, c *domain.Customer, opt IssueOptions) (*domain.TokenPair, error) {
	tenantID := tenant.FromContext(ctx)
	signer, err := s.EnsureSigner(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	scopes := domain.NormalizeScopes(opt.Scopes)
	if len(scopes) == 0 {
		scopes = domain.DefaultScopes
	}
	scopeStr := domain.JoinScopes(scopes)
	exp := now.Add(s.Cfg.AccessTokenTTL)
	jti := ids.New()
	claims := map[string]any{
		"iss": s.Cfg.PublicBaseURL, "sub": c.ID, "aud": "niceshoply-api",
		"exp": exp.Unix(), "iat": now.Unix(), "jti": jti,
		"typ": "customer", "scope": scopeStr,
		"email": c.Email, "name": c.Name, "email_verified": c.EmailVerified, "locale": c.Locale,
	}
	if opt.ClientID != "" {
		claims["aud"] = opt.ClientID
		claims["azp"] = opt.ClientID
	}
	access, err := signer.Sign(claims)
	if err != nil {
		return nil, err
	}
	refreshRaw := ids.RandomToken(32)
	_, err = s.D.Q(ctx).Exec(ctx, `
		INSERT INTO identity.refresh_tokens (tenant_id, id, token_hash, subject_type, subject_id, client_id, scopes, expires_at)
		VALUES ($1::uuid, $2::uuid, $3, 'customer', $4::uuid, $5, $6, $7)`,
		tenantID, ids.New(), secure.HashToken(refreshRaw), c.ID, opt.ClientID, scopes, now.Add(s.Cfg.RefreshTokenTTL))
	if err != nil {
		return nil, err
	}
	pair := &domain.TokenPair{
		AccessToken: access, RefreshToken: refreshRaw, Scope: scopeStr,
		ExpiresIn: int(s.Cfg.AccessTokenTTL.Seconds()), TokenType: "Bearer",
	}
	if opt.WithIDToken && contains(scopes, "openid") {
		idClaims := map[string]any{
			"iss": s.Cfg.PublicBaseURL, "sub": c.ID, "aud": opt.ClientID,
			"exp": exp.Unix(), "iat": now.Unix(), "jti": ids.New(),
			"email": c.Email, "name": c.Name, "email_verified": c.EmailVerified, "locale": c.Locale,
		}
		if opt.Nonce != "" {
			idClaims["nonce"] = opt.Nonce
		}
		idToken, err := signer.Sign(idClaims)
		if err != nil {
			return nil, err
		}
		pair.IDToken = idToken
	}
	return pair, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ---------- 会员注册 / 登录 / 刷新 / 登出 ----------

const customerCols = `id::text, email, password_hash, name, phone, locale, currency, status, email_verified, created_at, updated_at`

func scanCustomer(row pgx.Row) (*domain.Customer, error) {
	var c domain.Customer
	err := row.Scan(&c.ID, &c.Email, &c.PasswordHash, &c.Name, &c.Phone, &c.Locale, &c.Currency, &c.Status, &c.EmailVerified, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Service) findCustomerByEmail(ctx context.Context, email string) (*domain.Customer, error) {
	tenantID := tenant.FromContext(ctx)
	return scanCustomer(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+customerCols+` FROM identity.customers WHERE tenant_id = $1::uuid AND email = $2`, tenantID, email))
}

// FindCustomerByID 按 ID 查找会员（租户内）。
func (s *Service) FindCustomerByID(ctx context.Context, id string) (*domain.Customer, error) {
	tenantID := tenant.FromContext(ctx)
	c, err := scanCustomer(s.D.Q(ctx).QueryRow(ctx, `
		SELECT `+customerCols+` FROM identity.customers WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("customer not found")
		}
		return nil, err
	}
	return c, nil
}

// RegisterCustomer 会员注册并返回令牌对（首个 Idempotency-Key 由 HTTP 层处理）。
func (s *Service) RegisterCustomer(ctx context.Context, email, name, password string) (*domain.TokenPair, error) {
	tenantID := tenant.FromContext(ctx)
	email = NormalizeEmail(email)
	name = strings.TrimSpace(name)
	if !ValidEmail(email) {
		return nil, apperr.InvalidFormat("email", "must be a valid email address")
	}
	if name == "" {
		return nil, apperr.Required("name")
	}
	if len(name) > 120 {
		return nil, apperr.New(apperr.CodeOutOfRange, "name too long")
	}
	if !secure.ValidatePasswordStrength(password) {
		return nil, apperr.InvalidFormat("password", "must be 8-128 characters with letters and digits")
	}
	hash, err := secure.HashPassword(password)
	if err != nil {
		return nil, err
	}
	now := s.now()
	id := ids.New()
	_, err = s.D.Q(ctx).Exec(ctx, `
		INSERT INTO identity.customers (id, tenant_id, email, password_hash, name, locale, currency, status, created_at, updated_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, 'en', 'USD', 'active', $6, $6)`,
		id, tenantID, email, hash, name, now)
	if err != nil {
		if _, ok := db.IsUniqueViolation(err); ok {
			return nil, apperr.New(apperr.CodeConflictDuplicate, "email already registered")
		}
		return nil, err
	}
	c := &domain.Customer{ID: id, Email: email, Name: name, Locale: "en", Currency: "USD", Status: "active"}
	return s.issueCustomerTokens(ctx, c, IssueOptions{Scopes: domain.DefaultScopes})
}

// loginKey 构造登录限流 key：租户级 key 统一 t:{tenant_id}: 前缀（ADR-012/ADR-021），
// 进程内回退与 Redis 实现共用同一 key 文本，保证两种路径限流维度一致。
func (s *Service) loginKey(ctx context.Context, kind, ip, email string) string {
	tenantID := tenant.FromContext(ctx)
	hash := secure.HashToken(email)[:16]
	if key := redisx.Key(tenantID, "ratelimit", "login", kind, ip, hash); key != "" {
		return key
	}
	return kind + ":" + ip + ":" + hash
}

// LoginCustomer 会员登录；失败统一返回同一错误（不泄露账号是否存在），高频失败触发限流。
func (s *Service) LoginCustomer(ctx context.Context, ip, email, password string) (*domain.TokenPair, error) {
	email = NormalizeEmail(email)
	key := s.loginKey(ctx, "customer", ip, email)
	now := s.now()
	if blocked, retry := s.loginLimiter.Blocked(key, now); blocked {
		secs := int(retry.Seconds()) + 1
		return nil, &apperr.Error{Code: apperr.CodeRateLimited, Message: "too many failed login attempts", Status: 429, Details: []apperr.Detail{{Field: "Retry-After", Reason: fmt.Sprintf("%d", secs)}}}
	}
	invalid := apperr.New(apperr.CodeUnauthenticated, "invalid email or password")
	if !ValidEmail(email) || password == "" {
		s.loginLimiter.Fail(key, now)
		return nil, invalid
	}
	c, err := s.findCustomerByEmail(ctx, email)
	if err != nil {
		if db.IsNoRows(err) {
			secure.DummyPasswordCheck(password)
			s.loginLimiter.Fail(key, now)
			return nil, invalid
		}
		return nil, err
	}
	if !secure.VerifyPassword(c.PasswordHash, password) || !c.IsActive() {
		s.loginLimiter.Fail(key, now)
		return nil, invalid
	}
	s.loginLimiter.Reset(key)
	return s.issueCustomerTokens(ctx, c, IssueOptions{Scopes: domain.DefaultScopes})
}

// consumeRefresh 校验并消费 refresh token（轮换）；已被撤销的 token 重放会撤销该主体全部令牌。
func (s *Service) consumeRefresh(ctx context.Context, raw, subjectType, clientID string) (subjectID, client string, scopes []string, err error) {
	tenantID := tenant.FromContext(ctx)
	invalid := apperr.New(apperr.CodeUnauthenticated, "invalid refresh token")
	hash := secure.HashToken(raw)
	var id, st, subjID, cid string
	var exp time.Time
	var revokedAt *time.Time
	err = s.D.Q(ctx).QueryRow(ctx, `
		SELECT id::text, subject_type, subject_id::text, client_id, scopes, expires_at, revoked_at
		FROM identity.refresh_tokens
		WHERE tenant_id = $1::uuid AND token_hash = $2
		FOR UPDATE`, tenantID, hash).Scan(&id, &st, &subjID, &cid, &scopes, &exp, &revokedAt)
	if err != nil {
		if db.IsNoRows(err) {
			return "", "", nil, invalid
		}
		return "", "", nil, err
	}
	if st != subjectType {
		return "", "", nil, invalid
	}
	if revokedAt != nil {
		// 令牌重放：撤销该主体全部 refresh token（安全响应）
		_, _ = s.D.Q(ctx).Exec(ctx, `
			UPDATE identity.refresh_tokens SET revoked_at = now()
			WHERE tenant_id = $1::uuid AND subject_type = $2 AND subject_id = $3::uuid AND revoked_at IS NULL`,
			tenantID, subjectType, subjID)
		return "", "", nil, invalid
	}
	if !exp.After(s.now()) {
		return "", "", nil, apperr.New(apperr.CodeUnauthenticated, "refresh token expired")
	}
	if clientID != "" && cid != "" && cid != clientID {
		return "", "", nil, invalid
	}
	if _, err := s.D.Q(ctx).Exec(ctx, `
		UPDATE identity.refresh_tokens SET revoked_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id); err != nil {
		return "", "", nil, err
	}
	return subjID, cid, scopes, nil
}

// RefreshCustomer 会员刷新令牌（轮换）。
func (s *Service) RefreshCustomer(ctx context.Context, raw string) (*domain.TokenPair, error) {
	if raw == "" {
		return nil, apperr.New(apperr.CodeUnauthenticated, "invalid refresh token")
	}
	var pair *domain.TokenPair
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		subjID, clientID, scopes, err := s.consumeRefresh(ctx, raw, "customer", "")
		if err != nil {
			return err
		}
		c, err := s.FindCustomerByID(ctx, subjID)
		if err != nil {
			return apperr.New(apperr.CodeUnauthenticated, "invalid refresh token")
		}
		if !c.IsActive() {
			return apperr.New(apperr.CodeUnauthenticated, "account disabled")
		}
		pair, err = s.issueCustomerTokens(ctx, c, IssueOptions{ClientID: clientID, Scopes: scopes})
		return err
	})
	if err != nil {
		return nil, err
	}
	return pair, nil
}

// Logout 撤销 refresh token（未知 token 静默成功）。
func (s *Service) Logout(ctx context.Context, raw string) error {
	if raw == "" {
		return nil
	}
	tenantID := tenant.FromContext(ctx)
	_, err := s.D.Q(ctx).Exec(ctx, `
		UPDATE identity.refresh_tokens SET revoked_at = now()
		WHERE tenant_id = $1::uuid AND token_hash = $2 AND revoked_at IS NULL`, tenantID, secure.HashToken(raw))
	return err
}

// ---------- 管理后台登录 / RBAC ----------

func (s *Service) loadAdminRoleNames(ctx context.Context, adminID string) ([]string, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT r.name FROM identity.roles r
		JOIN identity.admin_user_roles ur ON ur.tenant_id = r.tenant_id AND ur.role_id = r.id
		WHERE r.tenant_id = $1::uuid AND ur.admin_user_id = $2::uuid
		ORDER BY r.name`, tenantID, adminID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roles := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		roles = append(roles, n)
	}
	return roles, rows.Err()
}

func (s *Service) loadAdminWithPerms(ctx context.Context, adminID string) (*domain.AdminUser, error) {
	tenantID := tenant.FromContext(ctx)
	var a domain.AdminUser
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT id::text, email, password_hash, name, is_active FROM identity.admin_users
		WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, adminID).
		Scan(&a.ID, &a.Email, &a.PasswordHash, &a.Name, &a.IsActive)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("admin not found")
		}
		return nil, err
	}
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT r.name, r.permissions FROM identity.roles r
		JOIN identity.admin_user_roles ur ON ur.tenant_id = r.tenant_id AND ur.role_id = r.id
		WHERE r.tenant_id = $1::uuid AND ur.admin_user_id = $2::uuid
		ORDER BY r.name`, tenantID, adminID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	permSet := map[string]bool{}
	a.Roles = []string{}
	for rows.Next() {
		var name string
		var perms []string
		if err := rows.Scan(&name, &perms); err != nil {
			return nil, err
		}
		a.Roles = append(a.Roles, name)
		for _, p := range perms {
			permSet[p] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(a.Roles) == 0 {
		a.Permissions = []string{}
	} else {
		a.Permissions = domain.PermissionsForRoles(a.Roles, nil)
		// 合并数据库中角色自定义的权限
		for p := range permSet {
			found := false
			for _, x := range a.Permissions {
				if x == p {
					found = true
					break
				}
			}
			if !found {
				a.Permissions = append(a.Permissions, p)
			}
		}
	}
	return &a, nil
}

func (s *Service) findAdminByEmail(ctx context.Context, email string) (*domain.AdminUser, error) {
	tenantID := tenant.FromContext(ctx)
	var id, hash string
	var active bool
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT id::text, password_hash, is_active FROM identity.admin_users
		WHERE tenant_id = $1::uuid AND email = $2`, tenantID, email).Scan(&id, &hash, &active)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("admin not found")
		}
		return nil, err
	}
	a, err := s.loadAdminWithPerms(ctx, id)
	if err != nil {
		return nil, err
	}
	a.PasswordHash = hash
	a.IsActive = active
	return a, nil
}

// AdminLogin 管理员登录：返回访问令牌与资料；失败不泄露账号是否存在。
func (s *Service) AdminLogin(ctx context.Context, ip, email, password string) (*domain.TokenPair, *domain.AdminProfile, error) {
	tenantID := tenant.FromContext(ctx)
	email = NormalizeEmail(email)
	key := s.loginKey(ctx, "admin", ip, email)
	now := s.now()
	if blocked, retry := s.loginLimiter.Blocked(key, now); blocked {
		secs := int(retry.Seconds()) + 1
		return nil, nil, &apperr.Error{Code: apperr.CodeRateLimited, Message: "too many failed login attempts", Status: 429, Details: []apperr.Detail{{Field: "Retry-After", Reason: fmt.Sprintf("%d", secs)}}}
	}
	invalid := apperr.New(apperr.CodeUnauthenticated, "invalid email or password")
	a, err := s.findAdminByEmail(ctx, email)
	if err != nil {
		if ae := apperr.As(err); ae != nil && ae.Code == apperr.CodeNotFound {
			secure.DummyPasswordCheck(password)
			s.loginLimiter.Fail(key, now)
			_ = audit.Write(ctx, s.D, audit.Entry{TenantID: tenantID, ActorType: audit.ActorAdmin, Action: "admin.login.failed", ResourceType: "admin_user", ResourceID: email, IP: ip})
			return nil, nil, invalid
		}
		return nil, nil, err
	}
	if !secure.VerifyPassword(a.PasswordHash, password) || !a.IsActive {
		s.loginLimiter.Fail(key, now)
		_ = audit.Write(ctx, s.D, audit.Entry{TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: a.ID, Action: "admin.login.failed", ResourceType: "admin_user", ResourceID: a.ID, IP: ip})
		return nil, nil, invalid
	}
	s.loginLimiter.Reset(key)
	signer, err := s.EnsureSigner(ctx, tenantID)
	if err != nil {
		return nil, nil, err
	}
	exp := now.Add(s.Cfg.AdminTokenTTL)
	claims := map[string]any{
		"iss": s.Cfg.AdminBaseURL, "sub": a.ID, "aud": "niceshoply-admin",
		"exp": exp.Unix(), "iat": now.Unix(), "jti": ids.New(), "typ": "admin",
		"roles": a.Roles, "perms": a.Permissions, "email": a.Email, "name": a.Name,
	}
	access, err := signer.Sign(claims)
	if err != nil {
		return nil, nil, err
	}
	_ = audit.Write(ctx, s.D, audit.Entry{TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: a.ID, Action: "admin.login", ResourceType: "admin_user", ResourceID: a.ID, IP: ip})
	pair := &domain.TokenPair{AccessToken: access, ExpiresIn: int(s.Cfg.AdminTokenTTL.Seconds()), TokenType: "Bearer", Scope: "admin"}
	profile := &domain.AdminProfile{ID: a.ID, Email: a.Email, Name: a.Name, Roles: a.Roles, Permissions: a.Permissions}
	return pair, profile, nil
}

// VerifyAccessToken 校验访问令牌（EdDSA）并加载主体；过期返回 AUTH_TOKEN_EXPIRED，撤销/停用返回 AUTH_UNAUTHENTICATED。
func (s *Service) VerifyAccessToken(ctx context.Context, token string) (authctx.Principal, error) {
	tenantID := tenant.FromContext(ctx)
	if token == "" {
		return authctx.Principal{}, apperr.New(apperr.CodeUnauthenticated, "missing access token")
	}
	signer, err := s.EnsureSigner(ctx, tenantID)
	if err != nil {
		return authctx.Principal{}, err
	}
	claims, verr := signer.Verify(token, s.now())
	if verr != nil {
		if errors.Is(verr, secure.ErrTokenExpired) {
			return authctx.Principal{}, apperr.New(apperr.CodeTokenExpired, "access token expired")
		}
		return authctx.Principal{}, apperr.New(apperr.CodeUnauthenticated, "invalid access token")
	}
	typ, _ := claims["typ"].(string)
	sub, _ := claims["sub"].(string)
	if !ids.Valid(sub) {
		return authctx.Principal{}, apperr.New(apperr.CodeUnauthenticated, "invalid access token")
	}
	switch typ {
	case "customer":
		c, err := s.FindCustomerByID(ctx, sub)
		if err != nil || !c.IsActive() {
			return authctx.Principal{}, apperr.New(apperr.CodeUnauthenticated, "invalid access token")
		}
		scopeStr, _ := claims["scope"].(string)
		scopes := strings.Fields(scopeStr)
		clientID, _ := claims["azp"].(string)
		return authctx.Principal{Kind: authctx.KindCustomer, ID: c.ID, Email: c.Email, Name: c.Name, Scopes: scopes, ClientID: clientID}, nil
	case "admin":
		a, err := s.loadAdminWithPerms(ctx, sub)
		if err != nil || !a.IsActive {
			return authctx.Principal{}, apperr.New(apperr.CodeUnauthenticated, "invalid access token")
		}
		return authctx.Principal{Kind: authctx.KindAdmin, ID: a.ID, Email: a.Email, Name: a.Name, Roles: a.Roles, Permissions: a.Permissions}, nil
	default:
		return authctx.Principal{}, apperr.New(apperr.CodeUnauthenticated, "invalid access token")
	}
}

// GetAdminProfile 读取管理员资料。
func (s *Service) GetAdminProfile(ctx context.Context, adminID string) (*domain.AdminProfile, error) {
	a, err := s.loadAdminWithPerms(ctx, adminID)
	if err != nil {
		return nil, err
	}
	return &domain.AdminProfile{ID: a.ID, Email: a.Email, Name: a.Name, Roles: a.Roles, Permissions: a.Permissions}, nil
}

// ---------- OIDC ----------

// DiscoveryDocument OIDC 发现文档。
type DiscoveryDocument struct {
	Issuer                string
	AuthorizationEndpoint string
	TokenEndpoint         string
	UserinfoEndpoint      string
	JwksURI               string
	RevocationEndpoint    string
}

// Discovery 返回发现文档。
func (s *Service) Discovery() DiscoveryDocument {
	base := s.Cfg.PublicBaseURL
	return DiscoveryDocument{
		Issuer:                base,
		AuthorizationEndpoint: base + "/oauth2/authorize",
		TokenEndpoint:         base + "/oauth2/token",
		UserinfoEndpoint:      base + "/oauth2/userinfo",
		JwksURI:               base + "/.well-known/jwks.json",
		RevocationEndpoint:    base + "/oauth2/revoke",
	}
}

// JWKS 返回当前租户签名公钥集。
func (s *Service) JWKS(ctx context.Context) ([]map[string]any, error) {
	signer, err := s.EnsureSigner(ctx, tenant.FromContext(ctx))
	if err != nil {
		return nil, err
	}
	return []map[string]any{signer.JWK()}, nil
}

func (s *Service) findClient(ctx context.Context, clientID string) (*domain.OAuthClient, error) {
	tenantID := tenant.FromContext(ctx)
	var c domain.OAuthClient
	err := s.D.Q(ctx).QueryRow(ctx, `
		SELECT client_id, name, redirect_uris, scopes, is_public FROM identity.oauth_clients
		WHERE tenant_id = $1::uuid AND client_id = $2`, tenantID, clientID).
		Scan(&c.ClientID, &c.Name, &c.RedirectURIs, &c.Scopes, &c.IsPublic)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.New(apperr.CodeValidationFailed, "unknown client_id", apperr.Detail{Field: "client_id", Reason: "unknown client"})
		}
		return nil, err
	}
	return &c, nil
}

// AuthorizeInput OIDC 授权请求参数。
type AuthorizeInput struct {
	ResponseType        string
	ClientID            string
	RedirectURI         string
	Scope               string
	State               string
	CodeChallenge       string
	CodeChallengeMethod string
	Nonce               string
}

// Authorize 校验授权请求并签发授权码，返回 302 重定向地址。
func (s *Service) Authorize(ctx context.Context, customerID string, in AuthorizeInput) (string, error) {
	tenantID := tenant.FromContext(ctx)
	client, err := s.findClient(ctx, in.ClientID)
	if err != nil {
		return "", err
	}
	bad := func(field, reason string) (string, error) {
		return "", apperr.New(apperr.CodeValidationFailed, "invalid authorization request", apperr.Detail{Field: field, Reason: reason})
	}
	if !client.HasRedirectURI(in.RedirectURI) {
		return "", apperr.New(apperr.CodeValidationFailed, "invalid redirect_uri", apperr.Detail{Field: "redirect_uri", Reason: "not registered for client"})
	}
	if in.ResponseType != "code" {
		return "", apperr.New(apperr.CodeUnsupportedValue, "unsupported response_type", apperr.Detail{Field: "response_type", Reason: "only code is supported"})
	}
	if in.State == "" {
		return "", apperr.Required("state")
	}
	if in.CodeChallengeMethod != "S256" || len(in.CodeChallenge) < 43 || len(in.CodeChallenge) > 128 {
		return "", apperr.New(apperr.CodeValidationFailed, "PKCE S256 required", apperr.Detail{Field: "code_challenge_method", Reason: "S256 with code_challenge is required"})
	}
	scopes := domain.NormalizeScopes(strings.Fields(in.Scope))
	if !contains(scopes, "openid") {
		return bad("scope", "openid scope is required")
	}
	if !client.AllowsScopes(scopes) {
		return "", apperr.New(apperr.CodeInsufficientScope, "scope not allowed for client")
	}
	code := ids.RandomToken(32)
	var nonce any
	if in.Nonce != "" {
		nonce = in.Nonce
	}
	_, err = s.D.Q(ctx).Exec(ctx, `
		INSERT INTO identity.oauth_authorization_codes
			(tenant_id, code_hash, client_id, customer_id, scopes, code_challenge, code_challenge_method, redirect_uri, nonce, expires_at)
		VALUES ($1::uuid, $2, $3, $4::uuid, $5, $6, $7, $8, $9, $10)`,
		tenantID, secure.HashToken(code), client.ClientID, customerID, scopes, in.CodeChallenge, "S256", in.RedirectURI, nonce, s.now().Add(5*time.Minute))
	if err != nil {
		return "", err
	}
	u, err := url.Parse(in.RedirectURI)
	if err != nil {
		return "", apperr.InvalidFormat("redirect_uri", "invalid URI")
	}
	q := u.Query()
	q.Set("code", code)
	q.Set("state", in.State)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// TokenRequest OIDC 令牌请求（授权码或刷新令牌）。
type TokenRequest struct {
	GrantType    string
	Code         string
	CodeVerifier string
	RedirectURI  string
	ClientID     string
	RefreshToken string
	Scope        string
}

// Token 处理 OIDC 令牌端点。
func (s *Service) Token(ctx context.Context, req TokenRequest) (*domain.TokenPair, error) {
	switch req.GrantType {
	case "authorization_code":
		return s.exchangeCode(ctx, req)
	case "refresh_token":
		return s.refreshOIDC(ctx, req)
	default:
		return nil, apperr.New(apperr.CodeUnsupportedValue, "unsupported grant_type", apperr.Detail{Field: "grant_type", Reason: "must be authorization_code or refresh_token"})
	}
}

func (s *Service) exchangeCode(ctx context.Context, req TokenRequest) (*domain.TokenPair, error) {
	tenantID := tenant.FromContext(ctx)
	if req.Code == "" || req.CodeVerifier == "" || req.ClientID == "" {
		return nil, apperr.Required("code")
	}
	invalid := apperr.New(apperr.CodeUnauthenticated, "invalid_grant")
	var pair *domain.TokenPair
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var clientID, customerID, challenge, method, redirectURI string
		var scopes []string
		var nonce *string
		var expiresAt time.Time
		var usedAt *time.Time
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT client_id, customer_id::text, scopes, code_challenge, code_challenge_method, redirect_uri, nonce, expires_at, used_at
			FROM identity.oauth_authorization_codes
			WHERE tenant_id = $1::uuid AND code_hash = $2
			FOR UPDATE`, tenantID, secure.HashToken(req.Code)).
			Scan(&clientID, &customerID, &scopes, &challenge, &method, &redirectURI, &nonce, &expiresAt, &usedAt)
		if err != nil {
			if db.IsNoRows(err) {
				return invalid
			}
			return err
		}
		if usedAt != nil || !expiresAt.After(s.now()) || clientID != req.ClientID {
			return invalid
		}
		if req.RedirectURI != "" && req.RedirectURI != redirectURI {
			return apperr.New(apperr.CodeUnauthenticated, "invalid_grant: redirect_uri mismatch")
		}
		if !secure.VerifyPKCE(req.CodeVerifier, challenge, method) {
			return apperr.New(apperr.CodeUnauthenticated, "invalid_grant: PKCE verification failed")
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE identity.oauth_authorization_codes SET used_at = now()
			WHERE tenant_id = $1::uuid AND code_hash = $2`, tenantID, secure.HashToken(req.Code)); err != nil {
			return err
		}
		c, err := s.FindCustomerByID(ctx, customerID)
		if err != nil || !c.IsActive() {
			return invalid
		}
		n := ""
		if nonce != nil {
			n = *nonce
		}
		pair, err = s.issueCustomerTokens(ctx, c, IssueOptions{ClientID: clientID, Scopes: scopes, Nonce: n, WithIDToken: true})
		return err
	})
	if err != nil {
		return nil, err
	}
	return pair, nil
}

func (s *Service) refreshOIDC(ctx context.Context, req TokenRequest) (*domain.TokenPair, error) {
	if req.RefreshToken == "" {
		return nil, apperr.Required("refresh_token")
	}
	var pair *domain.TokenPair
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		subjID, clientID, scopes, err := s.consumeRefresh(ctx, req.RefreshToken, "customer", req.ClientID)
		if err != nil {
			return err
		}
		if clientID == "" {
			clientID = req.ClientID
		}
		c, err := s.FindCustomerByID(ctx, subjID)
		if err != nil || !c.IsActive() {
			return apperr.New(apperr.CodeUnauthenticated, "invalid_grant")
		}
		pair, err = s.issueCustomerTokens(ctx, c, IssueOptions{ClientID: clientID, Scopes: scopes, WithIDToken: contains(scopes, "openid")})
		return err
	})
	if err != nil {
		return nil, err
	}
	return pair, nil
}

// Revoke 撤销 refresh token（RFC 7009：未知令牌也返回成功）。
func (s *Service) Revoke(ctx context.Context, token string) error {
	return s.Logout(ctx, token)
}

// UserInfo 返回 OIDC 标准 claims。
type UserInfo struct {
	Sub           string
	Email         string
	EmailVerified bool
	Name          string
	Locale        string
}

// UserInfo 通过访问令牌读取会员 claims。
func (s *Service) UserInfo(ctx context.Context, token string) (*UserInfo, error) {
	p, err := s.VerifyAccessToken(ctx, token)
	if err != nil {
		return nil, err
	}
	if p.Kind != authctx.KindCustomer {
		return nil, apperr.New(apperr.CodeInsufficientScope, "customer token required")
	}
	c, err := s.FindCustomerByID(ctx, p.ID)
	if err != nil {
		return nil, apperr.New(apperr.CodeUnauthenticated, "invalid access token")
	}
	return &UserInfo{Sub: c.ID, Email: c.Email, EmailVerified: c.EmailVerified, Name: c.Name, Locale: c.Locale}, nil
}

// UpdateCustomerProfile 更新会员资料（name/phone/locale/currency 中非 nil 字段）。
func (s *Service) UpdateCustomerProfile(ctx context.Context, customerID string, name, phone, locale, currency *string) (*domain.Customer, error) {
	tenantID := tenant.FromContext(ctx)
	if name != nil && strings.TrimSpace(*name) == "" {
		return nil, apperr.Required("name")
	}
	if locale != nil && !regexp.MustCompile(`^[a-z]{2}(?:-[A-Za-z]{2,8})?$`).MatchString(*locale) {
		return nil, apperr.InvalidFormat("locale", "invalid locale")
	}
	if currency != nil && (len(*currency) != 3 || strings.ToUpper(*currency) != *currency) {
		return nil, apperr.InvalidFormat("currency", "must be ISO 4217 code")
	}
	tag, err := s.D.Q(ctx).Exec(ctx, `
		UPDATE identity.customers
		SET name = COALESCE($3, name), phone = COALESCE($4, phone), locale = COALESCE($5, locale), currency = COALESCE($6, currency), updated_at = now()
		WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, customerID, name, phone, locale, currency)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, apperr.NotFound("customer not found")
	}
	return s.FindCustomerByID(ctx, customerID)
}
