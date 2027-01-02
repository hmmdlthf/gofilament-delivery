package companypanel

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/courier"
	"github.com/hmmdlthf/golaravel/pkg/courier/couriertest"
	"github.com/hmmdlthf/golaravel/pkg/courier/koombiyo"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/session"

	"github.com/hmmdlthf/gofilament-delivery/companies"
	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

type web struct {
	t *testing.T
	h http.Handler
	m *companies.Manager
}

func (w web) do(method, path, token string, body any) (int, string) {
	w.t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "http://example.com"+path, strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	return rec.Code, rec.Body.String()
}

func (w web) ok(method, path, token string, body any) string {
	w.t.Helper()
	code, out := w.do(method, path, token, body)
	if code < 200 || code > 299 {
		w.t.Fatalf("%s %s: %d %s", method, path, code, out)
	}
	return out
}

func (w web) no(method, path, token string, body any, want string) {
	w.t.Helper()
	code, out := w.do(method, path, token, body)
	if code < 400 || !strings.Contains(out, want) {
		w.t.Fatalf("%s %s: want a refusal with %q, got %d %s", method, path, want, code, out)
	}
}

func (w web) login(name, pass string) string {
	w.t.Helper()
	var v struct{ Token string }
	_ = json.Unmarshal([]byte(w.ok("POST", "/delivery/api/login", "", map[string]string{"username": name, "password": pass})), &v)
	if v.Token == "" {
		w.t.Fatal("no token")
	}
	return v.Token
}

func start(t *testing.T, couriers ...courier.Courier) web {
	t.Helper()
	url := os.Getenv("TEST_DB_URL")
	if url == "" {
		t.Skip("TEST_DB_URL is not set")
	}
	admin, err := sql.Open("postgres", url)
	if err != nil {
		t.Fatal(err)
	}
	schema := "delivery_panel_" + strconv.FormatInt(time.Now().UnixNano(), 36)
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
	if _, err := db.Exec(companies.Schema); err != nil {
		t.Fatal(err)
	}
	m := companies.New(db, companies.Options{Couriers: couriers, Encrypter: session.NewEncrypter("tests only")})
	app := golaravel.New()

	co := filament.NewPanel("delivery").Path("/delivery")
	Company(co, m, CompanyOptions{Key: "a key of the app for tests only", Registration: true, SiteURL: "https://pos.test"})
	// the token is the shop's id; "clerk" may only look
	shop := filament.NewPanel("shop").Path("/shop").TokenValidator(func(_ *filament.Context, token string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: token, Login: token}, nil
	})
	id := func(ctx *filament.Context) string { return ctx.User().GetAuthIdentifier() }
	shopOf := func(ctx *filament.Context) (companies.Shop, error) {
		if ctx.User() == nil || id(ctx) == "nobody" {
			return companies.Shop{}, delivery.Error("no")
		}
		s := strings.TrimPrefix(id(ctx), "clerk-")
		return companies.Shop{ID: s, Name: "Shop " + s, Currency: "LKR"}, nil
	}
	manages := func(ctx *filament.Context) bool { return !strings.HasPrefix(id(ctx), "clerk-") }
	links, st := ShopScreens(m, ShopOptions{Shop: shopOf, MayManage: manages})
	shop.Resources(links, st, Couriers(m, CourierOptions{Shop: shopOf, May: manages, SiteURL: "https://pos.test", Platform: "GoTest"}))
	platform := filament.NewPanel("platform").Path("/platform").TokenValidator(func(_ *filament.Context, token string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: token, Login: token}, nil
	})
	ops := func(ctx *filament.Context) bool { return ctx.User() != nil && id(ctx) == "ops" }
	platform.Resources(PlatformScreen(m, "", ops), Couriers(m, CourierOptions{May: ops, SiteURL: "https://pos.test"}), CourierBalances(m, "", ops),
		NetworkFees(m, "", ops, []string{"LKR", "SAR"}))
	for _, p := range []*filament.Panel{co, shop, platform} {
		if err := p.Register(app); err != nil {
			t.Fatal(err)
		}
	}
	Routes(app.Router, co, m)
	CourierHooks(app.Router, m)
	SendPages(app.Router, m, func(r *http.Request) string { return r.URL.Query().Get("lang") })
	return web{t, app, m}
}

