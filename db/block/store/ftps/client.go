// Package block_store_ftps stores the objects of a block_store_s3.PackStore
// on an FTP server over explicit TLS (AUTH TLS), the protocol of
// curl --ssl-reqd ftp://.
package block_store_ftps

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"io"
	"net"
	"net/textproto"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jlaffaye/ftp"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block/store/lanes"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// interactiveReserve is how many slots refill and background calls leave for
// urgent and interactive calls, so a request never waits behind a pool full
// of them.
const interactiveReserve = 2

// DefaultMaxSessions is the default most sessions open at once from this
// client, spares included: the limit of ten sessions per client host that
// servers such as ProFTPD enforce.
const DefaultMaxSessions = 10

// DefaultConnsPerLogin is the default most sessions open at once on one
// login: the server's limit of ten per user, less one session of headroom.
const DefaultConnsPerLogin = 9

// fullBackoff is the longest wait between dials while the server reports that
// its session limit is reached.
const fullBackoff = 2 * time.Second

// dialTimeout bounds connecting, the TLS handshake and each data connection.
const dialTimeout = 30 * time.Second

// quitTimeout bounds the wait for the server to end a session after QUIT. The
// server answers and closes in one round trip. A server that does neither in
// time is taken to have ended it, and the connection is dropped.
const quitTimeout = 5 * time.Second

// tempPrefix starts the name of an object being written. ListObjects skips
// such names.
const tempPrefix = ".tmp-"

// Client is a block_store_s3.ObjectStore on an FTPS server.
//
// A bucket is a directory relative to the login directory, and a key is a
// slash path below it. Missing directories are created on write. Each call
// takes one control connection from a pool of Config.Conns, so that many calls
// run in parallel, and a call whose connection dropped redials once. The pool
// serves calls by the read class of their context (block.ReadClassOf), as
// lanes.Pool describes.
//
// The FTP commands do not take a context: ctx bounds the wait for a
// connection, and a started command runs until the server answers or the
// connection times out.
type Client struct {
	// conf is the configuration with Addr carrying a port.
	conf Config
	// tlsConf verifies the server and caches TLS sessions, which some servers
	// require the data connections to resume.
	tlsConf *tls.Config
	// pool holds the slots: each slot is bound to one login and holds a
	// logged in session, or none when it must dial before use.
	pool *lanes.Pool[*slot]
	// total holds one token for each session open or being dialed, spares
	// included, which bounds the sessions from this client.
	total chan struct{}
	// tokens holds the same per login, which bounds the sessions on a login.
	tokens []chan struct{}
	// quits tracks the logouts released sessions run in the background,
	// each until the server ends its session, so Close can wait for them.
	quits sync.WaitGroup
	// sizesMtx guards sizes.
	sizesMtx sync.RWMutex
	// sizes holds the sizes of the objects seen by ListObjects and PutObject,
	// which tell a range read whether it reaches the end of the object.
	sizes map[string]int64
}

// slot is a pool entry. conn and spare each hold a token of the slot's login.
type slot struct {
	// login indexes the Config logins.
	login int
	// conn is the logged in session, or nil.
	conn *ftp.ServerConn
	// spare delivers the session dialed ahead for a range read that ends
	// its session early, or nil when none is being dialed. It receives nil
	// when the dial failed.
	spare chan *ftp.ServerConn
	// lease is the pool's grant of the slot to the call holding it.
	lease *lanes.Lease[*slot]
}

// NewClient builds a Client. It connects lazily, on the first call. It
// panics when conf has no logins.
func NewClient(conf Config) *Client {
	// Refuse a configuration without a login.
	if len(conf.Logins) == 0 {
		panic("block_store_ftps: no logins")
	}

	// Default the port and the TLS configuration.
	if _, _, err := net.SplitHostPort(conf.Addr); err != nil {
		conf.Addr = net.JoinHostPort(conf.Addr, "21")
	}
	tlsConf := &tls.Config{}
	if conf.TLSConfig != nil {
		tlsConf = conf.TLSConfig.Clone()
	}
	if tlsConf.ServerName == "" {
		tlsConf.ServerName, _, _ = net.SplitHostPort(conf.Addr)
	}
	if tlsConf.ClientSessionCache == nil {
		tlsConf.ClientSessionCache = tls.NewLRUClientSessionCache(0)
	}

	// Pool one slot fewer than the session cap and than each login allows, so
	// a spare has room, and split the slots across the logins evenly.
	limit := conf.ConnsPerLogin
	if limit <= 0 {
		limit = DefaultConnsPerLogin
	}
	maxSessions := conf.MaxSessions
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessions
	}
	n := min(max(limit-1, 1)*len(conf.Logins), max(maxSessions-1, 1))

	// Build the slots and the session tokens of each login.
	slots := make([]*slot, n)
	for i := range slots {
		slots[i] = &slot{login: i % len(conf.Logins)}
	}
	c := &Client{conf: conf, tlsConf: tlsConf, pool: lanes.New(slots, interactiveReserve), total: make(chan struct{}, maxSessions)}
	for range conf.Logins {
		c.tokens = append(c.tokens, make(chan struct{}, limit))
	}
	return c
}

