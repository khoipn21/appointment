// Package notify delivers committed appointment changes to the local Mailpit inbox.
package notify

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const dbTimeout = 2 * time.Second

type job struct {
	id            int64
	attempts      int
	obsolete      bool
	appointmentID string
	kind          string
	recipient     string
	startsAt      time.Time
	dealership    string
	timeZone      string
	service       string
}

type outcome string

const (
	delivered  outcome = "delivered"
	superseded outcome = "superseded"
	failed     outcome = "failed"
	retry      outcome = "retry"
)

// Run drains the outbox until cancellation. A crash after SMTP acceptance but
// before acknowledgement can cause a repeat delivery with the same Message-ID.
func Run(ctx context.Context, pool *pgxpool.Pool, addr string, logger *slog.Logger) {
	host, ok := mailpitHost(addr)
	if !ok {
		logger.Error("notifications disabled: expected local Mailpit on port 1025")
		return
	}

	poll := time.NewTicker(500 * time.Millisecond)
	defer poll.Stop()
	for ctx.Err() == nil {
		if processNext(ctx, pool, host, logger) {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		}
	}
}

// Only successful work warrants an immediate next claim. Never log database or
// SMTP errors verbatim: both can contain recipient or appointment details.
func processNext(ctx context.Context, pool *pgxpool.Pool, host string, logger *slog.Logger) bool {
	j, err := claim(ctx, pool)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, pgx.ErrNoRows) {
			logger.Error("notification claim failed")
		}
		return false
	}

	result := superseded
	if !j.obsolete {
		result = deliveryOutcome(j.send(ctx, host))
	}
	if err := j.finish(ctx, pool, result); err != nil {
		logger.Error("notification acknowledgement failed", "outcome", result, "attempt", j.attempts)
		return false
	}

	switch result {
	case retry:
		logger.Warn("notification deferred", "attempt", j.attempts, "delay", retryDelay(j.attempts))
	case failed:
		logger.Error("notification permanently rejected", "attempt", j.attempts)
	default:
		logger.Info("notification processed", "outcome", result, "attempt", j.attempts)
		return true
	}
	return false
}

func claim(ctx context.Context, pool *pgxpool.Pool) (job, error) {
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()

	// One autocommitted statement leases the next due job. A dead worker's
	// lease expires without cleanup; each new claim increments its generation.
	var j job
	err := pool.QueryRow(ctx, `
		WITH next_job AS (
			SELECT id FROM notification_jobs
			WHERE delivered_at IS NULL AND failed_at IS NULL AND superseded_at IS NULL
			  AND available_at <= now()
			ORDER BY available_at, id
			LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE notification_jobs AS j
		SET attempts = attempts + 1, available_at = now() + interval '15 seconds'
		FROM next_job WHERE j.id = next_job.id
		RETURNING j.id, j.attempts`).Scan(&j.id, &j.attempts)
	if err != nil {
		return job{}, err
	}

	// Read the appointment in a fresh snapshot after releasing the claim lock.
	// A later change cannot recall an SMTP transfer already in flight.
	err = pool.QueryRow(ctx, `
		SELECT j.version <> a.version, j.appointment_id::text, j.kind, j.recipient,
		       j.starts_at, j.dealership_name, j.time_zone, j.service_name
		FROM notification_jobs AS j JOIN appointments AS a ON a.id = j.appointment_id
		WHERE j.id = $1 AND j.attempts = $2 AND j.available_at > now()
		  AND j.delivered_at IS NULL AND j.failed_at IS NULL AND j.superseded_at IS NULL`,
		j.id, j.attempts).Scan(&j.obsolete, &j.appointmentID, &j.kind, &j.recipient,
		&j.startsAt, &j.dealership, &j.timeZone, &j.service)
	return j, err
}

func retryDelay(attempt int) time.Duration {
	return time.Second << min(attempt-1, 3)
}

var errLeaseLost = errors.New("notification lease no longer current")

func (j *job) finish(ctx context.Context, pool *pgxpool.Pool, result outcome) error {
	// Give an accepted message a bounded chance to be recorded during shutdown.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbTimeout)
	defer cancel()
	tag, err := pool.Exec(ctx, `
		UPDATE notification_jobs SET
			delivered_at = CASE WHEN $3 = 'delivered' THEN now() END,
			failed_at = CASE WHEN $3 = 'failed' THEN now() END,
			superseded_at = CASE WHEN $3 = 'superseded' THEN now() END,
			available_at = CASE WHEN $3 = 'retry' THEN now() + $4::int * interval '1 second'
			                    ELSE available_at END
		WHERE id = $1 AND attempts = $2
		  AND delivered_at IS NULL AND failed_at IS NULL AND superseded_at IS NULL`,
		j.id, j.attempts, string(result), int(retryDelay(j.attempts)/time.Second))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errLeaseLost
	}
	return nil
}