// A company signs up, is approved, agrees prices with a shop, adds a
// driver, delivers, and is settled with, all through the panels.
func TestPanels(t *testing.T) {
	w := start(t)
	w.ok("POST", "/delivery/api/register", "", map[string]string{"name": "Swift", "email": "boss@swift.test", "password": "manager-pass", "password_confirmation": "manager-pass"})
	boss := w.login("boss@swift.test", "manager-pass")
	const drivers, shops, sts = "/delivery/api/resources/delivery-drivers", "/delivery/api/resources/delivery-shops", "/delivery/api/resources/delivery-statements"
	const mine, mineSt = "/shop/api/resources/delivery-companies", "/shop/api/resources/delivery-company-statements"
	const plat = "/platform/api/resources/delivery-companies"

	w.no("POST", mine, "a", map[string]any{"email": "boss@swift.test", "default_price": "300"}, "sign up first")
	w.no("GET", plat, "someone", nil, "")
	w.ok("POST", plat+"/1/actions/approve", "ops", map[string]any{})

	w.no("POST", mine, "a", map[string]any{"email": "boss@swift.test"}, "at least one price")
	w.no("POST", mine, "a", map[string]any{"email": "boss@swift.test", "default_price": "cheap"}, "isn't a price")
	w.no("POST", mine, "clerk-a", map[string]any{"email": "boss@swift.test", "default_price": "300"}, "")
	w.ok("POST", mine, "a", map[string]any{"email": "boss@swift.test", "default_price": "1,300.50", "areas": map[string]any{"Colombo 5": "200"}})
	if out := w.ok("GET", shops, boss, nil); !strings.Contains(out, "Shop a") || !strings.Contains(out, "Invited") || !strings.Contains(out, "1,300.50") && !strings.Contains(out, "1300.50") {
		t.Fatal(out)
	}
	w.ok("POST", shops+"/1/actions/accept", boss, map[string]any{})

	w.no("POST", drivers, boss, map[string]any{"name": "Kamal", "login": "kamal", "password": "short", "role": "driver"}, "8 characters")
	w.ok("POST", drivers, boss, map[string]any{"name": "Kamal", "login": "kamal", "password": "driver-pass", "role": "driver"})
	w.no("POST", drivers, boss, map[string]any{"name": "Other", "login": "KAMAL", "password": "driver-pass", "role": "driver"}, "already signs in")
	kamal := w.login("kamal", "driver-pass")
	// a driver sees their deliveries and nothing else
	for _, path := range []string{drivers, shops, sts, "/delivery/api/delivery/board"} {
		if code, out := w.do("GET", path, kamal, nil); code < 400 && strings.Contains(out, "Kamal") || code < 400 && strings.Contains(out, "Shop a") {
			t.Fatalf("a driver read %s: %s", path, out)
		}
	}
	w.no("POST", drivers, kamal, map[string]any{"name": "Friend", "login": "friend", "password": "driver-pass", "role": "driver"}, "")
	w.no("POST", shops+"/1/actions/end", kamal, map[string]any{}, "")
	w.no("GET", "/delivery/api/delivery/driver", "not-a-token", nil, "")

	ctx := context.Background()
	if _, err := w.m.Offer(ctx, "a", companies.Offer{LinkID: 1, Ref: "9", Job: delivery.Job{Number: "ORD/9", Customer: "Ruwan", Area: "Colombo 5"}}); err != nil {
		t.Fatal(err)
	}
	w.ok("POST", "/delivery/api/delivery/board/assign", boss, map[string]any{"jobs": []string{"1"}, "carrier": "2"})
	if _, err := w.m.HandOver(ctx, "a", "9", 100000); err != nil {
		t.Fatal(err)
	}
	if out := w.ok("GET", "/delivery/api/delivery/driver", kamal, nil); !strings.Contains(out, "ORD/9") {
		t.Fatal(out)
	}
	w.no("POST", drivers+"/2/actions/off", boss, map[string]any{}, "still have deliveries")
	w.ok("POST", "/delivery/api/delivery/driver/jobs/1/delivered", kamal, map[string]any{})

	if out := w.ok("GET", mine, "clerk-a", nil); !strings.Contains(out, "1,000") && !strings.Contains(out, "1000") {
		t.Fatal(out)
	}
	if out := w.ok("GET", mine, "b", nil); strings.Contains(out, "Swift") {
		t.Fatal("another shop sees the company")
	}
	w.no("POST", mine+"/1/actions/statement", "b", map[string]any{}, "")
	w.no("POST", mine+"/1/actions/statement", "clerk-a", map[string]any{}, "")
	w.ok("POST", mine+"/1/actions/statement", "a", map[string]any{})
	if out := w.ok("GET", sts, boss, nil); !strings.Contains(out, "DS-1") || !strings.Contains(out, "800") || !strings.Contains(out, "Not paid") {
		t.Fatal(out)
	}
	w.no("POST", mineSt+"/1/actions/settle", "clerk-a", map[string]any{}, "")
	w.ok("POST", mineSt+"/1/actions/settle", "a", map[string]any{"reference": "BOC 1"})
	if out := w.ok("GET", sts, boss, nil); !strings.Contains(out, "BOC 1") {
		t.Fatal(out)
	}

	w.ok("POST", drivers+"/2/actions/password", boss, map[string]any{"password": "changed-pass"})
	w.no("GET", "/delivery/api/delivery/driver", kamal, nil, "")
	w.ok("POST", plat+"/1/actions/suspend", "ops", map[string]any{})
	w.no("GET", "/delivery/api/delivery/board", boss, nil, "")
}

