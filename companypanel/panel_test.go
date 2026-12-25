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
	"github.com/hmmdlthf/golaravel/pkg/golaravel"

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

func start(t *testing.T) web {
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
	m := companies.New(db, companies.Options{})
	app := golaravel.New()

	co := filament.NewPanel("delivery").Path("/delivery")
	Company(co, m, CompanyOptions{Key: "a key of the app for tests only", Registration: true})
	// the token is the shop's id; "clerk" may only look
	shop := filament.NewPanel("shop").Path("/shop").TokenValidator(func(_ *filament.Context, token string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: token, Login: token}, nil
	})
	id := func(ctx *filament.Context) string { return ctx.User().GetAuthIdentifier() }
	links, st := ShopScreens(m, ShopOptions{
		Shop: func(ctx *filament.Context) (companies.Shop, error) {
			if ctx.User() == nil || id(ctx) == "nobody" {
				return companies.Shop{}, delivery.Error("no")
			}
			s := strings.TrimPrefix(id(ctx), "clerk-")
			return companies.Shop{ID: s, Name: "Shop " + s, Currency: "LKR"}, nil
		},
		MayManage: func(ctx *filament.Context) bool { return !strings.HasPrefix(id(ctx), "clerk-") },
	})
	shop.Resources(links, st)
	platform := filament.NewPanel("platform").Path("/platform").TokenValidator(func(_ *filament.Context, token string) (auth.Authenticatable, error) {
		return &filament.PanelUser{ID: token, Login: token}, nil
	})
	platform.Resource(PlatformScreen(m, "", func(ctx *filament.Context) bool { return ctx.User() != nil && id(ctx) == "ops" }))
	for _, p := range []*filament.Panel{co, shop, platform} {
		if err := p.Register(app); err != nil {
			t.Fatal(err)
		}
	}
	Routes(app.Router, co, m)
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
