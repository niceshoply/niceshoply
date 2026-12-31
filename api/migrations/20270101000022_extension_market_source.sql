-- owner: extension
-- spec: REQ-NICESHOPLY-055, REQ-MARKET-006, RFC-2027-008, ADR-012

-- +goose Up
-- M5-03 / RFC-2027-008：扩展包来源追加 market（Market 在线来源，按 market_listing_id 下载并校验 checksum/signature）。
-- 仅放宽 extension.installation_versions.source_type 的 CHECK 约束以容纳 'market'，无业务 DML；
-- 既有来源（local_dir/zip_file/git/registry/manifest）语义不变。
ALTER TABLE extension.installation_versions
    DROP CONSTRAINT IF EXISTS installation_versions_source_type_check;
ALTER TABLE extension.installation_versions
    ADD CONSTRAINT installation_versions_source_type_check
    CHECK (source_type IN ('local_dir', 'zip_file', 'git', 'registry', 'manifest', 'market'));

-- +goose Down
ALTER TABLE extension.installation_versions
    DROP CONSTRAINT IF EXISTS installation_versions_source_type_check;
ALTER TABLE extension.installation_versions
    ADD CONSTRAINT installation_versions_source_type_check
    CHECK (source_type IN ('local_dir', 'zip_file', 'git', 'registry', 'manifest'));
