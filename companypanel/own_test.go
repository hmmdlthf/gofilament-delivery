package companypanel

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// A company adds a customer of its own, gets a delivery from their page and
// types one in, pays its driver and settles, all through its panel.
func TestOwnCustomerScreens(t *testing.T) {
	w := start(t)
	const api = "/delivery/api/resources/"
	sign := func(name, email string) string {
		w.ok("POST", "/delivery/api/register", "", map[string]string{"name": name, "email": email, "password": "manager-pass", "password_confirmation": "manager-pass"})
		return w.login(email, "manager-pass")
	}
	boss, rival := sign("Swift", "boss@swift.test"), sign("Rival", "boss@rival.test")
	shop := map[string]any{"name": "Lakmini Flowers", "phone": "0112000000", "address": "1 Galle Road", "currency": "LKR", "default_price": "200", "km_price": "50", "free_km": "2"}
	w.no("POST", api+"delivery-customers", boss, shop, "approved")
	w.ok("POST", "/platform/api/resources/delivery-companies/1/actions/approve", "ops", map[string]any{})
	w.ok("POST", "/platform/api/resources/delivery-companies/2/actions/approve", "ops", map[string]any{})
	w.no("POST", api+"delivery-customers", boss, map[string]any{"name": "x", "currency": "LKR", "default_price": "200", "place": "somewhere"}, "place")
	w.ok("POST", api+"delivery-customers", boss, shop)
	shop["areas"] = map[string]any{"Kandy": "900"}
	w.ok("PUT", api+"delivery-customers/1", boss, shop)
	if out := w.ok("GET", api+"delivery-customers/1", boss, nil); !strings.Contains(out, `"Kandy":"900.00"`) || !strings.Contains(out, `"km_price":"50.00"`) {
		t.Fatal(out)
	}
	w.no("PUT", api+"delivery-customers/1", rival, shop, "")
	if out := w.ok("GET", api+"delivery-shops", boss, nil); strings.Contains(out, "Lakmini") {
		t.Fatal("their own customer is among the shops")
	}

	w.ok("POST", api+"delivery-drivers", boss, map[string]any{"name": "Kamal", "login": "kamal", "password": "driver-pass", "role": "driver"})
	w.ok("POST", api+"delivery-drivers/3/actions/pay", boss, map[string]any{"amount": "50", "percent": "10"})
	if out := w.ok("GET", api+"delivery-drivers", boss, nil); !strings.Contains(out, "50.00 + 10%") {
		t.Fatal(out)
	}
	kamal := w.login("kamal", "driver-pass")
	for _, s := range []string{"delivery-customers", "delivery-own-jobs", "delivery-driver-pay", "delivery-profit"} {
		if code, out := w.do("GET", api+s, kamal, nil); code < 400 {
			t.Fatalf("a driver read %s: %s", s, out)
		}
	}
	w.no("POST", api+"delivery-customers", kamal, shop, "")

	// their page
	w.ok("POST", api+"delivery-customers/1/actions/page", boss, map[string]any{})
	page := regexp.MustCompile(`https://pos\.test(` + SendPath + `/[0-9a-f]{40})`).FindStringSubmatch(w.ok("GET", api+"delivery-customers", boss, nil))
	if page == nil {
		t.Fatal("no page")
	}
	send := func(path string, v url.Values) (int, string) {
		r := httptest.NewRequest("POST", "http://example.com"+path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		w.h.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	if code, out := send(page[1], url.Values{"receiver": {"Nimal"}, "collect": {"12"}}); code != 422 || !strings.Contains(out, "Enter the address") || !strings.Contains(out, `value="Nimal"`) {
		t.Fatal(code, out)
	}
	if code, out := send(page[1], url.Values{"receiver": {"<script>x"}, "address": {"2 Hill St, Kandy"}, "items": {"Roses"}, "collect": {"1,500"}, "charge": {"0"}}); code != http.StatusSeeOther {
		t.Fatal(code, out)
	}
	if code, _ := send(SendPath+"/"+strings.Repeat("0", 40), url.Values{"receiver": {"Nimal"}}); code != 404 {
		t.Fatal("a page with a made up address", code)
	}
	if out := w.ok("GET", page[1], "", nil); !strings.Contains(out, "D-1") || strings.Contains(out, "<script>x") || strings.Contains(out, "900.00") || !strings.Contains(out, "sets the charge") || !strings.Contains(out, "Waiting for an answer") {
		t.Fatal(out)
	}
	if out := w.ok("GET", page[1]+"?lang=ar", "", nil); !strings.Contains(out, `dir="rtl"`) || strings.Contains(out, "Waiting for an answer") || strings.Contains(out, "Send a delivery") {
		t.Fatal(out)
	}

	// typed in
	job := map[string]any{"customer": "1", "receiver": "Sunil", "address": "5 Lake Road", "items": "Roses\nCard", "due": "2027-01-03T18:00"}
	w.no("POST", api+"delivery-own-jobs", boss, job, "by distance")
	job["km"] = "5"
	w.no("POST", api+"delivery-own-jobs", rival, job, "")
	w.ok("POST", api+"delivery-own-jobs", boss, job)
	w.ok("POST", api+"delivery-own-jobs/1/actions/charge", boss, map[string]any{"charge": "1000"})
	if code, _ := w.do("POST", api+"delivery-own-jobs/1/actions/charge", rival, map[string]any{"charge": "1"}); code < 400 {
		t.Fatal("another company changed the charge")
	}
	if out := w.ok("GET", api+"delivery-own-jobs?search=sunil", boss, nil); !strings.Contains(out, "350.00") || strings.Contains(out, "D-1\"") {
		t.Fatal(out)
	}

	w.ok("POST", "/delivery/api/delivery/board/assign", boss, map[string]any{"jobs": []string{"1", "2"}, "carrier": "3"})
	if out := w.ok("GET", "/delivery/api/delivery/board", boss, nil); !strings.Contains(out, `"may_collect":true`) {
		t.Fatal(out)
	}
	w.ok("POST", "/delivery/api/delivery/driver/jobs/1/collected", kamal, map[string]any{})
	w.ok("POST", "/delivery/api/delivery/board/jobs/2/collected", boss, map[string]any{})
	w.ok("POST", "/delivery/api/delivery/driver/jobs/1/delivered", kamal, map[string]any{})

	out := w.ok("GET", api+"delivery-driver-pay", boss, nil)
	id := regexp.MustCompile(`3-LKR-1-150000-15000`).FindString(out)
	if id == "" || !strings.Contains(out, "1,350.00") {
		t.Fatal(out)
	}
	w.ok("POST", "/delivery/api/delivery/driver/jobs/2/delivered", kamal, map[string]any{})
	w.no("POST", api+"delivery-driver-pay/"+id+"/actions/settle", boss, map[string]any{}, "")
	w.ok("POST", api+"delivery-driver-pay/3-LKR-2-150000-23500/actions/settle", boss, map[string]any{})

	w.ok("POST", api+"delivery-customers/1/actions/statement", boss, map[string]any{})
	w.ok("POST", api+"delivery-statements/1/actions/settle", boss, map[string]any{"reference": "cash"})
	if out := w.ok("GET", api+"delivery-statements", boss, nil); !strings.Contains(out, "cash") || !strings.Contains(out, "150.00") {
		t.Fatal(out)
	}
	if out := w.ok("GET", api+"delivery-profit", boss, nil); !strings.Contains(out, "1,115.00") {
		t.Fatal(out)
	}
	w.ok("POST", api+"delivery-customers/actions/busy", boss, map[string]any{"hours": "", "percent": ""})
}
