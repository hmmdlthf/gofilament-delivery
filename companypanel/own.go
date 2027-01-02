package companypanel

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/hmmdlthf/golaravel/pkg/payment"

	"github.com/hmmdlthf/gofilament-delivery/companies"
	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// plain is an amount as it is typed in a field.
func plain(v int64) string { return fmt.Sprintf("%d.%02d", v/100, v%100) }

// amount reads a typed amount into the hundredths the money is kept in.
// Empty is nil.
func amount(name string, v any) (*int64, error) {
	s := strings.ReplaceAll(text(v), ",", "")
	if s == "" {
		return nil, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || f < 0 || f > 1e10 {
		return nil, field(name, delivery.Error("This amount isn't right."))
	}
	n := int64(math.Round(f * 100))
	return &n, nil
}

func decimal(name string, v any) (float64, error) {
	s := strings.ReplaceAll(text(v), ",", "")
	if s == "" {
		return 0, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, field(name, delivery.Error("This number isn't right."))
	}
	return f, nil
}

// place reads a pasted point; empty is none.
func place(v any) (lat, lng float64, err error) {
	if s := text(v); s != "" {
		if lat, lng, err = companies.ParsePoint(s); err != nil {
			return 0, 0, field("place", err)
		}
	}
	return lat, lng, nil
}

// managed runs fn for the company of the signed-in manager.
func managed[T any](fn func(ctx context.Context, companyID int64, r T, data map[string]any) error) func(context.Context, T, map[string]any) error {
	return func(ctx context.Context, r T, data map[string]any) error {
		b, err := manager(filament.FromContext(ctx))
		if err != nil {
			return err
		}
		return fn(ctx, b.CompanyID, r, data)
	}
}

func forManagers[T any](ctx context.Context, _ T) bool {
	fc := filament.FromContext(ctx)
	return fc != nil && isManager(fc)
}

// busyAction sets the hours in which a company charges more.
func busyAction[T any](m *companies.Manager) *tables.TableAction[T] {
	now := func(read func(b companies.Busy) any) func(ctx context.Context) any {
		return func(ctx context.Context) any {
			b, err := manager(filament.FromContext(ctx))
			if err != nil {
				return nil
			}
			v, err := m.Busy(ctx, b.CompanyID)
			if err != nil {
				return nil
			}
			return read(v)
		}
	}
	return tables.Action[T]("busy").Label("Busy hours").Icon("heroicon-clock").VisibleUsing(forManagers[T]).Authorize(forManagers[T]).
		ModalDescription("In these hours your price goes up by this percentage, for orders nearby and for your own customers. Shops you agreed prices with keep those.").
		Form(func(f *forms.Form) *forms.Form {
			return f.Schema(
				forms.TextInput("hours").Label("Busy hours").HelperText("Such as 12:00-14:00, 18:00-21:30. Leave empty for none").
					DefaultUsing(now(func(b companies.Busy) any { return b.Hours })),
				forms.TextInput("percent").Label("Percentage added to the price").Numeric().
					DefaultUsing(now(func(b companies.Busy) any { return strconv.FormatFloat(b.Percent, 'f', -1, 64) })),
			)
		}).
		Handle(managed(func(ctx context.Context, company int64, _ T, data map[string]any) error {
			p, err := decimal("percent", data["percent"])
			if err != nil {
				return err
			}
			return field("hours", m.SetBusy(ctx, company, companies.Busy{Hours: text(data["hours"]), Percent: p}))
		})).SuccessMessage("Saved")
}

// CustomerRow is a customer of a company's own. The fields of its form are
// as they are typed.
type CustomerRow struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Phone        string            `json:"phone"`
	Address      string            `json:"address"`
	Place        string            `json:"place"`
	Currency     string            `json:"currency"`
	DefaultPrice string            `json:"default_price"`
	Areas        map[string]string `json:"areas"`
	KMPrice      string            `json:"km_price"`
	FreeKM       string            `json:"free_km"`
	Proof        string            `json:"proof"`

	Prices  string `json:"prices"`
	PerKM   string `json:"per_km"`
	Owed    string `json:"owed"`
	Charges string `json:"charges"`
	Due     string `json:"due"`
	Page    string `json:"page"`
	c       companies.Customer
}

