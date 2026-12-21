package scheduler

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Authenticate resolves public demo identities, not production credentials.
func (s *Store) Authenticate(ctx context.Context, token string) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `SELECT id FROM customers WHERE demo_token = $1`, token).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUnauthorized
	}
	return id, dbError(err)
}

func catalog[T any](rows pgx.Rows, err error) ([]T, error) {
	if err != nil {
		return nil, dbError(err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByName[T])
	return items, dbError(err)
}

func (s *Store) Vehicles(ctx context.Context, customerID string) ([]Vehicle, error) {
	return catalog[Vehicle](s.pool.Query(ctx, `
		SELECT id, make, model, registration FROM vehicles WHERE customer_id = $1 ORDER BY id`, customerID))
}

func (s *Store) Dealerships(ctx context.Context) ([]Dealership, error) {
	return catalog[Dealership](s.pool.Query(ctx, `SELECT id, name, time_zone FROM dealerships ORDER BY id`))
}

func (s *Store) Services(ctx context.Context, dealershipID string) ([]Service, error) {
	services, err := catalog[Service](s.pool.Query(ctx, `
		SELECT s.id, s.name, s.duration_minutes
		FROM dealership_services ds JOIN services s ON s.id = ds.service_id
		WHERE ds.dealership_id = $1 ORDER BY s.id`, dealershipID))
	if err != nil || len(services) > 0 {
		return services, err
	}
	// Distinguish a missing dealership from an empty catalogue.
	err = s.pool.QueryRow(ctx, `SELECT 1 FROM dealerships WHERE id = $1`, dealershipID).Scan(nil)
	return services, lookupError(err)
}

const appointmentColumns = `id::text, customer_id, vehicle_id, dealership_id, service_id,
	technician_id, bay_id, status, starts_at, ends_at, version, original_starts_at`

func scanAppointment(row pgx.Row) (Appointment, time.Time, error) {
	var a Appointment
	var original time.Time
	err := row.Scan(&a.ID, &a.CustomerID, &a.VehicleID, &a.DealershipID, &a.ServiceID,
		&a.TechnicianID, &a.BayID, &a.Status, &a.StartsAt, &a.EndsAt, &a.Version, &original)
	a.StartsAt, a.EndsAt = a.StartsAt.UTC(), a.EndsAt.UTC()
	return a, original, err
}

func (s *Store) Appointments(ctx context.Context, customerID string) ([]Appointment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+appointmentColumns+`
		FROM appointments WHERE customer_id = $1 ORDER BY starts_at, id`, customerID)
	if err != nil {
		return nil, dbError(err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Appointment, error) {
		a, _, err := scanAppointment(row)
		return a, err
	})
	return items, dbError(err)
}

func appointmentID(raw string) (pgtype.UUID, error) {
	var id pgtype.UUID
	if err := id.Scan(raw); err != nil || !strings.EqualFold(id.String(), raw) {
		return pgtype.UUID{}, ErrNotFound
	}
	return id, nil
}

func (s *Store) Appointment(ctx context.Context, customerID, id string) (Appointment, error) {
	uuid, err := appointmentID(id)
	if err != nil {
		return Appointment{}, err
	}
	a, _, err := scanAppointment(s.pool.QueryRow(ctx, `SELECT `+appointmentColumns+`
		FROM appointments WHERE customer_id = $1 AND id = $2`, customerID, uuid))
	return a, lookupError(err)
}