// Conns returns the number of pooled sessions, the concurrency the pool can
// serve.
func (c *Client) Conns() int {
	return c.pool.Len()
}

// Close waits for running calls and logs out every session. A later call
// dials again.
func (c *Client) Close() {
	c.pool.WithAll(func(l *lanes.Lease[*slot]) {
		l.Lane.lease = l
		c.drop(l.Lane)
	}, c.quits.Wait)
}

// PutObject writes the object under a temporary name in its directory and
// renames it into place, so a reader never sees it partly written. Where the
// server refuses to rename over an existing object, replace swaps the two, which
// leaves a moment without the object.
func (c *Client) PutObject(ctx context.Context, bucket, key string, data []byte, _ string) error {
	// Name the temporary file beside the object.
	name := path.Join(bucket, key)
	dir, base := path.Split(name)
	tag := make([]byte, 8)
	_, _ = rand.Read(tag)
	tmp := dir + tempPrefix + hex.EncodeToString(tag) + "-" + base

	// Store and rename on one connection, and record the size only once the
	// object is in place.
	err := c.do(ctx, func(conn *ftp.ServerConn, _ *slot) error {
		// Upload the temporary file, creating the directories it needs.
		err := conn.Stor(tmp, bytes.NewReader(data))
		if isReply(err) {
			makeDirs(conn, dir)
			err = conn.Stor(tmp, bytes.NewReader(data))
		}
		if err != nil {
			return errors.Wrap(err, "store "+name)
		}

		// Rename it into place, replacing an object the server will not
		// rename over.
		err = conn.Rename(tmp, name)
		if isReply(err) {
			err = replace(conn, tmp, name, tmp+".old")
		}
		if err != nil {
			_ = conn.Delete(tmp)
			return errors.Wrap(err, "rename "+name)
		}
		return nil
	})
	if err == nil {
		c.setSize(name, int64(len(data)))
	}
	return err
}

// replace renames tmp to name on a server that refuses to rename over the object
// there. The object waits under old meanwhile and returns when the rename fails,
// so a failed write never costs the object it was to replace.
func replace(conn *ftp.ServerConn, tmp, name, old string) error {
	// Move the object aside. The server refuses when there is none.
	if err := conn.Rename(name, old); err != nil && !isReply(err) {
		return err
	}

	// Rename the new object into place, or put the old one back.
	if err := conn.Rename(tmp, name); err != nil {
		_ = conn.Rename(old, name)
		return err
	}
	_ = conn.Delete(old)
	return nil
}

