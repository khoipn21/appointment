package scheduler

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Lock order for every mutation: customer, dealership, then owned appointment.
// The customer lock serializes retries and use of a vehicle across dealerships.
// Each lock is a separate statement so the next read-committed snapshot sees
// any changes made by the preceding lock holder.
func (s *Store) write(ctx context.Context, customerID string, change func(pgx.Tx) (Appointment, string, error)) (Appointment, bool, error) {
	var a Appointment
	var kind string // Empty for a replay or an unchanged start.
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var recipient string
		err := tx.QueryRow(ctx, `SELECT email FROM customers WHERE id = $1 FOR UPDATE`, customerID).Scan(&recipient)
		if err != nil {
			return lookupError(err)
		}
		a, kind, err = change(tx)
		if err != nil || kind == "" {
			return err
		}
		return tx.QueryRow(ctx, `
			INSERT INTO notification_jobs (appointment_id, version, kind, recipient, starts_at,
			                               dealership_name, time_zone, service_name)
			SELECT a.id, a.version, $2, $3, a.starts_at, d.name, d.time_zone, s.name
			FROM appointments a
			JOIN dealerships d ON d.id = a.dealership_id
			JOIN services s ON s.id = a.service_id
			WHERE a.id = $1::text::uuid
			RETURNING id`, a.ID, kind, recipient).Scan(nil)
	})
	if err != nil {
		return Appointment{}, false, dbError(err)
	}
	return a, kind == "", nil
}

// ValidIdempotencyKey accepts 1–128 visible ASCII characters without spaces.
func ValidIdempotencyKey(key string) bool {
	if len(key) == 0 || len(key) > 128 {
		return false
	}
	for i := range len(key) {
		if key[i] < '!' || key[i] > '~' {
			return false
		}
	}
	return true
}

func (b Booking) matches(a *Appointment, original time.Time) bool {
	return b.VehicleID == a.VehicleID && b.DealershipID == a.DealershipID &&
		b.ServiceID == a.ServiceID && b.StartsAt.Equal(original)
}

// Book returns the current representation and whether this was a replay of
// the original intent, even if it has since been moved, cancelled or started.
func (s *Store) Book(ctx context.Context, customerID, key string, b Booking) (Appointment, bool, error) {
	if !ValidIdempotencyKey(key) || b.VehicleID == "" || b.DealershipID == "" || b.ServiceID == "" {
		return Appointment{}, false, ErrInvalid
	}
	return s.write(ctx, customerID, func(tx pgx.Tx) (Appointment, string, error) {
		a, original, err := scanAppointment(tx.QueryRow(ctx, `SELECT `+appointmentColumns+`
			FROM appointments WHERE customer_id = $1 AND idempotency_key = $2`, customerID, key))
		if err == nil {
			if !b.matches(&a, original) {
				return Appointment{}, "", ErrKeyReuse
			}
			return a, "", nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Appointment{}, "", err
		}
		err = tx.QueryRow(ctx, `SELECT 1 FROM dealerships WHERE id = $1 FOR UPDATE`, b.DealershipID).Scan(nil)
		if err != nil {
			return Appointment{}, "", lookupError(err)
		}
		choice, err := allocate(ctx, tx, customerID, b, s.now(), pgtype.UUID{})
		if err != nil {
			return Appointment{}, "", err
		}
		a, _, err = scanAppointment(tx.QueryRow(ctx, `
			INSERT INTO appointments (customer_id, vehicle_id, dealership_id, service_id, technician_id,
			                          bay_id, starts_at, ends_at, original_starts_at, idempotency_key)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $7, $9) RETURNING `+appointmentColumns,
			customerID, b.VehicleID, b.DealershipID, b.ServiceID, choice.technicianID,
			choice.bayID, choice.StartsAt, choice.EndsAt, key))
		return a, "confirmed", err
	})
}

func (s *Store) Reschedule(ctx context.Context, customerID, id string, version int, start time.Time) (Appointment, error) {
	return s.change(ctx, customerID, id, version, &start)
}

func (s *Store) Cancel(ctx context.Context, customerID, id string, version int) (Appointment, error) {
	return s.change(ctx, customerID, id, version, nil)
}

func (a *Appointment) canChange(version int, now time.Time) error {
	if a.Version != version {
		return ErrStale
	}
	if a.Status != "confirmed" || !a.StartsAt.After(now) {
		return ErrNotChangeable
	}
	return nil
}

func (s *Store) change(ctx context.Context, customerID, id string, version int, start *time.Time) (Appointment, error) {
	uuid, err := appointmentID(id)
	if err != nil {
		return Appointment{}, err
	}
	result, _, err := s.write(ctx, customerID, func(tx pgx.Tx) (Appointment, string, error) {
		err := tx.QueryRow(ctx, `
			SELECT 1 FROM dealerships d JOIN appointments a ON d.id = a.dealership_id
			WHERE a.customer_id = $1 AND a.id = $2 FOR UPDATE OF d`, customerID, uuid).Scan(nil)
		if err != nil {
			return Appointment{}, "", lookupError(err)
		}
		a, _, err := scanAppointment(tx.QueryRow(ctx, `SELECT `+appointmentColumns+`
			FROM appointments WHERE customer_id = $1 AND id = $2 FOR UPDATE`, customerID, uuid))
		if err != nil {
			return Appointment{}, "", lookupError(err)
		}
		now := s.now()
		if err := a.canChange(version, now); err != nil {
			return Appointment{}, "", err
		}
		if start == nil {
			a, _, err = scanAppointment(tx.QueryRow(ctx, `
				UPDATE appointments SET status = 'cancelled', version = version + 1
				WHERE customer_id = $1 AND id = $2 RETURNING `+appointmentColumns, customerID, uuid))
			return a, "cancelled", err
		}
		if start.Equal(a.StartsAt) {
			return a, "", nil
		}
		b := Booking{VehicleID: a.VehicleID, DealershipID: a.DealershipID, ServiceID: a.ServiceID, StartsAt: *start}
		choice, err := allocate(ctx, tx, customerID, b, now, uuid)
		if err != nil {
			return Appointment{}, "", err
		}
		a, _, err = scanAppointment(tx.QueryRow(ctx, `
			UPDATE appointments SET starts_at = $3, ends_at = $4, technician_id = $5,
			                        bay_id = $6, version = version + 1
			WHERE customer_id = $1 AND id = $2 RETURNING `+appointmentColumns,
			customerID, uuid, choice.StartsAt, choice.EndsAt, choice.technicianID, choice.bayID))
		return a, "rescheduled", err
	})
	return result, err
}
