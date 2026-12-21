package scheduler

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"
)

var (
	ErrUnauthorized  = errors.New("unknown demo identity")
	ErrNotFound      = errors.New("record not found")
	ErrInvalid       = errors.New("invalid scheduling request")
	ErrUnavailable   = errors.New("workshop or vehicle unavailable")
	ErrKeyReuse      = errors.New("key already used for a different booking")
	ErrStale         = errors.New("appointment version has changed")
	ErrNotChangeable = errors.New("appointment has started or was cancelled")
	ErrBusy          = errors.New("diary temporarily unavailable")
)

func lookupError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return dbError(err)
}

// Only known reservation conflicts are business errors. Other integrity
// failures (including outbox errors) must surface as server failures.
func dbError(err error) error {
	if err == nil {
		return nil
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23P01":
			switch pg.ConstraintName {
			case "technician_overlap", "bay_overlap", "vehicle_overlap":
				return ErrUnavailable
			}
		case "40001", "40P01", "53300", "55P03", "57014", "57P01", "57P02", "57P03":
			return ErrBusy
		}
		if strings.HasPrefix(pg.Code, "08") {
			return ErrBusy
		}
	}
	var connection *pgconn.ConnectError
	var network net.Error
	if errors.As(err, &connection) || errors.As(err, &network) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, pgconn.ErrConnClosed) || errors.Is(err, puddle.ErrClosedPool) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return ErrBusy
	}
	return err
}