// GetObject reads the whole object. Packfile readers read whole objects only
// to decode them, so the body is held in memory and the connection returns to
// the pool at once.
func (c *Client) GetObject(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	// Download the object whole on one connection.
	name := path.Join(bucket, key)
	var data []byte
	err := c.do(ctx, func(conn *ftp.ServerConn, _ *slot) error {
		// Start the download.
		resp, err := conn.Retr(name)
		if err != nil {
			return notFound(err, name)
		}

		// Read it to the end and close the transfer.
		data, err = io.ReadAll(resp)
		if cerr := resp.Close(); err == nil {
			err = cerr
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// GetObjectRange reads length bytes from offset off with REST and RETR, then
// closes the data connection, which ends the transfer early. A server that
// ends the session on the early close, as ProFTPD does, spends the session,
// so a range that does not reach the end of the object, as far as the sizes
// seen by ListObjects and PutObject say, starts dialing the slot's
// replacement before it reads, and the next call finds it ready.
func (c *Client) GetObjectRange(ctx context.Context, bucket, key string, off int64, length int) ([]byte, error) {
	// Read the range on one connection.
	name := path.Join(bucket, key)
	var out []byte
	err := c.do(ctx, func(conn *ftp.ServerConn, s *slot) error {
		// Dial the replacement while the transfer runs, unless the range
		// reaches the end of the object and ends the transfer by itself.
		if size, ok := c.getSize(name); !ok || off+int64(length) < size {
			c.startSpare(ctx, s)
		}

		// Start the download at the offset.
		resp, err := conn.RetrFrom(name, uint64(off)) //nolint:gosec // offsets are not negative.
		if err != nil {
			return notFound(err, name)
		}

		// Read the range.
		buf := make([]byte, length)
		n, err := io.ReadFull(resp, buf)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			_ = resp.Close()
			return err
		}
		out = buf[:n]

		// Close the transfer. Closing it early, before the object ends,
		// aborts it: some servers answer with a reply, others, such as
		// ProFTPD over TLS, end the session, which spends the connection
		// but not the range already read.
		if err := resp.Close(); err != nil && !isReply(err) {
			return errSpent
		}
		return nil
	})
	if len(out) == 0 {
		out = nil
	}
	return out, err
}

// listedObject is one object a listing found.
type listedObject struct {
	key  string
	size int64
}

// ListObjects calls fn with the key and size of every object whose key starts
// with prefix, walking the directories depth first in name order. Temporary
// files of unfinished writes are skipped. A missing directory lists nothing.
//
// fn runs once the whole listing succeeded, without a connection, so fn sees no
// object twice when the walk starts over on a fresh connection, and an error of
// fn ends the listing rather than the connection.
func (c *Client) ListObjects(ctx context.Context, bucket, prefix string, fn func(key string, size int64) error) error {
	// Walk the directories on one connection.
	dir, _ := path.Split(prefix)
	var objects []listedObject
	err := c.do(ctx, func(conn *ftp.ServerConn, _ *slot) error {
		var err error
		objects, err = walk(conn, bucket, dir, prefix, nil)
		return err
	})
	if err != nil {
		return err
	}

	// Remember the sizes for the range reads, and report the objects.
	for _, o := range objects {
		c.setSize(path.Join(bucket, o.key), o.size)
		if err := fn(o.key, o.size); err != nil {
			return err
		}
	}
	return nil
}

// walk lists the directory dir of bucket, appending the files whose keys start
// with prefix to out and descending into the directories that may hold some.
//
// Invariant: a listing the server refused never reads as an empty directory,
// since a pack store drops every pack a listing lacks. Only a directory its
// parent does not name lists nothing.
func walk(conn *ftp.ServerConn, bucket, dir, prefix string, out []listedObject) ([]listedObject, error) {
	// List the directory in name order.
	name := path.Join(bucket, dir)
	entries, err := conn.List(name)
	if isReply(err) {
		gone, merr := missing(conn, name)
		if merr != nil {
			return nil, merr
		}
		if gone {
			return out, nil
		}
	}
	if err != nil {
		return nil, errors.Wrap(err, "list "+name)
	}
	slices.SortFunc(entries, func(a, b *ftp.Entry) int { return strings.Compare(a.Name, b.Name) })

	// Visit each file and descend into each directory under the prefix.
	for _, entry := range entries {
		name := path.Base(entry.Name)
		if name == "." || name == ".." || strings.HasPrefix(name, tempPrefix) {
			continue
		}
		key := dir + name
		switch entry.Type {
		case ftp.EntryTypeFile:
			if strings.HasPrefix(key, prefix) {
				out = append(out, listedObject{key: key, size: int64(entry.Size)}) //nolint:gosec // sizes fit int64.
			}
		case ftp.EntryTypeFolder:
			sub := key + "/"
			if strings.HasPrefix(sub, prefix) || strings.HasPrefix(prefix, sub) {
				if out, err = walk(conn, bucket, sub, prefix, out); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}

// missing reports whether the directory dir does not exist, for a dir the server
// refused to list. Servers answer a missing directory, a denied one and a failed
// read with the same codes, so it asks the nearest directory above that lists.
func missing(conn *ftp.ServerConn, dir string) (bool, error) {
	// The login directory and the root always exist.
	parent, name := path.Dir(dir), path.Base(dir)
	if parent == dir || dir == "" {
		return false, nil
	}
	if parent == "." {
		parent = ""
	}

	// Look for the directory in its parent, or for the parent above.
	entries, err := conn.List(parent)
	if isReply(err) {
		return missing(conn, parent)
	}
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(entries, func(e *ftp.Entry) bool { return path.Base(e.Name) == name }), nil
}

// DeleteObject removes the object. A missing object counts as deleted.
func (c *Client) DeleteObject(ctx context.Context, bucket, key string) error {
	name := path.Join(bucket, key)
	c.deleteSize(name)
	return c.do(ctx, func(conn *ftp.ServerConn, _ *slot) error {
		if err := conn.Delete(name); err != nil && !isReply(err) {
			return err
		}
		return nil
	})
}

// MoveObject renames the object to another key on the server, creating the
// directories the new key needs; no byte passes through the client. A move
// whose source is gone counts as done when the destination exists, so a
// repeated move succeeds.
func (c *Client) MoveObject(ctx context.Context, bucket, from, to string) error {
	// Rename on one connection.
	src, dst := path.Join(bucket, from), path.Join(bucket, to)
	err := c.do(ctx, func(conn *ftp.ServerConn, _ *slot) error {
		// Rename, or find why the server refused: the source gone, or the
		// destination's directory missing.
		err := conn.Rename(src, dst)
		if !isReply(err) {
			return errors.Wrap(err, "move "+src)
		}
		if _, serr := conn.FileSize(src); serr != nil {
			if !unavailable(serr) {
				return serr
			}
			if _, derr := conn.FileSize(dst); !unavailable(derr) {
				return derr
			}
			return errors.Wrap(block_store_s3.ErrNotFound, "move "+src)
		}

		// Create the destination's directory and rename again.
		makeDirs(conn, path.Dir(dst))
		return errors.Wrap(conn.Rename(src, dst), "move "+src)
	})

	// Carry the known size to the new key.
	c.moveSize(src, dst, err == nil)
	return err
}

// getSize returns the cached object size for name.
func (c *Client) getSize(name string) (int64, bool) {
	c.sizesMtx.RLock()
	size, ok := c.sizes[name]
	c.sizesMtx.RUnlock()
	return size, ok
}

// setSize records the cached object size for name.
func (c *Client) setSize(name string, size int64) {
	c.sizesMtx.Lock()
	if c.sizes == nil {
		c.sizes = make(map[string]int64)
	}
	c.sizes[name] = size
	c.sizesMtx.Unlock()
}

// deleteSize drops any cached size for name.
func (c *Client) deleteSize(name string) {
	c.sizesMtx.Lock()
	delete(c.sizes, name)
	c.sizesMtx.Unlock()
}

// moveSize transfers a cached size from src to dst on success, or clears both.
func (c *Client) moveSize(src, dst string, moved bool) {
	// Update both keys atomically under the write lock.
	c.sizesMtx.Lock()
	size, ok := c.sizes[src]
	delete(c.sizes, src)
	if ok && moved {
		if c.sizes == nil {
			c.sizes = make(map[string]int64)
		}
		c.sizes[dst] = size
	} else {
		delete(c.sizes, dst)
	}
	c.sizesMtx.Unlock()
}

// errSpent is returned by a do callback that finished its work but left the
// connection unusable.
var errSpent = errors.New("ftps connection spent")

// do runs fn on a pooled connection. When fn fails on the connection itself,
// rather than with a server reply, it runs once more on a fresh connection,
// since an idle connection the server closed fails only on first use. When fn
// returns errSpent, the connection is dropped and do returns nil.
func (c *Client) do(ctx context.Context, fn func(conn *ftp.ServerConn, s *slot) error) error {
	// Take a slot with a connection from the pool.
	s, err := c.acquire(ctx)
	if err != nil {
		return err
	}
	conn := s.conn

	// Retry on a fresh connection when the pooled one failed. The new
	// connection keeps the slot's token, so it dials once the server has
	// ended the old session, or quitTimeout after QUIT.
	err = fn(conn, s)
	if err != nil && err != errSpent && !isReply(err) {
		_ = conn.Quit()
		conn, err = c.dial(ctx, s.login)
		if err == nil {
			s.conn = conn
			err = fn(conn, s)
		} else {
			s.conn = nil
			c.free(s.login)
		}
	}

	// Return the slot, dropping a failed or spent connection.
	c.release(s, err)
	if err == errSpent {
		return nil
	}
	return err
}

// takeSlot waits for a slot in the read class of ctx and records its lease.
func (c *Client) takeSlot(ctx context.Context) (*slot, error) {
	l, err := c.pool.Take(ctx, nil)
	if err != nil {
		return nil, err
	}
	l.Lane.lease = l
	return l.Lane, nil
}

// acquire takes a slot and gives it a connection: the spare dialed for it, or
// a new dial. On error the slot is already back in the pool.
func (c *Client) acquire(ctx context.Context) (*slot, error) {
	// Wait for a slot the call's read class may take.
	s, err := c.takeSlot(ctx)
	if err != nil {
		return nil, err
	}
	if s.conn != nil {
		return s, nil
	}

	// Wait for the spare dialed while the last session ran.
	if s.spare != nil {
		select {
		case s.conn = <-s.spare:
			s.spare = nil
			if s.conn == nil {
				c.free(s.login)
			}
		case <-ctx.Done():
			c.pool.Put(s.lease)
			return nil, context.Cause(ctx)
		}
		if s.conn != nil {
			return s, nil
		}
	}

	// Dial the empty slot under a token of its login.
	if err := c.take(ctx, s.login); err != nil {
		c.pool.Put(s.lease)
		return nil, err
	}
	conn, err := c.dial(ctx, s.login)
	if err != nil {
		c.free(s.login)
		c.pool.Put(s.lease)
		return nil, err
	}
	s.conn = conn
	return s, nil
}

// release returns a slot to the pool, keeping its connection unless err shows
// the connection failed or spent. A connection that outlived its range read
// makes the spare dialed for it surplus. Each logout runs in the background,
// so the call does not wait for the server to end the session.
func (c *Client) release(s *slot, err error) {
	login := s.login
	if conn := s.conn; conn != nil && err != nil && !isReply(err) {
		s.conn = nil
		c.quits.Go(func() { c.quit(login, conn) })
	}
	if spare := s.spare; s.conn != nil && spare != nil {
		s.spare = nil
		c.quits.Go(func() { c.discard(login, spare) })
	}
	c.pool.Put(s.lease)
}

// startSpare dials a replacement for the slot's session in the background,
// when its login has a session to spare. The dial is bounded by dialTimeout.
// A slot held by a refill or background call dials no spare: the sessions to
// spare are few, and an interactive call that finds them taken waits a round
// trip for a session to close before it can dial its own.
func (c *Client) startSpare(ctx context.Context, s *slot) {
	// Dial one spare per slot, for an interactive call, while the login
	// has a session to spare.
	if s.spare != nil || s.lease.Capped {
		return
	}
	if !c.tryTake(s.login) {
		return
	}

	// Dial in the background into a channel the next call waits on.
	spare := make(chan *ftp.ServerConn, 1)
	s.spare = spare
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*dialTimeout)
	go func() {
		defer cancel()
		conn, err := c.dial(ctx, s.login)
		if err != nil {
			conn = nil
		}
		spare <- conn
	}()
}

// discard closes the spare session and frees its token.
func (c *Client) discard(login int, spare chan *ftp.ServerConn) {
	if conn := <-spare; conn != nil {
		_ = conn.Quit()
	}
	c.free(login)
}

// quit logs out conn and frees its tokens. Quit returns once the server has
// ended the session, or after quitTimeout, so the tokens are free at the
// server too.
func (c *Client) quit(login int, conn *ftp.ServerConn) {
	_ = conn.Quit()
	c.free(login)
}

// drop logs out the sessions of a slot held by the caller.
func (c *Client) drop(s *slot) {
	if s.conn != nil {
		c.quit(s.login, s.conn)
		s.conn = nil
	}
	if s.spare != nil {
		c.discard(s.login, s.spare)
		s.spare = nil
	}
}

// take waits for a session token of the login and of the client.
func (c *Client) take(ctx context.Context, login int) error {
	select {
	case c.tokens[login] <- struct{}{}:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	select {
	case c.total <- struct{}{}:
		return nil
	case <-ctx.Done():
		<-c.tokens[login]
		return context.Cause(ctx)
	}
}

// tryTake takes the tokens of a session without waiting, and reports whether
// it did.
func (c *Client) tryTake(login int) bool {
	select {
	case c.tokens[login] <- struct{}{}:
	default:
		return false
	}
	select {
	case c.total <- struct{}{}:
		return true
	default:
		<-c.tokens[login]
		return false
	}
}

// free returns the tokens of a session of the login.
func (c *Client) free(login int) {
	<-c.total
	<-c.tokens[login]
}

// dial connects, upgrades to TLS with AUTH TLS, and logs in. While the server
// answers that its limit of sessions is reached, which another client of the
// host may cause, it waits with a growing delay and tries again until ctx ends.
func (c *Client) dial(ctx context.Context, login int) (*ftp.ServerConn, error) {
	wait := 100 * time.Millisecond
	for {
		conn, err := c.dialOnce(ctx, login)
		if err == nil || !isFull(err) {
			return conn, err
		}
		select {
		//gostyle:timer backoff
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, err
		}
		wait = min(2*wait, fullBackoff)
	}
}

// dialOnce makes one attempt to dial.
func (c *Client) dialOnce(ctx context.Context, login int) (*ftp.ServerConn, error) {
	// Connect and upgrade the control connection to TLS.
	conn, err := ftp.Dial(c.conf.Addr,
		ftp.DialWithDialFunc(c.dialFunc(ctx)),
		ftp.DialWithShutTimeout(dialTimeout),
		ftp.DialWithExplicitTLS(c.tlsConf),
	)
	if err != nil {
		return nil, errors.Wrap(err, "connect to "+c.conf.Addr)
	}

	// Log in. The error identifies the server, never the credentials.
	if err := conn.Login(c.conf.Logins[login].User, c.conf.Logins[login].Password); err != nil {
		_ = conn.Quit()
		return nil, errors.Wrap(err, "log in to "+c.conf.Addr)
	}
	return conn, nil
}

// dialFunc returns the dial function of one session. Its first call dials the
// control connection as a quitConn, so a token freed after Quit is free at the
// server too. The library dials each data connection through the same
// function and adds no TLS to what it returns, so later calls dial TCP and
// wrap it in TLS as the library does without a dial function.
func (c *Client) dialFunc(ctx context.Context) func(network, addr string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: dialTimeout}
	control := true
	return func(network, addr string) (net.Conn, error) {
		// Dial a data connection.
		if !control {
			conn, err := dialer.Dial(network, addr)
			if err != nil {
				return nil, err
			}
			return tls.Client(conn, c.tlsConf), nil
		}

		// Dial the control connection.
		control = false
		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return quitConn{conn}, nil
	}
}

// quitConn is the control connection of a session, below its TLS layer. The
// library closes it right after it writes QUIT, without reading the reply.
// Close reads until the server closes its end, which it does after it answers
// QUIT and ends the session, so the session no longer counts against the
// login's limit at the server when Close returns. quitTimeout bounds the wait.
type quitConn struct {
	net.Conn
}

// Close waits for the server's close, then closes. It reads in a plain loop:
// io.Copy would hand the connection to its WriteTo, whose generic fallback
// recurses into itself under goscript.
func (c quitConn) Close() error {
	_ = c.SetReadDeadline(time.Now().Add(quitTimeout))
	var buf [512]byte
	for {
		if _, err := c.Read(buf[:]); err != nil {
			break
		}
	}
	return c.Conn.Close()
}

// isFull reports whether err is the server's answer that it holds the most
// sessions it allows the user or the client host, sent at the greeting or the
// login, as "530 Sorry, the maximum number of clients (10) for this user are
// already connected".
func isFull(err error) bool {
	var reply *textproto.Error
	return errors.As(err, &reply) && (reply.Code == 530 || reply.Code == 421) &&
		strings.Contains(reply.Msg, "maximum number")
}

// makeDirs creates dir and each missing parent. The errors of directories
// that exist already are ignored. The retried write reports a real failure.
func makeDirs(conn *ftp.ServerConn, dir string) {
	dir = strings.TrimSuffix(dir, "/")
	for i := range len(dir) {
		if dir[i] == '/' && i > 0 {
			_ = conn.MakeDir(dir[:i])
		}
	}
	if dir != "" {
		_ = conn.MakeDir(dir)
	}
}

// isReply reports whether err is a reply of the server, which leaves the
// control connection usable, rather than a failure of the connection.
func isReply(err error) bool {
	var reply *textproto.Error
	return errors.As(err, &reply)
}

// notFound marks a permanent negative reply to a download as
// block_store_s3.ErrNotFound.
func notFound(err error, name string) error {
	if unavailable(err) {
		return errors.Wrap(block_store_s3.ErrNotFound, name)
	}
	return err
}

// unavailable reports whether err is the server's permanent answer that a file
// is not there.
func unavailable(err error) bool {
	var reply *textproto.Error
	return errors.As(err, &reply) && reply.Code == ftp.StatusFileUnavailable
}

// _ is a type assertion
var _ block_store_s3.ObjectMover = (*Client)(nil)
