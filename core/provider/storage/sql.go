package storage

import (
	"context"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	block_store_sql "github.com/s4wave/spacewave/db/block/store/sql"
	"github.com/sirupsen/logrus"
)

// CheckSQLLocation creates the location's blocks table when missing, then
// writes and reads back a probe block, classifying the first failure.
func CheckSQLLocation(
	ctx context.Context,
	location *account_settings.SqlLocation,
	creds *block_store_s3.Credentials,
	maxConns int,
) *block_store_s3.CheckResult {
	return block_store_sql.Check(ctx, SQLConfig(location, creds, maxConns))
}

// BuildSQLBlockStore opens the block store's rows in the location's blocks
// table, creating the table when missing.
func BuildSQLBlockStore(
	ctx context.Context,
	le *logrus.Entry,
	location *account_settings.SqlLocation,
	blockStoreID string,
	creds *block_store_s3.Credentials,
	maxConns int,
) (BackendStore, error) {
	// Open the database and ensure its blocks table exists.
	conf := SQLConfig(location, creds, maxConns)
	db, err := block_store_sql.Open(conf)
	if err != nil {
		return nil, err
	}
	if err := block_store_sql.EnsureTable(ctx, db, conf.Table); err != nil {
		_ = db.Close()
		return nil, err
	}

	// Scope the SQL store to this block store's rows.
	return block_store_sql.NewStore(le, db, conf.Table, blockStoreID), nil
}

// SQLConfig builds a block_store_sql.Config from location and credentials.
func SQLConfig(
	location *account_settings.SqlLocation,
	creds *block_store_s3.Credentials,
	maxConns int,
) *block_store_sql.Config {
	return &block_store_sql.Config{
		Host:          location.GetHost(),
		Port:          location.GetPort(),
		Database:      location.GetDatabase(),
		User:          creds.GetAccessKeyId(),
		Password:      creds.GetSecretAccessKey(),
		Table:         location.BlocksTable(),
		TLS:           location.GetTls(),
		TLSCertSHA256: location.GetTlsCertSha256(),
		MaxConns:      maxConns,
	}
}
