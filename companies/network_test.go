package companies

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

func TestParsePoint(t *testing.T) {
	for in, want := range map[string][2]float64{
		"6.9271, 79.8612":   {6.9271, 79.8612},
		" (6.9271,79.8612)": {6.9271, 79.8612},
		"-33.8688 151.2093": {-33.8688, 151.2093},
		"https://www.google.com/maps/place/Kandy/@7.29,80.60,13z/data=!3m1!4b1!4m6!3m5!8m2!3d7.2906!4d80.6337": {7.2906, 80.6337},
		"https://maps.google.com/?q=6.9271,79.8612":                                                            {6.9271, 79.8612},
		"https://www.google.com/maps/@6.9271,79.86,1":                                                          {6.9271, 79.86},
	} {
		lat, lng, err := ParsePoint(in)
		if err != nil || lat != want[0] || lng != want[1] {
			t.Errorf("%s: %v %v %v", in, lat, lng, err)
		}
	}
	for _, in := range []string{"", "Kandy", "0, 0", "95, 10", "https://maps.app.goo.gl/abc123", "0771234567"} {
		if _, _, err := ParsePoint(in); err == nil {
			t.Errorf("%q was read as a place", in)
		}
	}
	if d := Distance(6.9271, 79.8612, 7.2906, 80.6337); d < 93 || d > 96 { // Colombo to Kandy
		t.Errorf("distance %v", d)
	}
}

func TestPricesForAddress(t *testing.T) {
	p := Prices{"": 500, "Kandy": 300, "Kandy Road": 200, "කොළඹ": 100}
	for _, c := range []struct {
		area, address string
		want          int64
	}{{"kandy", "", 300}, {"Zone A", "12 Kandy Road, Kelaniya", 200}, {"", "5 Lake Rd, KANDY", 300}, {"", "Kandyan Villa", 500}, {"", "1 මල් පාර, කොළඹ 7", 100}, {"", "", 500}} {
		if got, ok := p.ForAddress(c.area, c.address); !ok || got != c.want {
			t.Errorf("%q %q: %d", c.area, c.address, got)
		}
	}
	if _, ok := (Prices{"Galle": 1}).ForAddress("", "Matara"); ok {
		t.Error("a place without a price got one")
	}
}

// the shop is in Colombo
const shopLat, shopLng = 6.9271, 79.8612

func networked(t *testing.T, m *Manager, name string, lat float64, price int64) (*Company, *Member) {
	t.Helper()
	c, d := company(t, m, name)
	must(t, m.SetNetwork(context.Background(), c.ID, true, "lkr", Prices{"": price}))
	must(t, m.AddBase(context.Background(), c.ID, Base{Name: "Depot", Latitude: lat, Longitude: shopLng, RadiusKM: 10}))
	return c, d
}

