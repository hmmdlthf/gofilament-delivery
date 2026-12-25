package companies

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// setup opens a schema of its own in the database of TEST_DB_URL.
func setup(t *testing.T, o Options) (*Manager, *sql.DB) {
	t.Helper()
	url := os.Getenv("TEST_DB_URL")
	if url == "" {
		t.Skip("TEST_DB_URL is not set")
	}
	admin, err := sql.Open("postgres", url)
	if err != nil {
		t.Fatal(err)
	}
	schema := "delivery_test_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	db, err := sql.Open("postgres", url+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		_, _ = admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		_ = admin.Close()
	})
	for range 2 { // the app may run it again
		if _, err := db.Exec(Schema); err != nil {
			t.Fatal(err)
		}
	}
	return New(db, o), db
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, err error, part string) {
	t.Helper()
	var e delivery.Error
	if !errors.As(err, &e) || !strings.Contains(string(e), part) {
		t.Fatalf("want a refusal with %q, got %v", part, err)
	}
}

// company returns an active company with one driver.
func company(t *testing.T, m *Manager, name string) (*Company, *Member) {
	t.Helper()
	ctx := context.Background()
	c, err := m.Create(ctx, NewCompany{Name: name, Email: name + "@example.com", Person: "Boss", Password: "manager-pass"})
	must(t, err)
	must(t, m.SetStatus(ctx, c.ID, Active))
	d, err := m.AddMember(ctx, c.ID, NewMember{Name: "Driver of " + name, Login: name + "-driver", Password: "driver-pass", Role: RoleDriver})
	must(t, err)
	return c, d
}

func link(t *testing.T, m *Manager, c *Company, shop string) *Link {
	t.Helper()
	ctx := context.Background()
	l, err := m.Invite(ctx, Shop{ID: shop, Name: "Shop " + shop, Currency: "LKR"}, c.Email, Prices{"": 50000, "Colombo 5": 30000})
	must(t, err)
	must(t, m.Accept(ctx, c.ID, l.ID))
	return l
}

func offer(l *Link, ref string, collect int64) Offer {
	return Offer{LinkID: l.ID, Ref: ref, Job: delivery.Job{Number: "ORD/" + ref, Customer: "Ruwan", Area: "colombo 5", Collect: collect, Currency: "LKR"}}
}

func num(t *testing.T, r *Record) int64 {
	n, err := number(r.ID)
	must(t, err)
	return n
}

func TestCompanyAccounts(t *testing.T) {
	m, _ := setup(t, Options{})
	ctx := context.Background()
	c, d := company(t, m, "swift")

	_, err := m.Create(ctx, NewCompany{Name: "Other", Email: "SWIFT@example.com", Password: "manager-pass"})
	refused(t, err, "already a company")
	_, err = m.AddMember(ctx, c.ID, NewMember{Name: "X", Login: "Swift-Driver", Password: "driver-pass", Role: RoleDriver})
	refused(t, err, "already signs in")

	b, err := m.Login(ctx, "SWIFT-driver", "driver-pass")
	must(t, err)
	if _, err := m.SignedIn(ctx, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login(ctx, "swift-driver", "wrong-pass"); !errors.Is(err, ErrLogin) {
		t.Fatal(err)
	}
	if _, err := m.Login(ctx, "nobody", "driver-pass"); !errors.Is(err, ErrLogin) {
		t.Fatal(err)
	}
	// a new password, and switching off, sign them out
	must(t, m.SetPassword(ctx, c.ID, d.ID, "another-pass"))
	if _, err := m.SignedIn(ctx, b.ID, b.Version); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatalf("an old token still works: %v", err)
	}
	must(t, m.SetActive(ctx, c.ID, d.ID, false))
	if _, err := m.Login(ctx, "swift-driver", "another-pass"); !errors.Is(err, ErrLogin) {
		t.Fatal(err)
	}
	boss, err := m.Login(ctx, "swift@example.com", "manager-pass")
	must(t, err)
	refused(t, m.SetActive(ctx, c.ID, boss.ID, false), "at least one manager")

	// another company can't touch them
	o, _ := company(t, m, "other")
	if err := m.SetPassword(ctx, o.ID, d.ID, "stolen-pass"); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal(err)
	}
	must(t, m.SetStatus(ctx, c.ID, Suspended))
	if _, err := m.SignedIn(ctx, boss.ID, boss.Version); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal("a suspended company is still signed in")
	}
}

