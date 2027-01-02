package sql_rpc_client

import (
	"database/sql/driver"
	"errors"
	"io"
	"testing"

	sql_rpc "github.com/s4wave/spacewave/db/sql/rpc"
)

// brokenQuery is a query stream that fails to send, or answers without rows.
type brokenQuery struct {
	sql_rpc.SRPCSqlOps_QueryClient
	// sendErr is the result of each send.
	sendErr error
	// closes counts the calls of Close.
	closes int
}

// Send returns sendErr.
func (q *brokenQuery) Send(*sql_rpc.SqlQueryRequest) error { return q.sendErr }

// Recv returns an empty response.
func (q *brokenQuery) Recv() (*sql_rpc.SqlQueryResponse, error) {
	return &sql_rpc.SqlQueryResponse{}, nil
}

// Close counts the call.
func (q *brokenQuery) Close() error {
	q.closes++
	return nil
}

// TestRowsReleaseBrokenStream checks that rows close their stream when it fails,
// since database/sql does not read or close them twice.
func TestRowsReleaseBrokenStream(t *testing.T) {
	for name, sendErr := range map[string]error{"send fails": errors.New("gone"), "no batch": nil} {
		t.Run(name, func(t *testing.T) {
			// The failed read releases the stream.
			client := &brokenQuery{sendErr: sendErr}
			r := newRows(client, nil)
			if err := r.Next(make([]driver.Value, 1)); err == nil || err == io.EOF {
				t.Fatalf("next = %v, want a failure", err)
			}
			if client.closes != 1 {
				t.Fatalf("stream closed %d times, want once", client.closes)
			}

			// The rows stay ended.
			if err := r.Next(make([]driver.Value, 1)); err != io.EOF {
				t.Fatalf("second next = %v, want io.EOF", err)
			}
		})
	}
}
