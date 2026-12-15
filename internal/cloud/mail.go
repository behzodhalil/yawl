package cloud

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"
)

const (
	implicitTLSPort = "465"
	smtpDialTimeout = 15 * time.Second
	smtpDeadline    = 30 * time.Second
)

type Mailer interface {
	Send(ctx context.Context, to, subject, body string) error
}

type smtpMailer struct{ host, port, username, password, from, replyTo string }

func mailerFrom(getenv func(string) string) (Mailer, error) {
	host, from := getenv("YAWL_CLOUD_SMTP_HOST"), getenv("YAWL_CLOUD_MAIL_FROM")
	if host == "" && from == "" {
		return nil, nil
	}
	if host == "" || from == "" {
		return nil, errors.New("mail needs both YAWL_CLOUD_SMTP_HOST and YAWL_CLOUD_MAIL_FROM")
	}
	if _, err := mail.ParseAddress(from); err != nil {
		return nil, fmt.Errorf("YAWL_CLOUD_MAIL_FROM: %w", err)
	}
	replyTo := getenv("YAWL_CLOUD_MAIL_REPLY_TO")
	if _, err := mail.ParseAddress(replyTo); replyTo != "" && err != nil {
		return nil, fmt.Errorf("YAWL_CLOUD_MAIL_REPLY_TO: %w", err)
	}
	port := getenv("YAWL_CLOUD_SMTP_PORT")
	if port == "" {
		port = "587"
	}
	return &smtpMailer{host, port, getenv("YAWL_CLOUD_SMTP_USERNAME"), getenv("YAWL_CLOUD_SMTP_PASSWORD"), from, replyTo}, nil
}

func (m *smtpMailer) Send(ctx context.Context, to, subject, body string) error {
	from, err := mail.ParseAddress(m.from)
	if err != nil {
		return fmt.Errorf("mail: From: %w", err)
	}
	rcpt, err := mail.ParseAddress(to)
	if err != nil {
		return fmt.Errorf("mail: To: %w", err)
	}
	var replyTo *mail.Address
	if m.replyTo != "" {
		if replyTo, err = mail.ParseAddress(m.replyTo); err != nil {
			return fmt.Errorf("mail: Reply-To: %w", err)
		}
	}
	cfg := &tls.Config{ServerName: m.host}
	d := &net.Dialer{Timeout: smtpDialTimeout}
	addr := net.JoinHostPort(m.host, m.port)
	var conn net.Conn
	if m.port == implicitTLSPort {
		conn, err = (&tls.Dialer{NetDialer: d, Config: cfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	conn.SetDeadline(time.Now().Add(smtpDeadline))
	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("mail: %w", err)
	}
	defer c.Close()
	if m.port != implicitTLSPort {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("mail: the server offers no STARTTLS; the password is not sent in clear")
		}
		if err := c.StartTLS(cfg); err != nil {
			return fmt.Errorf("mail: STARTTLS: %w", err)
		}
	}
	if m.username != "" {
		if err := c.Auth(smtp.PlainAuth("", m.username, m.password, m.host)); err != nil {
			return fmt.Errorf("mail: the server refused the login: %w", err)
		}
	}
	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	if err := c.Rcpt(rcpt.Address); err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	io.WriteString(w, mailText(from, rcpt, replyTo, subject, body, time.Now()))
	if err := w.Close(); err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	return c.Quit()
}

func mailText(from, to, replyTo *mail.Address, subject, body string, at time.Time) string {
	id := make([]byte, 16)
	rand.Read(id)
	domain := from.Address[strings.LastIndex(from.Address, "@")+1:]
	text := strings.ReplaceAll(strings.ReplaceAll(body, "\r", ""), "\n", "\r\n")
	head := ""
	if replyTo != nil {
		head = "Reply-To: " + replyTo.String() + "\r\n"
	}
	return head + fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n",
		from, to, mime.BEncoding.Encode("utf-8", subject), at.Format(time.RFC1123Z), hex.EncodeToString(id), domain, text)
}

type trialReminder struct {
	kind, subject string
	from, until   time.Duration
}

var trialReminders = []trialReminder{
	{"trial-3d", "Your Yawl Cloud trial ends in 3 days", 72 * time.Hour, 24 * time.Hour},
	{"trial-1d", "Your Yawl Cloud trial ends tomorrow", 24 * time.Hour, 0},
}

func (f *front) trialMail(ctx context.Context, now time.Time) error {
	if f.cfg.Mail == nil || !f.billingOn() {
		return nil
	}
	rows, err := f.st.db.Query(`SELECT a.id, a.email, c.name FROM accounts a JOIN cells c ON c.account_id = a.id WHERE c.made = 1 AND a.email != '' ORDER BY a.id`)
	if err != nil {
		return err
	}
	type target struct {
		account     int64
		email, cell string
	}
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.account, &t.email, &t.cell); err != nil {
			rows.Close()
			return err
		}
		targets = append(targets, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, t := range targets {
		b := f.st.billingOf(t.account)
		if b.Status != "" || b.Subs != "" {
			continue
		}
		ends := time.UnixMilli(b.TrialEndsMs)
		for _, r := range trialReminders {
			if now.Before(ends.Add(-r.from)) || !now.Before(ends.Add(-r.until)) || f.st.mailedAt(t.account, r.kind) != 0 {
				continue
			}
			body := fmt.Sprintf("Your Yawl Cloud trial ends %s.\n\nYour panel: %s\nTo keep deploying, add a card (%s): %s/billing\n\nYour apps keep running on your servers either way; only new deploys pause.\n",
				ends.UTC().Format("2 January 2006"), f.cellURL(t.cell), f.cfg.Price, f.cfg.PublicURL)
			if err := f.cfg.Mail.Send(ctx, t.email, r.subject, body); err != nil {
				errs = append(errs, fmt.Errorf("%s to account %d: %w", r.kind, t.account, err))
				continue
			}
			if err := f.st.mailed(t.account, r.kind, now); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
