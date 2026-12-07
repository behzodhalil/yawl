package join

import (
	"context"
	"testing"
	"time"

	"github.com/behzodhalil/yawl/internal/server/store/db"
)

func TestJoinServerLimit(t *testing.T) {
	st, ctx := testStore(t), context.Background()
	ca, _ := LoadOrCreateCA(t.TempDir())
	h := HandlerLimited(st, ca, func(context.Context) int { return 2 }, func(string) {})
	tok := func() string { s, _ := NewToken(ctx, st.Q, time.Now()); return s }
	for i, n := range []string{"hel1", "fsn1"} {
		if code := joinAs(t, h, tok(), n, "1.2.3."+string(rune('4'+i)), wgKey(byte(i+1))); code != 200 {
			t.Fatalf("%s: %d", n, code)
		}
	}
	third := tok()
	if code := joinAs(t, h, third, "nbg1", "1.2.3.9", wgKey(9)); code != 403 {
		t.Fatalf("a third server: %d", code)
	}
	var used int
	st.DB.QueryRow(`SELECT COUNT(*) FROM join_tokens WHERE used_at IS NOT NULL`).Scan(&used)
	if used != 2 {
		t.Fatalf("the refused token was spent: %d used", used)
	}
	if code := joinAs(t, h, tok(), "hel1", "1.2.3.4", wgKey(1)); code != 200 {
		t.Fatalf("a rejoin: %d", code)
	}
}

func TestJoinAsksLimitEachTime(t *testing.T) {
	st, ctx := testStore(t), context.Background()
	ca, _ := LoadOrCreateCA(t.TempDir())
	answers := []int{0, 1, 0}
	limit := func(context.Context) int { n := answers[0]; answers = answers[1:]; return n }
	h := HandlerLimited(st, ca, limit, func(string) {})
	tok := func() string { s, _ := NewToken(ctx, st.Q, time.Now()); return s }
	if code := joinAs(t, h, tok(), "hel1", "1.2.3.4", wgKey(1)); code != 200 {
		t.Fatalf("first: %d", code)
	}
	if code := joinAs(t, h, tok(), "fsn1", "1.2.3.5", wgKey(2)); code != 403 {
		t.Fatalf("over the cap: %d", code)
	}
	if code := joinAs(t, h, tok(), "fsn1", "1.2.3.5", wgKey(2)); code != 200 {
		t.Fatalf("after the cap lifted: %d", code)
	}
}

func TestServerLimitWording(t *testing.T) {
	if got := (ErrServerLimit{3}).Error(); got != "This panel allows 3 servers. Add a card in Yawl Cloud to join more." {
		t.Fatal(got)
	}
}

func TestJoinLimitAskedOutsideTransaction(t *testing.T) {
	st, ctx := testStore(t), context.Background()
	ca, _ := LoadOrCreateCA(t.TempDir())
	var wrote error
	limit := func(c context.Context) int {
		cc, cancel := context.WithTimeout(c, 2*time.Second)
		defer cancel()
		wrote = st.Tx(cc, func(q *db.Queries) error { _, err := q.CountServers(cc); return err })
		return 0
	}
	h := HandlerLimited(st, ca, limit, func(string) {})
	s, _ := NewToken(ctx, st.Q, time.Now())
	if code := joinAs(t, h, s, "hel1", "1.2.3.4", wgKey(1)); code != 200 || wrote != nil {
		t.Fatalf("%d %v", code, wrote)
	}
}