func customerRow(c companies.Customer, site string) *CustomerRow {
	r := &CustomerRow{ID: strconv.FormatInt(c.ID, 10), Name: c.Name, Phone: c.Phone, Address: c.Address, Currency: c.Currency, Areas: map[string]string{},
		Proof: string(c.Proof), Prices: priceList(c.Prices, c.Currency), Owed: payment.FormatMoney(c.Owed, c.Currency),
		Charges: payment.FormatMoney(c.Charges, c.Currency), Due: payment.FormatMoney(c.Owed-c.Charges, c.Currency), c: c}
	if c.Latitude != 0 || c.Longitude != 0 {
		r.Place = fmt.Sprintf("%.5f, %.5f", c.Latitude, c.Longitude)
	}
	for a, v := range c.Prices {
		if a == "" {
			r.DefaultPrice = plain(v)
		} else {
			r.Areas[a] = plain(v)
		}
	}
	if c.KMPrice > 0 {
		r.KMPrice, r.PerKM = plain(c.KMPrice), payment.FormatMoney(c.KMPrice, c.Currency)
	}
	if c.FreeKM > 0 {
		r.FreeKM = strconv.FormatFloat(c.FreeKM, 'f', -1, 64)
	}
	if c.Key != "" && site != "" {
		r.Page = strings.TrimSuffix(site, "/") + SendPath + "/" + c.Key
	}
	return r
}

// readCustomer reads the form of a customer.
func readCustomer(data map[string]any) (companies.Customer, error) {
	c := companies.Customer{Name: text(data["name"]), Phone: text(data["phone"]), Address: text(data["address"]), Currency: text(data["currency"])}
	var err error
	if c.Prices, err = readPrices(data, ""); err != nil {
		return c, err
	}
	if c.Latitude, c.Longitude, err = place(data["place"]); err != nil {
		return c, err
	}
	km, err := amount("km_price", data["km_price"])
	if err != nil {
		return c, err
	}
	if km != nil {
		c.KMPrice = *km
	}
	if c.FreeKM, err = decimal("free_km", data["free_km"]); err != nil {
		return c, err
	}
	switch p := delivery.ProofKind(text(data["proof"])); p {
	case delivery.PhotoProof, delivery.SignatureProof:
		c.Proof = p
	}
	return c, nil
}