func TestNetwork(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 123456789, time.UTC)
	m, _ := setup(t, Options{Now: func() time.Time { return now }})
	ctx := context.Background()
	near, driver := networked(t, m, "near", shopLat+0.03, 40000) // about 3.3 km
	cheap, _ := networked(t, m, "cheap", shopLat+0.02, 20000)    // about 2.2 km
	_, off := networked(t, m, "resting", shopLat, 10000)         // nobody on duty
	networked(t, m, "faraway", shopLat+1, 10000)                 // 111 km
	agreed, _ := networked(t, m, "agreed", shopLat+0.05, 90000)  // about 5.6 km
	must(t, m.DriverApp(off).SetDuty(ctx, false))
	shop := Shop{ID: "s1", Name: "Corner", Currency: "LKR"}
	l, err := m.Invite(ctx, shop, "agreed@example.com", Prices{"": 5000})
	must(t, err)
	s := Search{Shop: shop, Latitude: shopLat, Longitude: shopLng, MaxCash: 100000}
	names := func(s Search) string {
		list, err := m.Nearby(ctx, s, "1", now)
		must(t, err)
		out := ""
		for _, n := range list {
			out += n.Company + " "
		}
		return out
	}
	// the cheaper of the two that are about as near; not one that was only
	// invited, until it accepts
	if got := names(s); got != "cheap near " {
		t.Fatal(got)
	}
	must(t, m.Accept(ctx, agreed.ID, l.ID))
	if got := names(s); got != "cheap near agreed " {
		t.Fatal(got)
	}
	s.MaxFee = 30000 // what was agreed counts, not the price for everyone
	if got := names(s); got != "cheap agreed " {
		t.Fatal(got)
	}
	s.MaxFee = 1
	_, err = m.Nearby(ctx, s, "1", now)
	refused(t, err, "charges more")
	s.MaxFee = 0
	_, err = m.Nearby(ctx, Search{Shop: shop}, "1", now)
	refused(t, err, "where your branch is")
	_, err = m.Nearby(ctx, Search{Shop: shop, Latitude: 40, Longitude: 40}, "1", now)
	refused(t, err, "No delivery company collects")
	_, err = m.Nearby(ctx, Search{Shop: Shop{ID: "s2", Currency: "SAR"}, Latitude: shopLat, Longitude: shopLng}, "1", now)
	refused(t, err, "is free")

	// one doesn't answer, the next says no, the third is asked
	in := Offer{Ref: "1", Job: delivery.Job{Number: "A1", Customer: "Ruwan", Phone: "Ruwan", Address: "Kandy", Collect: 60000}}
	asked := ""
	r, err := m.SendNearby(ctx, s, in, time.Time{}, 5*time.Minute, func(_ int64, n Near) error { asked = n.Company; return nil })
	must(t, err)
	if asked != "cheap" || r.Company != "cheap" || r.Fee != 20000 || r.SearchAt == nil || r.AnswerBy == nil || !r.AnswerBy.Equal(now.Add(5*time.Minute).Truncate(time.Microsecond)) {
		t.Fatalf("%q %+v", asked, r)
	}
	must(t, m.ExpireOffers(ctx, 10))
	if open, _ := m.OpenJobs(ctx, "s1"); len(open) != 1 {
		t.Fatal("taken back too early")
	}
	now = now.Add(6 * time.Minute)
	must(t, m.ExpireOffers(ctx, 10))
	list, err := m.Unseen(ctx, "s1", 10)
	must(t, err)
	if len(list) != 1 || list[0].Status != Declined || list[0].Reason != NoAnswer {
		t.Fatalf("%+v", list)
	}
	r, err = m.SendNearby(ctx, s, in, *list[0].SearchAt, 5*time.Minute, nil)
	must(t, err)
	if r.Company != "near" || !r.SearchAt.Equal(*list[0].SearchAt) {
		t.Fatalf("%+v", r)
	}
	id, _ := number(r.ID)
	// the customer's name and number are for the company that takes the job
	customer := func(want string) {
		t.Helper()
		boss := *driver
		boss.Role = RoleManager
		d, err := m.Dispatcher(&boss)
		must(t, err)
		b, err := d.Board(ctx, "")
		must(t, err)
		if len(b.Jobs) != 1 || b.Jobs[0].Customer != want || b.Jobs[0].Phone != want || b.Jobs[0].Address != "Kandy" {
			t.Fatalf("%+v", b.Jobs)
		}
	}
	customer("")
	_, err = m.AcceptJob(ctx, near.ID, id)
	must(t, err)
	customer("Ruwan")
	r, err = m.DeclineJob(ctx, near.ID, id, "Too busy")
	must(t, err)
	r, err = m.SendNearby(ctx, s, in, *r.SearchAt, 0, nil)
	must(t, err)
	if r.Company != "agreed" || r.Fee != 5000 || r.AnswerBy != nil {
		t.Fatalf("%+v", r)
	}
	id, _ = number(r.ID)
	r, err = m.DeclineJob(ctx, agreed.ID, id, "")
	must(t, err)
	_, err = m.SendNearby(ctx, s, in, *r.SearchAt, 0, nil)
	refused(t, err, "No other")

	// an error before the offer stops it
	stop := errors.New("stop")
	if _, err = m.SendNearby(ctx, s, in, time.Time{}, 0, func(int64, Near) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if open, _ := m.OpenJobs(ctx, "s1"); len(open) != 0 {
		t.Fatal("offered all the same")
	}

	// a company the shop never met may only hold so much of its money;
	// what it agreed with one is its own affair
	r, err = m.SendNearby(ctx, s, in, time.Time{}, 0, nil)
	must(t, err)
	if r.Company != "cheap" {
		t.Fatal(r.Company)
	}
	s.Collect = 60000
	if got := names(s); got != "near agreed " {
		t.Fatal(got)
	}
	s.Collect = 0
	if got := names(s); got != "cheap near agreed " {
		t.Fatal(got)
	}

	// new prices count for the next order, not for this one
	must(t, m.SetNetwork(ctx, cheap.ID, true, "LKR", Prices{"": 25000}))
	in.Ref, in.Job.Collect = "2", 0
	r2, err := m.SendNearby(ctx, s, in, time.Time{}, 0, nil)
	must(t, err)
	if r2.Fee != 25000 || r2.LinkID != r.LinkID {
		t.Fatalf("%+v", r2)
	}
	if again, _ := m.record(ctx, mustNumber(t, r.ID)); again.Fee != 20000 {
		t.Fatal("the price of a job changed")
	}

	// a shop can turn what the network made into an agreement
	_, err = m.Invite(ctx, shop, "cheap@example.com", Prices{"": 15000})
	must(t, err)
	must(t, m.Accept(ctx, cheap.ID, r.LinkID))
	s.Collect = 99999999
	if got := names(s); got != "cheap agreed " {
		t.Fatal(got)
	}
	s.Collect = 0

	// who stopped working together isn't asked again
	links, err := m.ShopLinks(ctx, "s1")
	must(t, err)
	for _, l := range links {
		if l.CompanyName == "near" {
			if !l.Network {
				t.Fatal("not marked")
			}
			must(t, m.End(ctx, l.ID, near.ID, ""))
		}
	}
	if got := names(s); got != "cheap agreed " {
		t.Fatal(got)
	}
	// nor who switched the network off, or was suspended
	must(t, m.SetNetwork(ctx, cheap.ID, false, "LKR", Prices{"": 1}))
	must(t, m.SetStatus(ctx, agreed.ID, Suspended))
	_, err = m.Nearby(ctx, s, "1", now)
	refused(t, err, "No delivery company")
}

