package companies

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/courier"
	"github.com/hmmdlthf/golaravel/pkg/courier/couriertest"
	"github.com/hmmdlthf/golaravel/pkg/courier/koombiyo"
	"github.com/hmmdlthf/golaravel/pkg/session"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

var keys = courier.Settings{"api_key": couriertest.KoombiyoKey, "password": couriertest.KoombiyoPassword}

func setupCourier(t *testing.T, waybills int) (*Manager, *couriertest.Koombiyo, *time.Time) {
	t.Helper()
	srv := couriertest.NewKoombiyo(waybills)
	t.Cleanup(srv.Close)
	now := time.Now().Truncate(time.Second)
	m, _ := setup(t, Options{Now: func() time.Time { return now }, Encrypter: session.NewEncrypter("a test key"),
		Couriers: []courier.Courier{koombiyo.New(koombiyo.Options{BaseURL: srv.URL})}})
	return m, srv, &now
}

func parcelOffer(link int64, ref string) Offer {
	return Offer{LinkID: link, Ref: ref, Parcel: Parcel{Place: "45"}, Job: delivery.Job{Number: "SO-" + ref, Customer: "Nimal",
		Phone: "0712345678", Address: "45 Temple Road, Kohuwala", Items: []string{"2 × Shirt", "1 × Cap"}, Collect: 250000, Currency: "LKR"}}
}

func refuses(t *testing.T, err error, want string) {
	t.Helper()
	var e delivery.Error
	if !errors.As(err, &e) || !strings.Contains(string(e), want) {
		t.Fatalf("got %v, want a refusal with %q", err, want)
	}
}