// customers are those a company found itself, who don't use the app the
// shops are in.
func customers(m *companies.Manager, currencies []string, site string) *filament.BaseResource[*CustomerRow] {
	res := listOnly(filament.NewResource[*CustomerRow]("delivery-customers").ModelName("Customer").PluralModelName("Own customers").
		NavigationIcon("heroicon-identification").NavigationSort(6)).CanViewAny(isManager).CanCreate(isManager).
		CanEdit(func(ctx *filament.Context, _ *CustomerRow) bool { return isManager(ctx) })
	res.Table(func(t *tables.Table[*CustomerRow]) *tables.Table[*CustomerRow] {
		cols := []tables.ColumnRenderer[*CustomerRow]{
			tables.TextColumn[*CustomerRow]("name").Label("Customer").Weight("bold"),
			tables.TextColumn[*CustomerRow]("phone").Label("Phone"),
			tables.TextColumn[*CustomerRow]("prices").Label("Price per delivery"),
			tables.TextColumn[*CustomerRow]("per_km").Label("Per kilometre"),
			tables.TextColumn[*CustomerRow]("owed").Label("Collected"),
			tables.TextColumn[*CustomerRow]("charges").Label("Charges"),
			tables.TextColumn[*CustomerRow]("due").Label("You owe them"),
		}
		acts := []*tables.TableAction[*CustomerRow]{
			tables.EditAction[*CustomerRow](),
			tables.Action[*CustomerRow]("statement").Label("Make a statement").Icon("heroicon-document-text").
				Visible(func(r *CustomerRow) bool { return r.c.Owed != 0 || r.c.Charges != 0 }).RequiresConfirmation().
				ModalDescription("Puts every delivery that isn't on a statement yet on a new one: the money collected, less your charges.").
				Handle(managed(func(ctx context.Context, company int64, r *CustomerRow, _ map[string]any) error {
					_, err := m.StateCustomer(ctx, company, r.c.ID)
					return err
				})).SuccessMessage("Statement made"),
		}
		if site != "" {
			cols = append(cols, tables.TextColumn[*CustomerRow]("page").Label("Their page").Copyable())
			page := func(on bool) func(context.Context, *CustomerRow, map[string]any) error {
				return managed(func(ctx context.Context, company int64, r *CustomerRow, _ map[string]any) error {
					_, err := m.SetPage(ctx, company, r.c.ID, on)
					return err
				})
			}
			has := func(r *CustomerRow) bool { return r.c.Key != "" }
			acts = append(acts,
				tables.Action[*CustomerRow]("open").Label("Open their page").Icon("heroicon-arrow-top-right-on-square").Visible(has).URL(func(r *CustomerRow) string { return r.Page }),
				tables.Action[*CustomerRow]("page").Label("Give them a page").Icon("heroicon-link").
					Visible(func(r *CustomerRow) bool { return !has(r) }).RequiresConfirmation().
					ModalDescription("The customer sends you deliveries from this page and sees how they are going, without signing in. Anyone with its address can use it, so send it only to them.").
					Handle(page(true)).SuccessMessage("The address is in the list. Copy it and send it to the customer."),
				tables.Action[*CustomerRow]("new-page").Label("New page address").Icon("heroicon-arrow-path").Visible(has).RequiresConfirmation().
					ModalDescription("The address they have now stops working.").Handle(page(true)).SuccessMessage("The address is in the list. Copy it and send it to the customer."),
				tables.Action[*CustomerRow]("no-page").Label("Take their page away").Icon("heroicon-x-circle").Color("danger").Visible(has).RequiresConfirmation().
					ModalDescription("The address they have now stops working.").Handle(page(false)).SuccessMessage("Removed"))
		}
		acts = append(acts, tables.Action[*CustomerRow]("end").Label("Remove").Icon("heroicon-trash").Color("danger").RequiresConfirmation().
			ModalDescription("They are not listed any more. Their deliveries and statements stay.").
			Handle(managed(func(ctx context.Context, company int64, r *CustomerRow, _ map[string]any) error {
				return m.EndCustomer(ctx, company, r.c.ID)
			})).SuccessMessage("Removed"))
		return t.Columns(cols...).Actions(acts...).HeaderActions(busyAction[*CustomerRow](m))
	})
	res.Form(func(f *forms.Form) *forms.Form {
		var currency forms.Component = forms.TextInput("currency").Label("Currency").Required().HelperText("Such as LKR or SAR")
		if len(currencies) > 0 {
			of := map[string]string{}
			for _, c := range currencies {
				of[c] = c
			}
			s := forms.Select("currency").Label("Currency").Required().Options(of)
			if len(currencies) == 1 {
				s.Default(currencies[0])
			}
			currency = s
		}
		proof := forms.Select("proof").Label("Proof of delivery").Options(map[string]string{string(delivery.PhotoProof): "Photo", string(delivery.SignatureProof): "Signature"})
		proof.HelperText("What the driver must record. Leave empty for none")
		return f.Schema(
			forms.Section("Customer").Columns(2).Schema(
				forms.TextInput("name").Label("Name").Required(),
				forms.TextInput("phone").Label("Phone"),
				forms.TextInput("address").Label("Address where you collect"),
				forms.TextInput("place").Label("Latitude and longitude").
					HelperText("To work out distances. Such as 6.9271, 79.8612: in Google Maps, hold a finger on the place (or right-click it) and copy the numbers."),
			),
			forms.Section("Prices").Columns(2).Schema(
				currency,
				forms.TextInput("default_price").Label("Price per delivery, everywhere else").HelperText("Leave empty if you only deliver to the areas below"),
				forms.TextInput("km_price").Label("Added for each kilometre").HelperText("Leave empty if the distance doesn't count"),
				forms.TextInput("free_km").Label("Kilometres included in the price").HelperText("Only kilometres after these are added"),
				forms.KeyValue("areas").Label("Prices of areas. An area counts when its name is in the customer's address.").KeyLabel("Area").ValueLabel("Price"),
				proof,
			),
		)
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		b, err := manager(ctx)
		if err != nil {
			return err
		}
		c, err := readCustomer(data)
		if err != nil {
			return err
		}
		_, err = m.AddCustomer(ctx.GoContext(), b.CompanyID, c)
		return field("name", err)
	})
	all := func(ctx *filament.Context) ([]*CustomerRow, error) {
		b, err := manager(ctx)
		if err != nil {
			return nil, err
		}
		list, err := m.Customers(ctx.GoContext(), b.CompanyID)
		out := make([]*CustomerRow, len(list))
		for i, c := range list {
			out[i] = customerRow(c, site)
		}
		return out, err
	}
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		b, err := manager(ctx)
		if err != nil {
			return err
		}
		c, err := readCustomer(data)
		if err != nil {
			return err
		}
		if c.ID, err = strconv.ParseInt(id, 10, 64); err != nil {
			return delivery.ErrNotFound
		}
		return field("name", m.SetCustomer(ctx.GoContext(), b.CompanyID, c))
	})
	rows(res, func(r *CustomerRow) string { return r.ID }, func(r *CustomerRow) string { return r.Name + " " + r.Phone + " " + r.Address }, all)
	return res
}