func TestPricesNeedBothSides(t *testing.T) {
	m, _ := setup(t, Options{})
	ctx := context.Background()
	c, _ := company(t, m, "swift")
	o, _ := company(t, m, "other")
	l, err := m.Invite(ctx, Shop{ID: "a", Name: "A"}, c.Email, Prices{"": 100})
	must(t, err)
	_, err = m.Offer(ctx, "a", offer(l, "1", 0))
	refused(t, err, "isn't delivering")
	if err := m.Accept(ctx, o.ID, l.ID); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal("another company accepted it")
	}
	must(t, m.Accept(ctx, c.ID, l.ID))
	must(t, m.Propose(ctx, "a", l.ID, Prices{"": 250}))
	r, err := m.Offer(ctx, "a", offer(l, "1", 0))
	must(t, err)
	if r.Fee != 100 {
		t.Fatalf("new prices apply before the company agreed: %d", r.Fee)
	}
	must(t, m.Accept(ctx, c.ID, l.ID))
	r, err = m.Offer(ctx, "a", offer(l, "2", 0))
	must(t, err)
	if r.Fee != 250 {
		t.Fatalf("fee %d", r.Fee)
	}
	_, err = m.Invite(ctx, Shop{ID: "a", Name: "A"}, c.Email, Prices{"": 1})
	refused(t, err, "already work")
	refused(t, m.End(ctx, l.ID, c.ID, ""), "aren't finished")
	_, err = m.Invite(ctx, Shop{ID: "b"}, "nobody@example.com", Prices{"": 1})
	refused(t, err, "sign up")
}

