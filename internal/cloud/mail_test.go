package cloud

import (
	"context"
	"errors"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type sentMail struct{ To, Subject, Body string }

type fakeMailer struct {
	mu   sync.Mutex
	sent []sentMail
	fail error
	down bool

	onSend func(to string)
}

func (m *fakeMailer) Send(ctx context.Context, to, subject, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.onSend != nil {
		m.onSend(to)
	}
	if m.down {
		return errors.New("smtp down")
	}
	if m.fail != nil {
		err := m.fail
		m.fail = nil
		return err
	}
	m.sent = append(m.sent, sentMail{to, subject, body})
	return nil
}

func (m *fakeMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

func mailFront(t *testing.T) (*frontWorld, *fakeMailer) {
	_, api := newFakeDodo(t)
	m := &fakeMailer{}
	f := newFront(t, func(c *Config) {
		c.DodoAPI, c.DodoKey, c.DodoSecret, c.DodoProduct, c.Price = api.URL, "dodo-key", dodoSecret, "pdt_yawl", "$3.99 a month"
		c.DodoAddon, c.ExtraServerPrice = "adn_srv", "$2 a month"
		c.Mail = m
	})
	return f, m
}

func storedEmail(t *testing.T, f *frontWorld, login string) string {
	var e string
	f.st(t).db.QueryRow(`SELECT email FROM accounts WHERE login = ?`, login).Scan(&e)
	return e
}

func TestSignInStoresPrimaryVerifiedEmail(t *testing.T) {
	f := newFront(t, nil)
	f.person(t, "c4")
	if e := storedEmail(t, f, "primary"); e != "me@x.test" {
		t.Fatalf("%q", e)
	}
}

func TestSignInFallsBackToPublicEmail(t *testing.T) {
	f := newFront(t, nil)
	f.person(t, "c5")
	if e := storedEmail(t, f, "unverified"); e != "pub@x.test" {
		t.Fatalf("%q", e)
	}
}

func trialEndsAt(t *testing.T, f *frontWorld, ends time.Time) {
	f.st(t).db.Exec(`UPDATE billing SET trial_ends = ?`, ends.UnixMilli())
}

func TestTrialMailThreeDaysThenOne(t *testing.T) {
	f, m := mailFront(t)
	f.person(t, "c1").post("/new", url.Values{"name": {"acme"}, "terms": {"on"}})
	ends := time.Now().Add(10 * 24 * time.Hour)
	trialEndsAt(t, f, ends)
	f.tick(context.Background(), ends.Add(-71*time.Hour))
	if m.count() != 1 {
		t.Fatalf("%d", m.count())
	}
	got := m.sent[0]
	if got.To != "b@acme.uz" || got.Subject != "Your Yawl Cloud trial ends in 3 days" {
		t.Fatalf("%+v", got)
	}
	for _, want := range []string{"https://panel-acme.198-51-100-20.sslip.io", "$3.99 a month", "https://cloud.test/billing", "Your apps keep running on your servers either way; only new deploys pause."} {
		if !strings.Contains(got.Body, want) {
			t.Fatalf("missing %q in %s", want, got.Body)
		}
	}
	f.tick(context.Background(), ends.Add(-70*time.Hour))
	if m.count() != 1 {
		t.Fatalf("sent twice: %d", m.count())
	}
	f.tick(context.Background(), ends.Add(-23*time.Hour))
	if m.count() != 2 || m.sent[1].Subject != "Your Yawl Cloud trial ends tomorrow" {
		t.Fatalf("%+v", m.sent)
	}
	f.tick(context.Background(), ends.Add(-22*time.Hour))
	if m.count() != 2 {
		t.Fatalf("%d", m.count())
	}
}

func TestTrialMailSkipsSubscribedAndEmailless(t *testing.T) {
	f, m := mailFront(t)
	f.person(t, "c1").post("/new", url.Values{"name": {"paid"}, "terms": {"on"}})
	f.person(t, "c2").post("/new", url.Values{"name": {"bare"}, "terms": {"on"}})
	st := f.st(t)
	st.db.Exec(`UPDATE billing SET subscription_id = 'sub_1' WHERE account_id = (SELECT id FROM accounts WHERE login = 'behzod')`)
	st.db.Exec(`UPDATE accounts SET email = '' WHERE login = 'aziz'`)
	ends := time.Now().Add(10 * 24 * time.Hour)
	trialEndsAt(t, f, ends)
	f.tick(context.Background(), ends.Add(-71*time.Hour))
	if m.count() != 0 {
		t.Fatalf("%+v", m.sent)
	}
}

func TestTrialMailRetriesAfterFailure(t *testing.T) {
	f, m := mailFront(t)
	f.person(t, "c1").post("/new", url.Values{"name": {"acme"}, "terms": {"on"}})
	ends := time.Now().Add(10 * 24 * time.Hour)
	trialEndsAt(t, f, ends)
	m.fail = errors.New("smtp down")
	f.tick(context.Background(), ends.Add(-71*time.Hour))
	if m.count() != 0 || f.st(t).mailedAt(1, "trial-3d") != 0 {
		t.Fatal("marked after a failed send")
	}
	now := ends.Add(-70 * time.Hour)
	f.tick(context.Background(), now)
	if m.count() != 1 || f.st(t).mailedAt(1, "trial-3d") != now.UnixMilli() {
		t.Fatalf("%d", m.count())
	}
}

func TestMailConfigNeedsHostAndFrom(t *testing.T) {
	env := map[string]string{"YAWL_CLOUD_SMTP_HOST": "smtp.x.test"}
	_, err := mailerFrom(func(k string) string { return env[k] })
	if err == nil || !strings.Contains(err.Error(), "YAWL_CLOUD_MAIL_FROM") || !strings.Contains(err.Error(), "YAWL_CLOUD_SMTP_HOST") {
		t.Fatalf("%v", err)
	}
	m, err := mailerFrom(func(string) string { return "" })
	if m != nil || err != nil {
		t.Fatalf("%v %v", m, err)
	}
}

func TestMailHasDateAndMessageID(t *testing.T) {
	from, _ := mail.ParseAddress("Yawl Cloud <cloud@useyawl.com>")
	to, _ := mail.ParseAddress("b@acme.uz")
	at := time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC)
	raw := mailText(from, to, nil, "Hi", "line\n", at)
	if !strings.Contains(raw, "\r\nDate: Mon, 07 Dec 2026 09:30:00 +0000\r\n") {
		t.Fatalf("%q", raw)
	}
	m, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if d, err := m.Header.Date(); err != nil || !d.Equal(at) {
		t.Fatalf("%v %v", d, err)
	}
	id := m.Header.Get("Message-ID")
	if !regexp.MustCompile(`^<[0-9a-f]{32}@useyawl\.com>$`).MatchString(id) {
		t.Fatalf("%q", id)
	}
	again, _ := mail.ReadMessage(strings.NewReader(mailText(from, to, nil, "Hi", "line\n", at)))
	if again.Header.Get("Message-ID") == id {
		t.Fatal("two mails share a Message-ID")
	}
}

func TestMailReplyTo(t *testing.T) {
	from, _ := mail.ParseAddress("Yawl Cloud <noreply@useyawl.com>")
	to, _ := mail.ParseAddress("b@acme.uz")
	reply, _ := mail.ParseAddress("useyawl@gmail.com")
	m, err := mail.ReadMessage(strings.NewReader(mailText(from, to, reply, "Hi", "line\n", time.Now())))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Header.Get("Reply-To"); got != "<useyawl@gmail.com>" {
		t.Fatalf("%q", got)
	}
	m, _ = mail.ReadMessage(strings.NewReader(mailText(from, to, nil, "Hi", "line\n", time.Now())))
	if got := m.Header.Get("Reply-To"); got != "" {
		t.Fatalf("%q", got)
	}
	env := map[string]string{"YAWL_CLOUD_SMTP_HOST": "smtp.test", "YAWL_CLOUD_MAIL_FROM": "a@b.c", "YAWL_CLOUD_MAIL_REPLY_TO": "not an address"}
	if _, err := mailerFrom(func(k string) string { return env[k] }); err == nil || !strings.Contains(err.Error(), "YAWL_CLOUD_MAIL_REPLY_TO") {
		t.Fatal(err)
	}
}
