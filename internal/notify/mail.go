package notify

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
)

const sender = "appointments@workshop.test"

func mailpitHost(addr string) (string, bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port != "1025" {
		return "", false
	}
	if host == "localhost" {
		host = "127.0.0.1" // Do not resolve an alias to a non-loopback address.
	}
	return host, host == "mailpit" || net.ParseIP(host).IsLoopback()
}

var errInvalidMessage = errors.New("invalid notification data")

func (j *job) message(now time.Time) ([]byte, error) {
	// Require a single bare mailbox, not a display name, group or address list.
	to, err := mail.ParseAddress(j.recipient)
	if err != nil || to.Address != j.recipient || !strings.HasSuffix(to.Address, ".test") {
		return nil, errInvalidMessage
	}
	location, err := time.LoadLocation(j.timeZone)
	if err != nil || j.timeZone == "" || j.timeZone == "Local" {
		return nil, errInvalidMessage
	}
	var label string
	switch j.kind {
	case "confirmed":
		label = "Planned start"
	case "rescheduled":
		label = "New planned start"
	case "cancelled":
		label = "Previously planned start"
	default:
		return nil, errInvalidMessage
	}

	start := j.startsAt.In(location).Format("Monday, 2 January 2006 at 15:04 MST (UTC-07:00)")
	return fmt.Appendf(nil, "From: Workshop appointments <%s>\r\n"+
		"To: %s\r\n"+
		"Date: %s\r\n"+
		"Message-ID: <notification-%d@workshop.test>\r\n"+
		"Subject: Service appointment %s\r\n"+
		"MIME-Version: 1.0\r\n"+
		"Content-Type: text/plain; charset=UTF-8\r\n"+
		"Content-Transfer-Encoding: 8bit\r\n\r\n"+
		"Your service appointment has been %s.\r\n\r\n"+
		"Service: %s\r\nDealership: %s\r\n%s: %s\r\nBooking reference: %s\r\n",
		sender, j.recipient, now.UTC().Format(time.RFC1123Z), j.id, j.kind,
		j.kind, j.service, j.dealership, label, start, j.appointmentID), nil
}

func deliveryOutcome(err error) outcome {
	var reply *textproto.Error
	switch {
	case err == nil:
		return delivered
	case errors.Is(err, errInvalidMessage), errors.As(err, &reply) && reply.Code/100 == 5:
		return failed
	default:
		return retry
	}
}

func (j *job) send(ctx context.Context, host string) error {
	message, err := j.message(time.Now())
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, "1025"))
	if err != nil {
		return err
	}
	defer conn.Close()
	// DialContext stops watching the context once the connection is open.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	if err := client.Mail(sender); err != nil {
		return err
	}
	if err := client.Rcpt(j.recipient); err != nil {
		return err
	}
	data, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := data.Write(message); err != nil {
		return err
	}
	if err := data.Close(); err != nil {
		return err
	}
	// The server has accepted DATA. A failed goodbye must not trigger a resend.
	_ = client.Quit()
	return nil
}