// A shop enters its own keys, another uses the platform's, and neither sees
// more than it should.
func TestCourierScreens(t *testing.T) {
	srv := couriertest.NewKoombiyo(5)
	defer srv.Close()
	w := start(t, koombiyo.New(koombiyo.Options{BaseURL: srv.URL}))
	const mine, plat, owed = "/shop/api/resources/delivery-couriers", "/platform/api/resources/delivery-couriers", "/platform/api/resources/courier-balances"
	keys := map[string]any{"api_key": couriertest.KoombiyoKey, "password": couriertest.KoombiyoPassword, "label": "A6"}

	if out := w.ok("GET", mine, "a", nil); !strings.Contains(out, "Koombiyo") || !strings.Contains(out, "Not connected") {
		t.Fatal(out)
	}
	w.no("POST", mine+"/koombiyo-0/actions/connect-koombiyo", "clerk-a", keys, "")
	w.no("POST", mine+"/koombiyo-0/actions/connect-koombiyo", "a", map[string]any{"api_key": "x", "password": "y"}, "Invalid api key")
	w.ok("POST", mine+"/koombiyo-0/actions/connect-koombiyo", "a", keys)
	out := w.ok("GET", mine, "a", nil)
	if !strings.Contains(out, "Ready") || !strings.Contains(out, "https://pos.test"+HookPath+"/") {
		t.Fatal(out)
	}
	for _, secret := range []string{couriertest.KoombiyoKey, couriertest.KoombiyoPassword} {
		if strings.Contains(out, secret) {
			t.Fatal("a key is shown")
		}
	}
	hook := out[strings.Index(out, HookPath+"/"):]
	hook = hook[:strings.Index(hook, `"`)]
	w.ok("POST", hook, "", map[string]any{"waybill_id": "1", "status_id": "6"})
	w.no("POST", HookPath+"/nothing", "", map[string]any{}, "")
	if out := w.ok("GET", mine, "b", nil); strings.Contains(out, "Ready") || strings.Contains(out, HookPath) {
		t.Fatal("another shop sees the account: " + out)
	}
	w.no("POST", mine+"/koombiyo-1/actions/disconnect", "b", map[string]any{}, "")

	w.no("GET", plat, "someone", nil, "")
	w.no("GET", owed, "someone", nil, "")
	w.no("POST", plat+"/koombiyo-0/actions/connect-koombiyo", "someone", keys, "")
	w.ok("POST", plat+"/koombiyo-0/actions/connect-koombiyo", "ops", keys)
	if out := w.ok("GET", plat, "ops", nil); !strings.Contains(out, "Only connected") {
		t.Fatal(out)
	}
	w.no("POST", mine+"/koombiyo-2/actions/use", "b", map[string]any{}, "") // not offered yet
	w.ok("POST", plat+"/koombiyo-2/actions/offer", "ops", map[string]any{})
	w.no("POST", mine+"/koombiyo-2/actions/connect-koombiyo", "b", keys, "") // the platform's own keys
	w.ok("POST", mine+"/koombiyo-2/actions/use", "b", map[string]any{})
	if out := w.ok("GET", mine, "b", nil); !strings.Contains(out, "GoTest's") || !strings.Contains(out, "Ready") || strings.Contains(out, HookPath) {
		t.Fatal(out)
	}

	ctx := context.Background()
	list, err := w.m.Accounts(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.m.Offer(ctx, "b", companies.Offer{LinkID: list[len(list)-1].LinkID, Ref: "1", Parcel: companies.Parcel{Place: "45"},
		Job: delivery.Job{Number: "1", Customer: "Nimal", Phone: "0712345678", Address: "45 Temple Road", Items: []string{"Shirt"}, Collect: 250000}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.m.HandOver(ctx, "b", "1", 250000); err != nil {
		t.Fatal(err)
	}
	if _, err := w.m.Finish(ctx, "b", "1", true, ""); err != nil {
		t.Fatal(err)
	}
	if out := w.ok("GET", owed, "ops", nil); !strings.Contains(out, "Shop b") || !strings.Contains(out, "2,500") {
		t.Fatal(out, r)
	}
	// the platform's list of companies has people behind them
	if out := w.ok("GET", "/platform/api/resources/delivery-companies", "ops", nil); strings.Contains(out, "Koombiyo") {
		t.Fatal(out)
	}
	w.ok("POST", mine+"/koombiyo-1/actions/disconnect", "a", map[string]any{})
}

// A company opens itself to shops nearby, and a driver can't.
func TestNearbyScreen(t *testing.T) {
	w := start(t)
	w.ok("POST", "/delivery/api/register", "", map[string]string{"name": "Swift", "email": "boss@swift.test", "password": "manager-pass", "password_confirmation": "manager-pass"})
	boss := w.login("boss@swift.test", "manager-pass")
	w.ok("POST", "/platform/api/resources/delivery-companies/1/actions/approve", "ops", map[string]any{})
	const near = "/delivery/api/resources/delivery-nearby"
	w.ok("POST", "/delivery/api/resources/delivery-drivers", boss, map[string]any{"name": "Kamal", "login": "kamal", "password": "driver-pass", "role": "driver"})
	kamal := w.login("kamal", "driver-pass")

	w.no("POST", near, boss, map[string]any{"name": "Kandy", "place": "Kandy", "radius": "5"}, "latitude and longitude")
	w.no("POST", near, boss, map[string]any{"name": "Kandy", "place": "7.29, 80.63", "radius": "900"}, "200 km")
	w.no("POST", near, kamal, map[string]any{"name": "Kandy", "place": "7.29, 80.63", "radius": "5"}, "")
	w.ok("POST", near, boss, map[string]any{"name": "Kandy", "place": "7.29, 80.63", "radius": "5"})
	if out := w.ok("GET", near, boss, nil); !strings.Contains(out, "5 km") {
		t.Fatal(out)
	}
	const set = near + "/actions/prices"
	w.no("POST", set, boss, map[string]any{"on": true, "currency": "LKR"}, "at least one price")
	w.no("POST", set, kamal, map[string]any{"on": true, "currency": "LKR", "default_price": "300"}, "")
	w.ok("POST", set, boss, map[string]any{"on": true, "currency": "LKR", "default_price": "300", "areas": map[string]any{"Peradeniya": "250.50"}})
	// the form opens with what was saved
	if out := w.ok("GET", set+"/form", boss, nil); !strings.Contains(out, "300.00") || !strings.Contains(out, "250.50") || !strings.Contains(out, "LKR") {
		t.Fatal(out)
	}
	if out := w.ok("GET", "/platform/api/resources/delivery-companies", "ops", nil); !strings.Contains(out, `"nearby":"Yes"`) {
		t.Fatal(out)
	}

	const fees = "/platform/api/resources/delivery-network-fees"
	w.no("POST", fees+"/actions/fee", "ops", map[string]any{"currency": "LKR", "percent": "many"}, "percentage")
	w.no("POST", fees+"/actions/fee", boss, map[string]any{"currency": "LKR", "percent": "5"}, "")
	w.ok("POST", fees+"/actions/fee", "ops", map[string]any{"currency": "LKR", "amount": "10", "percent": "2"})

	ctx := context.Background()
	r, err := w.m.SendNearby(ctx, companies.Search{Shop: companies.Shop{ID: "a", Name: "Shop a", Currency: "LKR"}, Latitude: 7.28, Longitude: 80.63},
		companies.Offer{Ref: "1", Job: delivery.Job{Number: "1", Address: "3 Hill Road, Peradeniya"}}, time.Time{}, time.Minute, nil)
	if err != nil || r.Fee != 25050 {
		t.Fatal(err, r)
	}
	if out := w.ok("GET", "/delivery/api/delivery/board", boss, nil); !strings.Contains(out, "answer_by") || !strings.Contains(out, `"pay":25050`) {
		t.Fatal(out)
	}
	if out := w.ok("GET", "/shop/api/resources/delivery-companies", "a", nil); !strings.Contains(out, "Nearby") || !strings.Contains(out, "Swift") {
		t.Fatal(out)
	}
	if _, err := w.m.HandOver(ctx, "a", "1", 0); err == nil {
		t.Fatal("left before it was accepted")
	}
	if _, err := w.m.Assign(ctx, r.CompanyID, 1, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := w.m.HandOver(ctx, "a", "1", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := w.m.DeliverJob(ctx, r.CompanyID, 2, 1, delivery.Proof{}); err != nil {
		t.Fatal(err)
	}
	if out := w.ok("GET", fees, "ops", nil); !strings.Contains(out, "15.01") || !strings.Contains(out, "Swift") { // 10 and 2% of 250.50
		t.Fatal(out)
	}
	w.ok("POST", fees+"/"+strconv.FormatInt(r.CompanyID, 10)+"-LKR/actions/paid", "ops", map[string]any{})
	if out := w.ok("GET", fees, "ops", nil); strings.Contains(out, "Swift") {
		t.Fatal(out)
	}
	w.no("POST", near+"/1/actions/remove", kamal, map[string]any{}, "")
	w.ok("POST", near+"/1/actions/remove", boss, map[string]any{})
}