func TestJobFromOfferToStatement(t *testing.T) {
	nudged := 0
	m, _ := setup(t, Options{OnChange: func(string) { nudged++ },
		CheckCode: func(_ context.Context, shop, ref, code string) error {
			if shop+ref+code != "a14321" {
				return delivery.Error("wrong code")
			}
			return nil
		}})
	ctx := context.Background()
	c, d := company(t, m, "swift")
	other, od := company(t, m, "other")
	l := link(t, m, c, "a")

	in := offer(l, "1", 99900)
	in.Job.Proof = delivery.CodeProof
	r, err := m.Offer(ctx, "a", in)
	must(t, err)
	if r.Status != delivery.Offered || r.Fee != 30000 || r.Shop != "Shop a" {
		t.Fatalf("%+v", r)
	}
	if _, err := m.Offer(ctx, "b", in); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal("a shop used another shop's company")
	}
	_, err = m.Offer(ctx, "a", in)
	refused(t, err, "already has this order")
	_, err = m.HandOver(ctx, "a", "1", 99900)
	refused(t, err, "hasn't accepted")

	id := num(t, r)
	if _, err := m.AcceptJob(ctx, other.ID, id); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal("another company took the job")
	}
	_, err = m.Assign(ctx, c.ID, id, od.ID)
	refused(t, err, "Choose a driver")
	r, err = m.Assign(ctx, c.ID, id, d.ID)
	must(t, err)
	if r.Status != delivery.Assigned || r.Carrier == nil || r.Carrier.Name != "Driver of swift" {
		t.Fatalf("%+v", r)
	}
	app := m.DriverApp(d)
	refused(t, app.Deliver(ctx, r.ID, delivery.Proof{Code: "4321"}), "isn't on the road")

	// billed at 1000.00 as it leaves; the shop's own change is no news to it,
	// but the one it hasn't taken in yet stays unseen
	r, err = m.HandOver(ctx, "a", "1", 100000)
	must(t, err)
	if r.Status != delivery.Out || r.Collect != 100000 || r.OutAt == nil {
		t.Fatalf("%+v", r)
	}
	news, err := m.Unseen(ctx, "a", 10)
	must(t, err)
	if len(news) != 1 {
		t.Fatalf("unseen %+v", news)
	}
	must(t, m.Seen(ctx, "a", r.ID, news[0].Change))
	_, err = m.Cancel(ctx, "a", "1")
	refused(t, err, "isn't waiting")
	refused(t, m.SetActive(ctx, c.ID, d.ID, false), "still have deliveries")

	if err := m.DriverApp(od).Deliver(ctx, r.ID, delivery.Proof{Code: "4321"}); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal("another company's driver delivered it")
	}
	refused(t, app.Deliver(ctx, r.ID, delivery.Proof{Code: "1111"}), "wrong code")
	must(t, app.Deliver(ctx, r.ID, delivery.Proof{Code: "4321", Receiver: "Neighbour"}))
	refused(t, app.Fail(ctx, r.ID, "no"), "isn't on the road")

	news, err = m.Unseen(ctx, "", 10)
	must(t, err)
	if len(news) != 1 || news[0].Status != delivery.Delivered || news[0].Receiver != "Neighbour" || news[0].DeliveredAt == nil {
		t.Fatalf("unseen %+v", news)
	}
	// reading an old change doesn't hide a newer one
	must(t, m.Seen(ctx, "a", r.ID, news[0].Change-1))
	if news, _ = m.Unseen(ctx, "a", 10); len(news) != 1 {
		t.Fatal("a change was lost")
	}
	must(t, m.Seen(ctx, "a", r.ID, news[0].Change))
	if news, _ = m.Unseen(ctx, "a", 10); len(news) != 0 {
		t.Fatalf("%+v", news)
	}
	if nudged != 2 {
		t.Fatalf("nudged %d times", nudged)
	}

	// failed ones cost nothing and can be offered again
	r, err = m.Offer(ctx, "a", offer(l, "2", 5000))
	must(t, err)
	_, err = m.Assign(ctx, c.ID, num(t, r), d.ID)
	must(t, err)
	_, err = m.HandOver(ctx, "a", "2", 5000)
	must(t, err)
	refused(t, app.Fail(ctx, r.ID, " "), "Say why")
	must(t, app.Fail(ctx, r.ID, "Nobody home"))
	r, err = m.Offer(ctx, "a", offer(l, "2", 5000))
	must(t, err)
	_, err = m.DeclineJob(ctx, c.ID, num(t, r), "Too far")
	must(t, err)

	me, err := app.Me(ctx)
	must(t, err)
	if me.ToHandIn != 100000 || me.Currency != "LKR" {
		t.Fatalf("%+v", me)
	}
	links, err := m.ShopLinks(ctx, "a")
	must(t, err)
	if len(links) != 1 || links[0].Owed != 100000 || links[0].Charges != 30000 {
		t.Fatalf("%+v", links)
	}
	if _, err := m.MakeStatement(ctx, "b", l.ID); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal(err)
	}
	s, err := m.MakeStatement(ctx, "a", l.ID)
	must(t, err)
	if s.Jobs != 1 || s.Due() != 70000 {
		t.Fatalf("%+v", s)
	}
	_, err = m.MakeStatement(ctx, "a", l.ID)
	refused(t, err, "nothing to settle")
	if list, _ := m.StatementsOf(ctx, other.ID, "b"); len(list) != 0 {
		t.Fatal("someone else's statement")
	}
	must(t, m.Settle(ctx, "a", s.ID, "BOC 12"))
	refused(t, m.Settle(ctx, "a", s.ID, "again"), "already settled")
	list, err := m.StatementsOf(ctx, c.ID, "")
	must(t, err)
	if len(list) != 1 || list[0].SettledAt == nil || list[0].Reference != "BOC 12" {
		t.Fatalf("the refused empty statement was kept, or this one is wrong: %+v", list)
	}
	must(t, m.End(ctx, l.ID, 0, "a"))
}

func TestCompanyBoard(t *testing.T) {
	m, _ := setup(t, Options{})
	ctx := context.Background()
	c, d := company(t, m, "swift")
	a, b := link(t, m, c, "a"), link(t, m, c, "b")
	r1, err := m.Offer(ctx, "a", offer(a, "1", 100))
	must(t, err)
	_, err = m.Offer(ctx, "b", offer(b, "1", 200)) // the same number in two shops
	must(t, err)
	if _, err := m.Dispatcher(d); err == nil {
		t.Fatal("a driver got the board")
	}
	boss, err := m.Login(ctx, "swift@example.com", "manager-pass")
	must(t, err)
	disp, err := m.Dispatcher(boss)
	must(t, err)
	must(t, disp.Assign(ctx, r1.ID, strconv.FormatInt(d.ID, 10)))
	board, err := disp.Board(ctx, "")
	must(t, err)
	if len(board.Jobs) != 2 || len(board.Carriers) != 1 || board.Carriers[0].Out != 0 { // assigned, not on the road yet
		t.Fatalf("%+v", board)
	}
	// moved on the road, and finished for the driver
	_, err = m.HandOver(ctx, "a", "1", 100)
	must(t, err)
	d2, err := m.AddMember(ctx, c.ID, NewMember{Name: "Second", Login: "second", Password: "driver-pass", Role: RoleDriver})
	must(t, err)
	must(t, disp.Assign(ctx, r1.ID, strconv.FormatInt(d2.ID, 10)))
	list, err := m.DriverApp(d2).Jobs(ctx)
	must(t, err)
	if len(list) != 1 || list[0].Status != delivery.Out {
		t.Fatalf("%+v", list)
	}
	must(t, disp.Deliver(ctx, r1.ID))
	refused(t, disp.Assign(ctx, r1.ID, strconv.FormatInt(d.ID, 10)), "finished")
	hist, more, err := m.DriverApp(d2).History(ctx, 1)
	must(t, err)
	if len(hist) != 1 || more {
		t.Fatalf("%+v", hist)
	}
}