// The platform's fee counts for what the network brought a company and was
// delivered, at what it was when the job was offered.
func TestNetworkFees(t *testing.T) {
	m, _ := setup(t, Options{})
	ctx := context.Background()
	c, d := networked(t, m, "swift", shopLat, 30000)
	for price, want := range map[int64]int64{30000: 3500, 1000: 1000, 0: 0} {
		if got := (NetworkFee{Amount: 2000, Percent: 5}).Of(price); got != want {
			t.Errorf("fee of %d: %d", price, got)
		}
	}
	refused(t, m.SetNetworkFee(ctx, NetworkFee{Currency: "LKR", Percent: 101}), "percentage")
	must(t, m.SetNetworkFee(ctx, NetworkFee{Currency: "lkr", Amount: 2000, Percent: 5}))
	s := Search{Shop: Shop{ID: "s1", Name: "Corner", Currency: "LKR"}, Latitude: shopLat, Longitude: shopLng}
	deliver := func(ref string, before func()) {
		t.Helper()
		r, err := m.SendNearby(ctx, s, Offer{Ref: ref, Job: delivery.Job{Number: ref}}, time.Time{}, 0, nil)
		must(t, err)
		before()
		_, err = m.Assign(ctx, c.ID, mustNumber(t, r.ID), d.ID)
		must(t, err)
		if owed, _ := m.FeesOwed(ctx, c.ID); ref == "1" && len(owed) != 0 {
			t.Fatal("owed before it was delivered")
		}
		_, err = m.HandOver(ctx, "s1", ref, 0)
		must(t, err)
		_, err = m.DeliverJob(ctx, c.ID, d.ID, mustNumber(t, r.ID), delivery.Proof{})
		must(t, err)
	}
	// a new fee isn't for jobs already offered
	deliver("1", func() { must(t, m.SetNetworkFee(ctx, NetworkFee{Currency: "LKR", Amount: 1000})) })
	owed, err := m.FeesOwed(ctx, 0)
	must(t, err)
	if len(owed) != 1 || owed[0].Amount != 3500 || owed[0].Jobs != 1 || owed[0].Company != "swift" {
		t.Fatalf("%+v", owed)
	}
	deliver("2", func() {})
	refused(t, m.FeesPaid(ctx, owed[0]), "changed since")
	owed, _ = m.FeesOwed(ctx, c.ID)
	if len(owed) != 1 || owed[0].Amount != 4500 || owed[0].Jobs != 2 {
		t.Fatalf("%+v", owed)
	}
	must(t, m.FeesPaid(ctx, owed[0]))
	refused(t, m.FeesPaid(ctx, owed[0]), "changed since")
	// once the two have an agreement there is no fee
	_, err = m.Invite(ctx, s.Shop, c.Email, Prices{"": 20000})
	must(t, err)
	links, _ := m.ShopLinks(ctx, "s1")
	must(t, m.Accept(ctx, c.ID, links[0].ID))
	deliver("3", func() {})
	if owed, _ = m.FeesOwed(ctx, 0); len(owed) != 0 {
		t.Fatalf("%+v", owed)
	}
}

func mustNumber(t *testing.T, id string) int64 {
	t.Helper()
	n, err := number(id)
	must(t, err)
	return n
}

func TestNetworkSettings(t *testing.T) {
	told := ""
	m, _ := setup(t, Options{OnCompany: func(c Company) { told += c.Name + " " + c.Status + ", " }})
	ctx := context.Background()
	c, _ := company(t, m, "a")
	if told != "a pending, a active, " {
		t.Fatal(told)
	}
	other, _ := company(t, m, "b")
	refused(t, m.SetNetwork(ctx, c.ID, true, "LKR", nil), "at least one price")
	refused(t, m.SetNetwork(ctx, c.ID, true, "", Prices{"": 1}), "currency")
	refused(t, m.AddBase(ctx, c.ID, Base{Name: "x", Latitude: 1, Longitude: 1}), "how far")
	refused(t, m.AddBase(ctx, c.ID, Base{Name: "x", RadiusKM: 5}), "on the map")
	must(t, m.AddBase(ctx, c.ID, Base{Name: "x", Latitude: 1, Longitude: 1, RadiusKM: 5}))
	n, err := m.Network(ctx, c.ID)
	must(t, err)
	if n.On || len(n.Bases) != 1 {
		t.Fatalf("%+v", n)
	}
	if err := m.RemoveBase(ctx, other.ID, n.Bases[0].ID); !errors.Is(err, delivery.ErrNotFound) {
		t.Fatal("another company's place was removed")
	}
	must(t, m.RemoveBase(ctx, c.ID, n.Bases[0].ID))
}
