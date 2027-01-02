package companies

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

func TestBusy(t *testing.T) {
	b := Busy{Hours: "12:00-14:00, 22:00-02:00", Percent: 25}
	for clock, want := range map[string]int64{"11:59": 1000, "12:00": 1250, "13:59": 1250, "14:00": 1000, "23:00": 1250, "01:59": 1250, "02:00": 1000} {
		at, _ := time.Parse("15:04", clock)
		if got := b.Of(1000, at); got != want {
			t.Errorf("%s: %d", clock, got)
		}
	}
	for _, h := range []string{"noon", "12:00", "12:00-25:00", "12:00-12:00"} {
		if _, err := (Busy{Hours: h}).spans(); err == nil {
			t.Errorf("%q was read", h)
		}
	}
}

// A company delivers for a customer of its own, from the price to the
// driver's pay, the statement and the profit.
func TestOwnCustomers(t *testing.T) {
	colombo := time.FixedZone("Asia/Colombo", 5*3600+1800)
	now := time.Date(2027, 1, 2, 7, 0, 0, 0, time.UTC) // 12:30 there
	var heard int
	m, _ := setup(t, Options{Now: func() time.Time { return now }, Zone: func(c string) *time.Location {
		if c == "LKR" {
			return colombo
		}
		return nil
	}, OnChange: func(string) { heard++ }})
	ctx := context.Background()
	c, driver := company(t, m, "swift")
	other, _ := company(t, m, "other")

	in := Customer{Name: "Lakmini Flowers", Address: "1 Galle Road", Latitude: shopLat, Longitude: shopLng, Currency: "lkr", Prices: Prices{"": 20000, "Kandy": 90000}, KMPrice: 5000, FreeKM: 2}
	_, err := m.AddCustomer(ctx, c.ID, Customer{Currency: "LKR", Prices: Prices{"": 1}})
	refused(t, err, "name")
	id, err := m.AddCustomer(ctx, c.ID, in)
	must(t, err)
	if list, err := m.Customers(ctx, other.ID); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}

	// 2 km are included, 3 more at 50 each
	job := NewJob{CustomerID: id, Receiver: "Nimal", Phone: "0771234567", Address: "5 Lake Road", Items: []string{"Roses", " "}, Collect: 150000, KM: 5}
	r, err := m.AddJob(ctx, c.ID, job)
	must(t, err)
	if r.Number != "D-1" || r.Status != delivery.Ready || r.Fee != 35000 || !r.Own() || len(r.Items) != 1 || r.MayCollect {
		t.Fatalf("%+v", r)
	}
	if _, err = m.AddJob(ctx, other.ID, job); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal("another company used the customer", err)
	}
	job.KM = 0
	_, err = m.AddJob(ctx, c.ID, job)
	refused(t, err, "by distance")
	// worked out from the map, and busy
	must(t, m.SetBusy(ctx, c.ID, Busy{Hours: "12:00-13:00", Percent: 10}))
	job.Latitude, job.Longitude = shopLat+0.05, shopLng // 5.56 km straight, 7.2 by road
	r2, err := m.AddJob(ctx, c.ID, job)
	must(t, err)
	if r2.Number != "D-2" || r2.KM == nil || *r2.KM != 7.2 || r2.Fee != (20000+26000)*110/100 {
		t.Fatalf("%+v %v", r2, *r2.KM)
	}

	// no shop takes it in, and it leaves when the driver says so
	must(t, m.SetPay(ctx, c.ID, driver.ID, 5000, 10))
	id1 := int64(1)
	_, err = m.CollectJob(ctx, c.ID, 0, id1)
	refused(t, err, "driver first")
	_, err = m.Assign(ctx, c.ID, id1, driver.ID)
	must(t, err)
	app := m.DriverApp(driver)
	list, err := app.Jobs(ctx)
	must(t, err)
	if len(list) != 1 || !list[0].MayCollect {
		t.Fatalf("%+v", list)
	}
	must(t, app.(delivery.Collector).Collect(ctx, "1"))
	must(t, app.Deliver(ctx, "1", delivery.Proof{}))
	if heard != 0 {
		t.Fatal("a shop was told of a job that isn't from a shop")
	}
	var unseen int
	must(t, m.db.QueryRow(`SELECT COUNT(*) FROM delivery_jobs WHERE change <> seen`).Scan(&unseen))
	if unseen != 0 {
		t.Fatal("a job waits for a shop that isn't there")
	}
	me, err := app.Me(ctx)
	must(t, err)
	if me.ToHandIn != 150000 || me.Pay != 5000+3500 {
		t.Fatalf("%+v", me)
	}

	// a changed charge changes the pay too
	must(t, m.SetCharge(ctx, c.ID, 1, 40000))
	owed, err := m.DriversOwed(ctx, c.ID)
	must(t, err)
	if len(owed) != 1 || owed[0].Pay != 9000 || owed[0].Due() != 141000 || owed[0].Currency != "LKR" {
		t.Fatalf("%+v", owed)
	}
	old := owed[0]
	old.Collected--
	refused(t, m.SettleDriver(ctx, c.ID, old), "changed")
	if err := m.SettleDriver(ctx, other.ID, owed[0]); err == nil {
		t.Fatal("another company settled with the driver")
	}
	must(t, m.SettleDriver(ctx, c.ID, owed[0]))
	refused(t, m.SettleDriver(ctx, c.ID, owed[0]), "changed")
	if me, err = app.Me(ctx); err != nil || me.ToHandIn != 0 {
		t.Fatalf("%+v %v", me, err)
	}

	// the customer's money
	refused(t, m.EndCustomer(ctx, c.ID, id), "statement")
	st, err := m.StateCustomer(ctx, c.ID, id)
	must(t, err)
	if st.Due() != 110000 {
		t.Fatalf("%+v", st)
	}
	_, err = m.StateCustomer(ctx, c.ID, id)
	refused(t, err, "nothing to settle with this customer")
	refused(t, m.SetCharge(ctx, c.ID, 1, 1), "can't be changed")
	if err := m.SettleCustomer(ctx, other.ID, st.ID, ""); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal(err)
	}
	must(t, m.SettleCustomer(ctx, c.ID, st.ID, "cash"))

	e, err := m.Earnings(ctx, c.ID, 12)
	must(t, err)
	if len(e) != 1 || e[0].Month != "2027-01" || e[0].Jobs != 1 || e[0].Profit() != 31000 {
		t.Fatalf("%+v", e)
	}

	// its currency is fixed now, the rest isn't
	in.ID, in.Currency = id, "SAR"
	refused(t, m.SetCustomer(ctx, c.ID, in), "currency")
	in.Currency, in.Name = "LKR", "Lakmini"
	must(t, m.SetCustomer(ctx, c.ID, in))
	if err := m.SetCustomer(ctx, other.ID, in); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal(err)
	}
	refused(t, m.EndCustomer(ctx, c.ID, id), "aren't finished")
	_, err = m.DeclineJob(ctx, c.ID, 2, "Called off")
	must(t, err)
	must(t, m.EndCustomer(ctx, c.ID, id))
}

