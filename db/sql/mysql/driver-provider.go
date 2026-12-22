package mysql

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"

	gdriver "github.com/dolthub/go-mysql-server/driver"
	"github.com/dolthub/go-mysql-server/sql"
)

// contextDatabaseProvider is a stateless catalog that resolves each command's
// transaction from its SQL context, avoiding per-connection provider allocation
// when a driver borrows a shared engine.
var contextDatabaseProvider sql.DatabaseProvider = &databaseProvider{}

// DriverProvider implements the Provider interface for the sql driver.
type DriverProvider struct {
	// ctx is the context used by Resolve to build the database provider.
	ctx context.Context
	// sql is the storage transaction bound to contexts built by this provider.
	sql *Tx
	// bgCtx caches context.WithValue(context.Background(), transactionContextKey{}, sql).
	bgCtx atomic.Pointer[context.Context]
	// mtx guards cachedDSN, cachedDBName, and parsedDSNs.
	mtx sync.Mutex
	// cachedDSN is the first non-empty DSN parsed by this provider.
	cachedDSN string
	// cachedDBName is the database name parsed from cachedDSN.
	cachedDBName string
	// parsedDSNs caches additional DSNs when a provider serves more than one DSN.
	parsedDSNs map[string]string
}

// NewDriverProvider constructs a driver provider.
//
// ctx is used for the Resolve() function.
func NewDriverProvider(ctx context.Context, sqlTx *Tx) *DriverProvider {
	return &DriverProvider{ctx: ctx, sql: sqlTx}
}

// Resolve is called in OpenConnector to lookup the database with the given name.
func (p *DriverProvider) Resolve(name string, options *gdriver.Options) (string, sql.DatabaseProvider, error) {
	// Validate and cache the database name for this DSN so Connect skips reparsing.
	if _, err := p.dbNameForDSN(name); err != nil {
		return "", nil, err
	}

	// Reuse the stateless context-backed catalog when borrowing an existing engine.
	if options != nil && options.Engine != nil {
		return name, contextDatabaseProvider, nil
	}

	// Build a transaction-bound catalog for drivers that construct their own engine.
	catalog, err := p.sql.BuildDatabaseProvider(p.ctx)
	if err != nil {
		return "", nil, err
	}
	return name, catalog, nil
}

// NewSession builds a session for the connection.
func (p *DriverProvider) NewSession(
	ctx context.Context,
	id uint32,
	conn *gdriver.Connector,
) (sql.Session, error) {
	// Reuse the protocol client's session without retaining a storage transaction.
	if ctx != nil {
		if session, ok := ctx.Value(sessionContextKey{}).(sql.Session); ok && session != nil {
			return session, nil
		}
	}

	// Resolve the connection's initial database name from the cached DSN entry.
	dbName, err := p.dbNameForDSN(conn.DSN())
	if err != nil {
		return nil, err
	}

	// Format the client address on the stack to avoid a temporary decimal string.
	var addrBuf [12]byte
	addrBuf[0] = '#'
	addr := string(strconv.AppendUint(addrBuf[:1], uint64(id), 10))

	// Give standalone driver clients their own engine session with the DSN database selected.
	session := sql.NewBaseSessionWithClientServerWithVariables(
		conn.Server(),
		sql.Client{
			Address: addr,
		},
		id,
		conn.EngineVariables(),
	)
	if dbName != "" {
		session.SetCurrentDatabase(dbName)
	}
	return session, nil
}

// NewContext constructs the SQL context for the conn.
func (p *DriverProvider) NewContext(
	ctx context.Context,
	conn *gdriver.Conn,
	opts ...sql.ContextOption,
) (*sql.Context, error) {
	return sql.NewContext(p.withTransaction(ctx), opts...), nil
}

// dbNameForDSN returns the cached database name for dsn, parsing it once on miss.
func (p *DriverProvider) dbNameForDSN(dsn string) (string, error) {
	// Treat an empty DSN as having no initial database without taking the lock.
	if dsn == "" {
		return "", nil
	}

	// Check the inline single-DSN slot and overflow map before parsing.
	p.mtx.Lock()
	if p.cachedDSN == dsn {
		dbName := p.cachedDBName
		p.mtx.Unlock()
		return dbName, nil
	}
	if dbName, ok := p.parsedDSNs[dsn]; ok {
		p.mtx.Unlock()
		return dbName, nil
	}
	p.mtx.Unlock()

	// Parse the DSN outside the mutex.
	dbName, err := parseDSN(dsn)
	if err != nil {
		return "", err
	}

	// Store the parsed database name in the inline slot or overflow map.
	p.mtx.Lock()
	if p.cachedDSN == "" {
		p.cachedDSN = dsn
		p.cachedDBName = dbName
	} else if p.cachedDSN != dsn {
		if p.parsedDSNs == nil {
			p.parsedDSNs = make(map[string]string)
		}
		p.parsedDSNs[dsn] = dbName
	}
	p.mtx.Unlock()
	return dbName, nil
}

// withTransaction binds p.sql to ctx, reusing a cached wrapper for background contexts.
func (p *DriverProvider) withTransaction(ctx context.Context) context.Context {
	// Reuse the cached background transaction context for non-cancelable calls.
	if ctx == nil || ctx == context.Background() {
		if cached := p.bgCtx.Load(); cached != nil {
			return *cached
		}
		wrapped := context.WithValue(context.Background(), transactionContextKey{}, p.sql)
		p.bgCtx.Store(&wrapped)
		return wrapped
	}

	// Wrap caller contexts directly so cancellation and request values pass through.
	return context.WithValue(ctx, transactionContextKey{}, p.sql)
}

// _ is a type assertion
var (
	_ gdriver.ProviderWithContextBuilder = (*DriverProvider)(nil)
	_ gdriver.ProviderWithSessionBuilder = (*DriverProvider)(nil)
)