// OwnJobRow is a delivery for a customer of the company's own.
type OwnJobRow struct {
	ID       string `json:"id"`
	Number   string `json:"number"`
	Date     string `json:"date"`
	Customer string `json:"customer"`
	Receiver string `json:"receiver"`
	Address  string `json:"address"`
	State    string `json:"state"`
	Driver   string `json:"driver"`
	Distance string `json:"distance"`
	Collect  string `json:"collect"`
	Charge   string `json:"charge"`
	r        companies.Record
}

var jobStates = map[delivery.Status]string{delivery.Offered: "Waiting for your answer", delivery.Ready: "Ready", delivery.Assigned: "Has a driver",
	delivery.Out: "On the way", delivery.Delivered: "Delivered", delivery.Failed: "Came back", companies.Declined: "Declined", companies.Cancelled: "Cancelled"}

func (r *OwnJobRow) id() int64 { n, _ := strconv.ParseInt(r.ID, 10, 64); return n }

// ownJobs is where a company types in deliveries. Giving them to drivers is
// on the dispatch board.
func ownJobs(m *companies.Manager) *filament.BaseResource[*OwnJobRow] {
	res := listOnly(filament.NewResource[*OwnJobRow]("delivery-own-jobs").ModelName("Delivery").PluralModelName("Own deliveries").
		NavigationIcon("heroicon-clipboard-document-list").NavigationSort(7)).CanViewAny(isManager).CanCreate(isManager)
	row := func(r companies.Record) *OwnJobRow {
		out := &OwnJobRow{ID: r.ID, Number: r.Number, Date: r.CreatedAt.In(m.Zone(r.Currency)).Format("2006-01-02 15:04"), Customer: r.Shop, Receiver: r.Customer, Address: r.Address,
			State: jobStates[r.Status], Collect: payment.FormatMoney(r.Collect, r.Currency), Charge: payment.FormatMoney(r.Fee, r.Currency), r: r}
		if r.Carrier != nil {
			out.Driver = r.Carrier.Name
		}
		if r.KM != nil {
			out.Distance = strconv.FormatFloat(*r.KM, 'f', -1, 64) + " km"
		}
		return out
	}
	res.Table(func(t *tables.Table[*OwnJobRow]) *tables.Table[*OwnJobRow] {
		return t.Columns(
			tables.TextColumn[*OwnJobRow]("number").Label("Number").Weight("bold"),
			tables.TextColumn[*OwnJobRow]("date").Label("Date"),
			tables.TextColumn[*OwnJobRow]("customer").Label("Customer"),
			tables.TextColumn[*OwnJobRow]("receiver").Label("Goes to"),
			tables.TextColumn[*OwnJobRow]("address").Label("Address"),
			tables.BadgeColumn[*OwnJobRow]("state").Label("State").Colors(map[string]string{"Waiting for your answer": "warning", "Ready": "info", "Has a driver": "info",
				"On the way": "info", "Delivered": "success", "Came back": "danger", "Declined": "gray", "Cancelled": "gray"}),
			tables.TextColumn[*OwnJobRow]("driver").Label("Driver"),
			tables.TextColumn[*OwnJobRow]("distance").Label("Distance"),
			tables.TextColumn[*OwnJobRow]("collect").Label("To collect"),
			tables.TextColumn[*OwnJobRow]("charge").Label("Charge"),
		).Actions(
			tables.Action[*OwnJobRow]("charge").Label("Change the charge").Icon("heroicon-currency-dollar").
				Visible(func(r *OwnJobRow) bool { return r.r.Status != companies.Declined && r.r.Status != companies.Cancelled }).
				ModalDescription("What the customer pays you for this delivery.").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.TextInput("charge").Label("Charge").Required())
				}).
				Handle(managed(func(ctx context.Context, company int64, r *OwnJobRow, data map[string]any) error {
					v, err := amount("charge", data["charge"])
					if err != nil {
						return err
					}
					if v == nil {
						return field("charge", delivery.Error("This amount isn't right."))
					}
					return field("charge", m.SetCharge(ctx, company, r.id(), *v))
				})).SuccessMessage("Saved"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		who := forms.Select("customer").Label("Customer").Required().OptionsUsing(func(ctx context.Context) []forms.Option {
			b, err := manager(filament.FromContext(ctx))
			if err != nil {
				return nil
			}
			list, _ := m.Customers(ctx, b.CompanyID)
			out := make([]forms.Option, len(list))
			for i, c := range list {
				out[i] = forms.Option{Value: strconv.FormatInt(c.ID, 10), Label: c.Name}
			}
			return out
		})
		who.HelperText("Who asked you to deliver. Add them under Own customers first")
		return f.Schema(
			forms.Section("Where it goes").Columns(2).Schema(
				who,
				forms.TextInput("receiver").Label("Goes to").Required().HelperText("The name of whoever receives it"),
				forms.TextInput("phone").Label("Phone"),
				forms.TextInput("address").Label("Address").Required(),
				forms.TextInput("area").Label("Area").HelperText("Such as the town, when the address doesn't say it"),
				forms.TextInput("place").Label("Latitude and longitude").HelperText("To work out the distance, if you know it"),
			),
			forms.Section("Delivery").Columns(2).Schema(
				forms.Textarea("items").Label("What you carry").HelperText("One thing on each line"),
				forms.Textarea("note").Label("Note for the driver"),
				forms.TextInput("collect").Label("Money to collect").HelperText("What the driver takes from whoever receives it"),
				forms.DateTimePicker("due").Label("Must be there by"),
				forms.TextInput("km").Label("Kilometres").HelperText("By road, if you know it"),
				forms.TextInput("charge").Label("Charge").HelperText("Leave empty to use the customer's prices"),
			),
		)
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		b, err := manager(ctx)
		if err != nil {
			return err
		}
		in, err := readJob(data)
		if err != nil {
			return err
		}
		if in.CustomerID, err = strconv.ParseInt(text(data["customer"]), 10, 64); err != nil {
			return field("customer", delivery.Error("Choose a customer."))
		}
		if in.Charge, err = amount("charge", data["charge"]); err != nil {
			return err
		}
		if in.KM, err = decimal("km", data["km"]); err != nil {
			return err
		}
		if s := text(data["due"]); s != "" {
			zone := time.Local
			if list, err := m.Customers(ctx.GoContext(), b.CompanyID); err == nil {
				for _, c := range list {
					if c.ID == in.CustomerID {
						zone = m.Zone(c.Currency)
					}
				}
			}
			if in.Due = when(data["due"], zone); in.Due == nil {
				return field("due", delivery.Error("This time isn't right."))
			}
		}
		_, err = m.AddJob(ctx.GoContext(), b.CompanyID, in)
		return field("address", err)
	})
	res.RecordID(func(r *OwnJobRow) string { return r.ID })
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*OwnJobRow, int, error) {
		b, err := manager(ctx)
		if err != nil {
			return nil, 0, err
		}
		if perPage <= 0 || perPage > 200 {
			perPage = 200
		}
		list, n, err := m.OwnJobs(ctx.GoContext(), b.CompanyID, search, page, perPage)
		out := make([]*OwnJobRow, len(list))
		for i, r := range list {
			out[i] = row(r)
		}
		return out, n, err
	})
	res.OnFind(func(ctx *filament.Context, id string) (*OwnJobRow, error) {
		b, err := manager(ctx)
		if err != nil {
			return nil, err
		}
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return nil, delivery.ErrNotFound
		}
		r, err := m.OwnJob(ctx.GoContext(), b.CompanyID, n)
		if err != nil {
			return nil, err
		}
		return row(*r), nil
	})
	return res
}

