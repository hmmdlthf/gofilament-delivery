package companypanel

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"time"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	gcontext "github.com/hmmdlthf/golaravel/pkg/context"
	"github.com/hmmdlthf/golaravel/pkg/payment"
	"github.com/hmmdlthf/golaravel/pkg/ratelimit"
	"github.com/hmmdlthf/golaravel/pkg/router"
	"github.com/hmmdlthf/golaravel/pkg/translation"

	"github.com/hmmdlthf/gofilament-delivery/companies"
	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// SendPath is where SendPages serves the page of a company's own customer:
// SendPath + "/" + its key.
const SendPath = "/delivery-send"

// SendPages serves the pages where the customers of a delivery company send
// it deliveries. The secret address is all that lets them in, so there is no
// session to protect: exempt SendPath from CSRF checks. locale is the
// language of a request (nil: English).
func SendPages(r *router.Router, m *companies.Manager, locale func(r *http.Request) string) {
	in := func(c *gcontext.Context) string {
		if locale == nil {
			return "en"
		}
		return locale(c.Request)
	}
	show := func(c *gcontext.Context, p *companies.Page, status int, form map[string]any, problem string) error {
		lang := in(c)
		t := func(s string) string { return filament.SharedWords().Translate(lang, s) }
		v := sendView{Lang: lang, Dir: "ltr", Page: p, Form: form, Problem: t(problem), Sent: c.Query("sent") != "", KM: p.KMPrice > 0}
		if translation.IsRTL(lang) {
			v.Dir = "rtl"
		}
		zone := m.Zone(p.Currency)
		for _, j := range p.Jobs {
			row := sendJob{Number: j.Number, Date: j.CreatedAt.In(zone).Format("2006-01-02 15:04"), To: j.Customer, Address: j.Address,
				State: t(sentStates[j.Status]), Reason: j.Reason, Charge: payment.FormatMoney(j.Fee, j.Currency)}
			// without the distance it is only a part of the price
			if j.Status == delivery.Offered && j.KM == nil && p.KMPrice > 0 {
				row.Charge = ""
			}
			if j.Collect > 0 {
				row.Collect = payment.FormatMoney(j.Collect, j.Currency)
			}
			v.Jobs = append(v.Jobs, row)
		}
		var b bytes.Buffer
		tpl, err := sendPage.Clone()
		if err != nil {
			return err
		}
		if err := tpl.Funcs(template.FuncMap{"t": t}).Execute(&b, v); err != nil {
			return err
		}
		// the address is the key: keep it out of searches, caches and the
		// Referer of links
		c.SetHeader("Referrer-Policy", "no-referrer")
		c.SetHeader("X-Robots-Tag", "noindex, nofollow")
		c.SetHeader("Cache-Control", "no-store")
		c.SetHeader("X-Frame-Options", "DENY")
		return c.HTML(status, b.String())
	}
	page := func(c *gcontext.Context) (*companies.Page, error) {
		p, err := m.PageOf(c.Context(), c.Param("key"))
		if errors.Is(err, delivery.ErrNotFound) {
			return nil, c.String(http.StatusNotFound, "%s", filament.SharedWords().Translate(in(c), "This page isn't there any more. Ask the delivery company for a new address."))
		}
		return p, err
	}
	r.GET(SendPath+"/:key", ratelimit.ThrottleMax(120, time.Minute), func(c *gcontext.Context) error {
		p, err := page(c)
		if p == nil || err != nil {
			return err
		}
		return show(c, p, http.StatusOK, map[string]any{}, "")
	})
	r.POST(SendPath+"/:key", ratelimit.ThrottleMax(20, time.Minute), func(c *gcontext.Context) error {
		c.Request.Body = http.MaxBytesReader(&c.Response, c.Request.Body, 64<<10)
		p, err := page(c)
		if p == nil || err != nil {
			return err
		}
		form := map[string]any{}
		for _, k := range []string{"receiver", "phone", "address", "area", "place", "items", "note", "collect"} {
			form[k] = c.FormValue(k)
		}
		job, err := readJob(form)
		if err == nil {
			_, err = m.SendJob(c.Context(), p.Key, job)
		}
		if err != nil {
			problem, ok := told(err)
			if !ok {
				return err
			}
			return show(c, p, http.StatusUnprocessableEntity, form, problem)
		}
		// so that loading the page again doesn't send it twice
		return c.Redirect(http.StatusSeeOther, SendPath+"/"+p.Key+"?sent=1")
	})
}

// told is the message of an error that is for the customer.
func told(err error) (string, bool) {
	var v *forms.ValidationError
	if errors.As(err, &v) {
		for _, s := range v.Errors {
			return s, true
		}
	}
	var e delivery.Error
	if errors.As(err, &e) {
		return e.Error(), true
	}
	return "", false
}

var sentStates = map[delivery.Status]string{delivery.Offered: "Waiting for an answer", delivery.Ready: "Accepted", delivery.Assigned: "A driver is coming",
	delivery.Out: "On the way", delivery.Delivered: "Delivered", delivery.Failed: "Came back", companies.Declined: "Declined", companies.Cancelled: "Cancelled"}

type sendJob struct{ Number, Date, To, Address, State, Reason, Collect, Charge string }