// Only one of two people who answer a job at once gets it.
func TestCancelRacesAccept(t *testing.T) {
	m, _ := setup(t, Options{})
	ctx := context.Background()
	c, _ := company(t, m, "swift")
	l := link(t, m, c, "a")
	for i := range 20 {
		r, err := m.Offer(ctx, "a", offer(l, strconv.Itoa(i), 0))
		must(t, err)
		id := num(t, r)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() { defer wg.Done(); _, errs[0] = m.HandOver(ctx, "a", strconv.Itoa(i), 0) }()
		go func() { defer wg.Done(); _, errs[1] = m.AcceptJob(ctx, c.ID, id) }()
		wg.Wait()
		must(t, errs[1])
		if errs[0] != nil {
			refused(t, errs[0], "hasn't accepted")
		}
		_, declined := m.DeclineJob(ctx, c.ID, id, "")
		if (errs[0] == nil) == (declined == nil) {
			t.Fatal("a job left the shop and was declined, or neither")
		}
	}
}

// The shop can end a job its company can't, and repeat a hand-over.
func TestShopFinishes(t *testing.T) {
	m, _ := setup(t, Options{})
	ctx := context.Background()
	c, d := company(t, m, "swift")
	l := link(t, m, c, "a")
	for _, ref := range []string{"1", "2"} {
		r, err := m.Offer(ctx, "a", offer(l, ref, 1000))
		must(t, err)
		_, err = m.Finish(ctx, "a", ref, true, "")
		refused(t, err, "isn't on the road")
		_, err = m.Assign(ctx, c.ID, num(t, r), d.ID)
		must(t, err)
		first, err := m.HandOver(ctx, "a", ref, 1000)
		must(t, err)
		again, err := m.HandOver(ctx, "a", ref, 1200)
		must(t, err)
		if again.Status != delivery.Out || again.Collect != 1200 || !again.OutAt.Equal(*first.OutAt) {
			t.Fatalf("handed over twice: %+v", again)
		}
	}
	if open, err := m.OpenJobs(ctx, "a"); err != nil || len(open) != 2 {
		t.Fatalf("open jobs: %v %v", open, err)
	}
	must(t, m.SetStatus(ctx, c.ID, Suspended))
	_, err := m.Finish(ctx, "b", "1", true, "")
	if !errors.Is(err, delivery.ErrNotFound) {
		t.Fatalf("another shop finished it: %v", err)
	}
	r, err := m.Finish(ctx, "a", "1", true, "")
	must(t, err)
	if r.Status != delivery.Delivered || r.DeliveredAt == nil {
		t.Fatalf("finished: %+v", r)
	}
	again, err := m.Finish(ctx, "a", "1", true, "")
	must(t, err)
	if !again.DeliveredAt.Equal(*r.DeliveredAt) {
		t.Fatalf("finished twice: %+v", again)
	}
	_, err = m.Finish(ctx, "a", "1", false, "No answer")
	refused(t, err, "isn't on the road")
	_, err = m.Finish(ctx, "a", "2", false, " ")
	refused(t, err, "Say why")
	r, err = m.Finish(ctx, "a", "2", false, "No answer")
	must(t, err)
	if r.Status != delivery.Failed || r.Reason != "No answer" {
		t.Fatalf("failed: %+v", r)
	}
	if open, err := m.OpenJobs(ctx, "a"); err != nil || len(open) != 0 {
		t.Fatalf("still open: %v %v", open, err)
	}
}
