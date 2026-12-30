// Package migrations 嵌入 SQL 迁移文件（goose 格式）。
package migrations

import "embed"

// FS 包含全部迁移 SQL。
//
//go:embed *.sql
var FS embed.FS