// The customer's own page sends jobs the company answers.
func TestSendJob(t *testing.T) {
	m, _ := setup(t, Options{})
	ctx := context.Background()
	c, _ := company(t, m, "swift")
	id, err := m.AddCustomer(ctx, c.ID, Customer{Name: "Office", Currency: "LKR", Prices: Prices{"Kandy": 30000}})
	must(t, err)
	if _, err := m.PageOf(ctx, ""); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal("a page without a key", err)
	}
	key, err := m.SetPage(ctx, c.ID, id, true)
	must(t, err)
	zero := int64(0)
	_, err = m.SendJob(ctx, key, NewJob{Receiver: "A", Address: "Galle", Charge: &zero})
	refused(t, err, "no price")
	r, err := m.SendJob(ctx, key, NewJob{Receiver: "A", Address: "2 Hill St, Kandy", Charge: &zero, CustomerID: 99})
	must(t, err)
	if r.Status != delivery.Offered || r.Fee != 30000 || r.LinkID != id {
		t.Fatalf("%+v", r)
	}
	p, err := m.PageOf(ctx, key)
	must(t, err)
	if len(p.Jobs) != 1 || p.Company != c.Name {
		t.Fatalf("%+v", p)
	}
	next, err := m.SetPage(ctx, c.ID, id, true)
	must(t, err)
	if _, err := m.SendJob(ctx, key, NewJob{Receiver: "A", Address: "Kandy"}); !errors.Is(err, delivery.ErrNotFound) || next == key {
		t.Fatal("the old address still works", err)
	}
	must(t, m.SetStatus(ctx, c.ID, Suspended))
	if _, err := m.PageOf(ctx, next); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal("the page of a suspended company", err)
	}
}
