// Package scheduler maintains a dealership diary in PostgreSQL.
package scheduler

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

func New(pool *pgxpool.Pool) *Store {
	return NewWithClock(pool, time.Now)
}

func NewWithClock(pool *pgxpool.Pool, now func() time.Time) *Store {
	return &Store{pool: pool, now: now}
}

type Vehicle struct {
	ID           string `json:"id"`
	Make         string `json:"make"`
	Model        string `json:"model"`
	Registration string `json:"registration"`
}

type Dealership struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	TimeZone string `json:"time_zone"`
}

type Service struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	DurationMinutes int    `json:"duration_minutes"`
}

// Slot is the planned workshop interval, not an arrival or collection promise.
type Slot struct {
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

type Appointment struct {
	ID           string    `json:"id"`
	CustomerID   string    `json:"customer_id"`
	VehicleID    string    `json:"vehicle_id"`
	DealershipID string    `json:"dealership_id"`
	ServiceID    string    `json:"service_id"`
	TechnicianID string    `json:"technician_id"`
	BayID        string    `json:"bay_id"`
	Status       string    `json:"status"`
	StartsAt     time.Time `json:"starts_at"`
	EndsAt       time.Time `json:"ends_at"`
	Version      int       `json:"version"`
}

type Booking struct {
	VehicleID    string    `json:"vehicle_id"`
	DealershipID string    `json:"dealership_id"`
	ServiceID    string    `json:"service_id"`
	StartsAt     time.Time `json:"starts_at"`
}

type Query struct {
	VehicleID    string `json:"vehicle_id"`
	DealershipID string `json:"dealership_id"`
	ServiceID    string `json:"service_id"`
	Date         string `json:"date"`
}
