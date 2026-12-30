package db

import (
	"database/sql"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// stdlibDB 将 pgx 连接池包装为 database/sql（供 goose 迁移使用）。
func stdlibDB(pool *pgxpool.Pool) *sql.DB {
	cfg := stdlib.RegisterConnConfig(pool.Config().ConnConfig)
	sqlDB, err := sql.Open("pgx", cfg)
	if err != nil {
		// 回退：不应发生；返回一个不可用的 DB 让迁移显式失败
		panic(err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetConnMaxLifetime(time.Minute)
	return sqlDB
}