func TestCourier(t *testing.T) {
	m, srv, now := setupCourier(t, 4)
	ctx := context.Background()
	shop := Shop{ID: "s1", Name: "Shop one", Currency: "LKR"}

	_, err := m.Connect(ctx, &shop, "koombiyo", courier.Settings{"api_key": "x", "password": "y"})
	refuses(t, err, "Invalid api key")
	_, err = m.Connect(ctx, &Shop{ID: "s2", Name: "Riyadh", Currency: "SAR"}, "koombiyo", keys)
	refuses(t, err, "LKR")
	a, err := m.Connect(ctx, &shop, "koombiyo", keys)
	must(t, err)
	if a.Settings["api_key"] != "" || a.Settings["label"] != "A6" || a.Hook == "" {
		t.Fatalf("account: %+v", a)
	}
	var stored string
	must(t, m.db.QueryRow(`SELECT settings FROM delivery_companies`).Scan(&stored))
	if strings.Contains(stored, couriertest.KoombiyoKey) {
		t.Fatal("the key is kept in the clear")
	}
	// the label size alone changes, the keys stay
	_, err = m.Connect(ctx, &shop, "koombiyo", courier.Settings{"label": "THERMAL"})
	must(t, err)
	if list, _ := m.Companies(ctx); len(list) != 0 {
		t.Fatalf("a courier among the companies: %+v", list)
	}
	list, err := m.Accounts(ctx, "s1")
	must(t, err)
	if len(list) != 1 || list[0].LinkID == 0 {
		t.Fatalf("accounts: %+v", list)
	}
	link := list[0].LinkID
	if other, _ := m.Accounts(ctx, "s2"); len(other) != 1 || other[0].ID != 0 {
		t.Fatalf("another shop sees the account: %+v", other)
	}

	// booked there and then, and once
	r, err := m.Offer(ctx, "s1", parcelOffer(link, "1"))
	must(t, err)
	if r.Status != delivery.Assigned || r.Tracking != "1001" || r.Courier != "koombiyo" {
		t.Fatalf("booked: %+v", r)
	}
	if got := srv.Order("1001")["description"]; got != "2 × Shirt, 1 × Cap" {
		t.Errorf("contents: %v", got)
	}
	_, err = m.Offer(ctx, "s1", parcelOffer(link, "1"))
	refuses(t, err, "already has this order")
	bad := parcelOffer(link, "2")
	bad.Job.Phone = "12"
	_, err = m.Offer(ctx, "s1", bad)
	refuses(t, err, "phone number")
	bad = parcelOffer(link, "2")
	bad.Parcel.Place = ""
	_, err = m.Offer(ctx, "s1", bad)
	refuses(t, err, "Choose the city")
	if r, _ := m.openRecord(ctx, "s1", "2"); r != nil {
		t.Fatalf("a refused job stayed: %+v", r)
	}
	pdf, err := m.Labels(ctx, "s1", []string{"1"})
	if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF")) {
		t.Fatalf("labels: %v", err)
	}
	_, err = m.Labels(ctx, "s2", []string{"1"})
	refuses(t, err, "isn't booked")

	// taken back, and sent again
	_, err = m.Cancel(ctx, "s1", "1")
	must(t, err)
	if srv.Order("1001") != nil {
		t.Fatal("still booked with the courier")
	}
	r, err = m.Offer(ctx, "s1", parcelOffer(link, "1"))
	must(t, err)
	number := r.Tracking

	// the courier has it before the shop said that it left
	srv.Set(number, "2", "Collected by Koombiyo", "", "")
	must(t, m.CheckCouriers(ctx, 10)) // asked a moment ago: not yet
	if r, _ = m.openRecord(ctx, "s1", "1"); r.Progress != "" {
		t.Fatalf("asked too often: %+v", r)
	}
	*now = now.Add(time.Hour)
	must(t, m.CheckCouriers(ctx, 10))
	if r, _ = m.openRecord(ctx, "s1", "1"); r.Progress != "Collected by Koombiyo" || r.Status != delivery.Assigned {
		t.Fatalf("progress: %+v", r)
	}
	_, err = m.Cancel(ctx, "s1", "1")
	refuses(t, err, "Only pending orders")
	_, err = m.HandOver(ctx, "s1", "1", 200000)
	refuses(t, err, "changed since")
	_, err = m.HandOver(ctx, "s1", "1", 250000)
	must(t, err)

	// a notification is only a hint: what it claims isn't believed
	must(t, m.Notification(ctx, a.Hook, []byte(`{"waybill_id":"`+number+`","status_id":"6","status":"Delivered"}`)))
	if r, _ = m.openRecord(ctx, "s1", "1"); r == nil || r.Status != delivery.Out {
		t.Fatalf("believed a notification: %+v", r)
	}
	if err := m.Notification(ctx, "wrong", nil); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatalf("wrong hook: %v", err)
	}
	must(t, m.Notification(ctx, a.Hook, []byte(`{"waybill_id":"555","status_id":"6","status":"Delivered"}`)))
	srv.Set(number, "6", "Delivered", "", "")
	must(t, m.Notification(ctx, a.Hook, []byte(`{"waybill_id":`+number+`}`)))
	news, err := m.Unseen(ctx, "s1", 10)
	must(t, err)
	if len(news) != 1 || news[0].Status != delivery.Delivered || news[0].Fee != 0 {
		t.Fatalf("news: %+v", news)
	}
	must(t, m.Seen(ctx, "s1", news[0].ID, news[0].Change))
	// the charge comes later
	srv.Set(number, "6", "Delivered", "350.00", "")
	*now = now.Add(time.Hour)
	must(t, m.CheckCouriers(ctx, 10))
	news, _ = m.Unseen(ctx, "s1", 10)
	if len(news) != 1 || news[0].Fee != 35000 {
		t.Fatalf("charge: %+v", news)
	}
	st, err := m.MakeStatement(ctx, "s1", link)
	must(t, err)
	if st.Due() != 250000-35000 {
		t.Fatalf("statement: %+v", st)
	}

	// one that comes back
	r, err = m.Offer(ctx, "s1", parcelOffer(link, "3"))
	must(t, err)
	_, err = m.HandOver(ctx, "s1", "3", 250000)
	must(t, err)
	refuses(t, m.Disconnect(ctx, "s1", a.ID), "aren't finished")
	srv.Set(r.Tracking, "9", "Pending Return", "", "Wrong address")
	*now = now.Add(time.Hour)
	must(t, m.CheckCouriers(ctx, 10))
	if r, _ = m.openRecord(ctx, "s1", "3"); r.Progress != "Pending Return: Wrong address" || r.Status != delivery.Out {
		t.Fatalf("returning: %+v", r)
	}
	_, err = m.Finish(ctx, "s1", "3", false, "Wrong address")
	must(t, err)
	if len(srv.Received) != 1 {
		t.Fatal("the courier wasn't told that the parcel is back")
	}
	must(t, m.Disconnect(ctx, "s1", a.ID))
	must(t, m.db.QueryRow(`SELECT settings FROM delivery_companies`).Scan(&stored))
	if stored != "" {
		t.Fatal("the keys were kept")
	}
	_, err = m.Offer(ctx, "s1", parcelOffer(link, "4"))
	refuses(t, err, "isn't delivering for you now")
}

