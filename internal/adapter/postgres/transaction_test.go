package postgres

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type rollbackTx struct {
	pgx.Tx
	err         error
	ctxErr      error
	hasDeadline bool
}

func (tx *rollbackTx) Rollback(ctx context.Context) error {
	tx.ctxErr = ctx.Err()
	_, tx.hasDeadline = ctx.Deadline()
	return tx.err
}
func TestRollbackAfterCancellationAndErrorLogging(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		logged bool
	}{
		{name: "success"}, {name: "already closed", err: pgx.ErrTxClosed}, {name: "failure", err: errors.New("rollback failed"), logged: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			tx := &rollbackTx{err: test.err}
			rollbackTransaction(ctx, tx)
			if tx.ctxErr != nil || !tx.hasDeadline {
				t.Fatalf("cleanup context error=%v, deadline=%t", tx.ctxErr, tx.hasDeadline)
			}
			if got := strings.Contains(output.String(), "rollback failed"); got != test.logged {
				t.Fatalf("unexpected log: %s", output.String())
			}
		})
	}
}