type sendView struct {
	Lang, Dir, Problem string
	Page               *companies.Page
	Form               map[string]any
	Sent, KM           bool
	Jobs               []sendJob
}

var sendPage = template.Must(template.New("send").Funcs(template.FuncMap{"t": func(s string) string { return s }}).Parse(`<!DOCTYPE html>
<html lang="{{.Lang}}" dir="{{.Dir}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{t "Send a delivery"}} · {{.Page.Company}}</title>
<style>
:root{--ink:#16202c;--soft:#5b6876;--line:#d9dfe6;--back:#f5f7f9;--card:#fff;--go:#0b6b4f;--bad:#a3221b}
@media(prefers-color-scheme:dark){:root{--ink:#eef2f6;--soft:#a5b1bd;--line:#35414d;--back:#12181f;--card:#1b232c;--go:#3fbf95;--bad:#ff9a92}button{color:#06251b!important}}
*{box-sizing:border-box}body{margin:0;background:var(--back);color:var(--ink);font:16px/1.5 system-ui,sans-serif}
main{max-width:680px;margin:0 auto;padding:24px 16px 64px}h1{font-size:1.5rem;margin:0}h2{font-size:1.1rem;margin:32px 0 8px}p{margin:4px 0}
.soft{color:var(--soft)}form,.job{background:var(--card);border:1px solid var(--line);border-radius:12px;padding:16px;margin-top:16px}
label{display:block;margin-top:14px;font-weight:600}label:first-of-type{margin-top:0}small{display:block;font-weight:400;color:var(--soft)}
input,textarea{width:100%;margin-top:4px;padding:10px 12px;font:inherit;color:inherit;background:var(--back);border:1px solid var(--line);border-radius:8px}
input:focus-visible,textarea:focus-visible,button:focus-visible{outline:2px solid var(--go);outline-offset:2px}
button{margin-top:20px;width:100%;padding:12px;font:inherit;font-weight:700;color:#fff;background:var(--go);border:0;border-radius:8px;cursor:pointer}
.note{margin-top:16px;padding:12px 16px;border-radius:8px;border:1px solid var(--go)}.bad{border-color:var(--bad);color:var(--bad)}
.job{margin-top:8px;padding:12px 16px}.top{display:flex;justify-content:space-between;gap:12px;font-weight:600}
</style></head><body><main>
<h1>{{t "Send a delivery"}}</h1>
<p class="soft">{{.Page.Company}}{{with .Page.CompanyPhone}} · <a href="tel:{{.}}" dir="ltr" style="color:inherit">{{.}}</a>{{end}}</p>
<p class="soft">{{t "From"}}: <bdi>{{.Page.Name}}{{with .Page.Address}}, {{.}}{{end}}</bdi></p>
{{if .Problem}}<p class="note bad" role="alert">{{.Problem}}</p>{{else if .Sent}}<p class="note" role="status">{{t "Sent. The delivery company answers it below."}}</p>{{end}}
<form method="post">
<label>{{t "Goes to"}}<small>{{t "The name of whoever receives it"}}</small><input name="receiver" required maxlength="200" value="{{.Form.receiver}}"></label>
<label>{{t "Phone"}}<input name="phone" type="tel" maxlength="40" value="{{.Form.phone}}"></label>
<label>{{t "Address"}}<input name="address" required maxlength="300" value="{{.Form.address}}"></label>
<label>{{t "Area"}}<small>{{t "Such as the town, when the address doesn't say it"}}</small><input name="area" maxlength="100" value="{{.Form.area}}"></label>
{{if .KM}}<label>{{t "Latitude and longitude"}}<small>{{t "The price goes by distance. Such as 6.9271, 79.8612: in Google Maps, hold a finger on the place and copy the numbers. Without it the delivery company sets the price."}}</small><input name="place" maxlength="600" value="{{.Form.place}}"></label>{{end}}
<label>{{t "What we carry"}}<small>{{t "One thing on each line"}}</small><textarea name="items" rows="3" maxlength="2000">{{.Form.items}}</textarea></label>
<label>{{t "Money to collect"}} ({{.Page.Currency}})<small>{{t "What the driver takes from whoever receives it"}}</small><input name="collect" inputmode="decimal" maxlength="20" value="{{.Form.collect}}"></label>
<label>{{t "Note for the driver"}}<textarea name="note" rows="2" maxlength="300">{{.Form.note}}</textarea></label>
<button>{{t "Send"}}</button></form>
{{if .Jobs}}<h2>{{t "Your latest deliveries"}}</h2>{{range .Jobs}}<div class="job"><div class="top"><span>{{.Number}} · <bdi>{{.To}}</bdi></span><span>{{.State}}</span></div>
<p class="soft"><bdi>{{.Address}}</bdi></p>{{with .Reason}}<p dir="auto">{{.}}</p>{{end}}
<p class="soft"><span dir="ltr">{{.Date}}</span> · {{if .Charge}}{{t "Delivery charge"}} <bdi>{{.Charge}}</bdi>{{else}}{{t "The delivery company sets the charge"}}{{end}}{{with .Collect}} · {{t "Money to collect"}} <bdi>{{.}}</bdi>{{end}}</p></div>{{end}}{{end}}
</main></body></html>`))