func TestCourierNoAnswer(t *testing.T) {
	m, srv, _ := setupCourier(t, 2)
	ctx := context.Background()
	shop := Shop{ID: "s1", Name: "Shop one", Currency: "LKR"}
	_, err := m.Connect(ctx, &shop, "koombiyo", keys)
	must(t, err)
	list, _ := m.Accounts(ctx, "s1")
	link := list[0].LinkID

	// booked, but the answer was lost: it asks, and finds it
	srv.DropAnswer("add_order")
	r, err := m.Offer(ctx, "s1", parcelOffer(link, "1"))
	must(t, err)
	if r.Tracking != "1001" || srv.Orders() != 1 {
		t.Fatalf("%+v, %d parcels", r, srv.Orders())
	}
	// asked, and that got lost too: the next try takes the first one back
	srv.DropAnswer("add_order", "all_orders")
	_, err = m.Offer(ctx, "s1", parcelOffer(link, "2"))
	refuses(t, err, "isn't answering")
	if srv.Orders() != 2 {
		t.Fatal("the stand-in should have booked it")
	}
	_, err = m.Offer(ctx, "s1", parcelOffer(link, "2"))
	refuses(t, err, "no Koombiyo parcel numbers left") // both are used
	if srv.Orders() != 1 {
		t.Fatalf("%d parcels are booked for one order", srv.Orders())
	}
}

func TestPlatformCourier(t *testing.T) {
	m, srv, now := setupCourier(t, 5)
	ctx := context.Background()
	shop := Shop{ID: "s1", Name: "Shop one", Currency: "LKR"}
	a, err := m.Connect(ctx, nil, "koombiyo", keys)
	must(t, err)
	if err := m.UsePlatform(ctx, shop, a.ID); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatalf("used before it was offered: %v", err)
	}
	if list, _ := m.Accounts(ctx, "s1"); len(list) != 1 || list[0].ID != 0 {
		t.Fatalf("shown before it was offered: %+v", list)
	}
	must(t, m.SetStatus(ctx, a.ID, Active))
	must(t, m.UsePlatform(ctx, shop, a.ID))
	list, err := m.Accounts(ctx, "s1")
	must(t, err)
	if len(list) != 2 || list[1].LinkID == 0 || list[1].Shop != "" {
		t.Fatalf("accounts: %+v", list)
	}
	r, err := m.Offer(ctx, "s1", parcelOffer(list[1].LinkID, "1"))
	must(t, err)
	if note, _ := srv.Order(r.Tracking)["special_note"].(string); !strings.Contains(note, "Shop one") {
		t.Errorf("the courier isn't told which shop: %q", note)
	}
	_, err = m.HandOver(ctx, "s1", "1", 250000)
	must(t, err)
	srv.Set(r.Tracking, "6", "Delivered", "400", "")
	*now = now.Add(time.Hour)
	must(t, m.CheckCouriers(ctx, 10))
	owed, err := m.PlatformBalances(ctx)
	must(t, err)
	if len(owed) != 1 || owed[0].Owed != 250000 || owed[0].Charges != 40000 {
		t.Fatalf("balances: %+v", owed)
	}
	must(t, m.SetStatus(ctx, a.ID, Suspended))
	_, err = m.LinkCourier(ctx, "s1", list[1].LinkID)
	refuses(t, err, "isn't delivering for you now")
	must(t, m.SetStatus(ctx, a.ID, Active))
	// a shop that stops doesn't take the platform's keys with it
	must(t, m.Disconnect(ctx, "s1", a.ID))
	must(t, m.UsePlatform(ctx, Shop{ID: "s2", Name: "Two", Currency: "LKR"}, a.ID))
	st, err := m.MakeStatement(ctx, "s1", list[1].LinkID)
	must(t, err)
	must(t, m.Settle(ctx, "s1", st.ID, "paid"))
	if owed, _ = m.PlatformBalances(ctx); len(owed) != 0 {
		t.Fatalf("still owed: %+v", owed)
	}
}
