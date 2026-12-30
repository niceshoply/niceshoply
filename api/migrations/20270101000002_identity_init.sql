-- owner: identity
-- spec: REQ-001, REQ-002, REQ-003, ADR-012

-- +goose Up
CREATE SCHEMA IF NOT EXISTS identity;

-- 管理后台用户
CREATE TABLE identity.admin_users (
    id             UUID NOT NULL,
    tenant_id      UUID NOT NULL,
    email          TEXT NOT NULL,
    password_hash  TEXT NOT NULL,
    name           TEXT NOT NULL,
    is_active      BOOLEAN NOT NULL DEFAULT TRUE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT admin_users_tenant_email_key UNIQUE (tenant_id, email)
);

-- RBAC 角色（permissions 为权限码数组，如 catalog.product.write）
CREATE TABLE identity.roles (
    id             UUID NOT NULL,
    tenant_id      UUID NOT NULL,
    name           TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    permissions    TEXT[] NOT NULL DEFAULT '{}',
    is_system      BOOLEAN NOT NULL DEFAULT FALSE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT roles_tenant_name_key UNIQUE (tenant_id, name)
);

CREATE TABLE identity.admin_user_roles (
    tenant_id      UUID NOT NULL,
    admin_user_id  UUID NOT NULL,
    role_id        UUID NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, admin_user_id, role_id),
    CONSTRAINT admin_user_roles_user_fk FOREIGN KEY (tenant_id, admin_user_id)
        REFERENCES identity.admin_users (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT admin_user_roles_role_fk FOREIGN KEY (tenant_id, role_id)
        REFERENCES identity.roles (tenant_id, id) ON DELETE CASCADE
);

-- 会员（商城 C 端账号）
CREATE TABLE identity.customers (
    id              UUID NOT NULL,
    tenant_id       UUID NOT NULL,
    email           TEXT NOT NULL,
    password_hash   TEXT NOT NULL,
    name            TEXT NOT NULL,
    phone           TEXT,
    locale          TEXT NOT NULL DEFAULT 'en',
    currency        TEXT NOT NULL DEFAULT 'USD',
    status          TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    email_verified  BOOLEAN NOT NULL DEFAULT FALSE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT customers_tenant_email_key UNIQUE (tenant_id, email)
);

-- OIDC 客户端（公开客户端使用 PKCE）
CREATE TABLE identity.oauth_clients (
    id            UUID NOT NULL,
    tenant_id     UUID NOT NULL,
    client_id     TEXT NOT NULL,
    name          TEXT NOT NULL,
    redirect_uris TEXT[] NOT NULL DEFAULT '{}',
    scopes        TEXT[] NOT NULL DEFAULT '{}',
    is_public     BOOLEAN NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT oauth_clients_tenant_client_key UNIQUE (tenant_id, client_id)
);

-- 授权码（仅存哈希）
CREATE TABLE identity.oauth_authorization_codes (
    tenant_id             UUID NOT NULL,
    code_hash             TEXT NOT NULL,
    client_id             TEXT NOT NULL,
    customer_id           UUID NOT NULL,
    scopes                TEXT[] NOT NULL DEFAULT '{}',
    code_challenge        TEXT NOT NULL,
    code_challenge_method TEXT NOT NULL DEFAULT 'S256',
    redirect_uri          TEXT NOT NULL,
    nonce                 TEXT,
    expires_at            TIMESTAMPTZ NOT NULL,
    used_at               TIMESTAMPTZ,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, code_hash)
);

-- 刷新令牌（仅存哈希）
CREATE TABLE identity.refresh_tokens (
    tenant_id     UUID NOT NULL,
    id            UUID NOT NULL,
    token_hash    TEXT NOT NULL,
    subject_type  TEXT NOT NULL CHECK (subject_type IN ('customer', 'admin')),
    subject_id    UUID NOT NULL,
    client_id     TEXT NOT NULL DEFAULT '',
    scopes        TEXT[] NOT NULL DEFAULT '{}',
    expires_at    TIMESTAMPTZ NOT NULL,
    revoked_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT refresh_tokens_tenant_hash_key UNIQUE (tenant_id, token_hash)
);
CREATE INDEX refresh_tokens_subject_idx ON identity.refresh_tokens (tenant_id, subject_type, subject_id);

-- OIDC 签名密钥（Ed25519 种子；按租户）
CREATE TABLE identity.signing_keys (
    tenant_id     UUID NOT NULL,
    kid           TEXT NOT NULL,
    private_key   BYTEA NOT NULL,
    algorithm     TEXT NOT NULL DEFAULT 'EdDSA',
    is_active     BOOLEAN NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, kid)
);

-- +goose Down
DROP TABLE IF EXISTS identity.signing_keys;
DROP TABLE IF EXISTS identity.refresh_tokens;
DROP TABLE IF EXISTS identity.oauth_authorization_codes;
DROP TABLE IF EXISTS identity.oauth_clients;
DROP TABLE IF EXISTS identity.customers;
DROP TABLE IF EXISTS identity.admin_user_roles;
DROP TABLE IF EXISTS identity.roles;
DROP TABLE IF EXISTS identity.admin_users;
DROP SCHEMA IF EXISTS identity;