// readJob reads what the company's form and the customer's page both ask.
func readJob(data map[string]any) (companies.NewJob, error) {
	in := companies.NewJob{Receiver: text(data["receiver"]), Phone: text(data["phone"]), Address: text(data["address"]), Area: text(data["area"]),
		Items: strings.Split(text(data["items"]), "\n"), Note: text(data["note"])}
	collect, err := amount("collect", data["collect"])
	if err != nil {
		return in, err
	}
	if collect != nil {
		in.Collect = *collect
	}
	in.Latitude, in.Longitude, err = place(data["place"])
	return in, err
}

// when reads a picked time; one without a zone is in zone.
func when(v any, zone *time.Location) *time.Time {
	if t, ok := v.(time.Time); ok {
		return &t
	}
	for _, l := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(l, text(v), zone); err == nil {
			return &t
		}
	}
	return nil
}

// settleOwn records that a statement with a customer of the company's own
// was paid. A shop does that for its own statements.
func settleOwn(m *companies.Manager) *tables.TableAction[*StatementRow] {
	return tables.Action[*StatementRow]("settle").Label("Record as paid").Icon("heroicon-check-circle").Color("success").
		Visible(func(r *StatementRow) bool { return r.Statement.Link.Own && r.Statement.SettledAt == nil }).
		ModalDescription("Your own customer and you have paid each other what this statement says.").
		Form(func(f *forms.Form) *forms.Form {
			return f.Schema(forms.TextInput("reference").Label("Reference").HelperText("Such as the number of the bank transfer"))
		}).
		Handle(managed(func(ctx context.Context, company int64, r *StatementRow, data map[string]any) error {
			return m.SettleCustomer(ctx, company, r.Statement.ID, text(data["reference"]))
		})).SuccessMessage("Recorded as paid")
}
