package companypanel

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/hmmdlthf/golaravel/pkg/payment"

	"github.com/hmmdlthf/gofilament-delivery/companies"
	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// ShopOptions of the screens in a shop's admin.
type ShopOptions struct {
	// Shop is the signed-in user's shop, or an error when they may not see
	// its delivery companies.
	Shop func(ctx *filament.Context) (companies.Shop, error)
	// MayManage is that they may also invite, change prices and settle.
	MayManage func(ctx *filament.Context) bool
	// Settle takes the place of the action that records a statement as
	// paid, for a shop that also posts the money in its books. It must call
	// Manager.Settle.
	Settle *tables.TableAction[*StatementRow]

	// SignUpURL is where a company makes its account, told to shops that
	// invite one.
	SignUpURL string

	NavigationGroup string
}

// ShopScreens are Delivery companies and their Statements.
func ShopScreens(m *companies.Manager, o ShopOptions) (*filament.BaseResource[*LinkRow], *filament.BaseResource[*StatementRow]) {
	see := func(ctx *filament.Context) bool { _, err := o.Shop(ctx); return err == nil }
	may := func(ctx *filament.Context) bool { return see(ctx) && (o.MayManage == nil || o.MayManage(ctx)) }
	shop := func(fc *filament.Context) (companies.Shop, error) {
		if fc == nil || !may(fc) {
			return companies.Shop{}, delivery.Error("You are not allowed to change delivery companies.")
		}
		return o.Shop(fc)
	}
	allowed := func(ctx context.Context, _ *LinkRow) bool {
		fc := filament.FromContext(ctx)
		return fc != nil && may(fc)
	}

	prices := func() []forms.Component {
		help := "Areas are matched by name. An area that isn't listed uses the price for everywhere else."
		return []forms.Component{
			forms.TextInput("default_price").Label("Price per delivery, everywhere else").
				HelperText("Leave empty if the company only delivers to the areas below"),
			forms.KeyValue("areas").Label("Prices of areas. " + help).KeyLabel("Area").ValueLabel("Price"),
		}
	}
	res := listOnly(filament.NewResource[*LinkRow]("delivery-companies").ModelName("Delivery company").PluralModelName("Delivery companies").
		NavigationGroup(o.NavigationGroup).NavigationIcon("heroicon-building-office")).CanViewAny(see).CanCreate(may)
	res.Table(func(t *tables.Table[*LinkRow]) *tables.Table[*LinkRow] {
		return t.Columns(linkColumns("Company", "They owe you")...).Actions(
			tables.Action[*LinkRow]("statement").Label("Make a statement").Icon("heroicon-document-text").
				Visible(func(r *LinkRow) bool { return r.link.Owed != 0 || r.link.Charges != 0 }).VisibleUsing(allowed).Authorize(allowed).
				RequiresConfirmation().ModalDescription("Puts every delivery that isn't on a statement yet on a new one: the money collected, less the company's charges.").
				Handle(func(ctx context.Context, r *LinkRow, _ map[string]any) error {
					s, err := shop(filament.FromContext(ctx))
					if err != nil {
						return err
					}
					_, err = m.MakeStatement(ctx, s.ID, r.link.ID)
					return err
				}).SuccessMessage("Statement made"),
			tables.Action[*LinkRow]("prices").Label("Change prices").Icon("heroicon-currency-dollar").
				Visible(func(r *LinkRow) bool { return r.link.Status != companies.Ended && r.link.Courier == "" }).VisibleUsing(allowed).Authorize(allowed).
				ModalDescription("The company has to accept the new prices. Until then the old ones apply.").
				Form(func(f *forms.Form) *forms.Form { return f.Schema(prices()...) }).
				Handle(func(ctx context.Context, r *LinkRow, data map[string]any) error {
					s, err := shop(filament.FromContext(ctx))
					if err != nil {
						return err
					}
					p, err := readPrices(data, s.Currency)
					if err != nil {
						return err
					}
					return field("default_price", m.Propose(ctx, s.ID, r.link.ID, p))
				}).SuccessMessage("Sent to the company"),
			tables.Action[*LinkRow]("end").Label("Stop working together").Icon("heroicon-x-circle").Color("danger").
				Visible(func(r *LinkRow) bool { return r.link.Status != companies.Ended && r.link.Courier == "" }).VisibleUsing(allowed).Authorize(allowed).
				RequiresConfirmation().
				Handle(func(ctx context.Context, r *LinkRow, _ map[string]any) error {
					s, err := shop(filament.FromContext(ctx))
					if err != nil {
						return err
					}
					return m.End(ctx, r.link.ID, 0, s.ID)
				}).SuccessMessage("Ended"),
		)
	})
	help := "The one they signed up with. They see your invitation when they sign in."
	if o.SignUpURL != "" {
		help += " A company without an account makes one at " + o.SignUpURL
	}
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Invite a delivery company").Schema(append([]forms.Component{
			forms.TextInput("email").Label("The company's email address").Email().Required().
				HelperText(help)}, prices()...)...))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		s, err := shop(ctx)
		if err != nil {
			return err
		}
		p, err := readPrices(data, s.Currency)
		if err != nil {
			return err
		}
		_, err = m.Invite(ctx.GoContext(), s, text(data["email"]), p)
		return field("email", err)
	})
	rows(res, func(r *LinkRow) string { return r.ID }, func(r *LinkRow) string { return r.Name }, func(ctx *filament.Context) ([]*LinkRow, error) {
		s, err := o.Shop(ctx)
		if err != nil {
			return nil, err
		}
		list, err := m.ShopLinks(ctx.GoContext(), s.ID)
		out := make([]*LinkRow, len(list))
		for i, l := range list {
			out[i] = linkRow(l, l.CompanyName)
		}
		return out, err
	})

	settle := o.Settle
	if settle == nil {
		settle = tables.Action[*StatementRow]("settle").Label("Record as paid").Icon("heroicon-check-circle").Color("success").
			Form(func(f *forms.Form) *forms.Form {
				return f.Schema(forms.TextInput("reference").Label("Reference").HelperText("For example the bank transfer's number"))
			}).
			Handle(func(ctx context.Context, r *StatementRow, data map[string]any) error {
				s, err := shop(filament.FromContext(ctx))
				if err != nil {
					return err
				}
				return m.Settle(ctx, s.ID, r.Statement.ID, text(data["reference"]))
			}).SuccessMessage("Paid")
	}
	settle.Visible(func(r *StatementRow) bool { return r.Statement.SettledAt == nil }).
		VisibleUsing(func(ctx context.Context, _ *StatementRow) bool { return allowed(ctx, nil) }).
		Authorize(func(ctx context.Context, _ *StatementRow) bool { return allowed(ctx, nil) })
	st := statements(m, "delivery-company-statements", o.Shop, settle).NavigationGroup(o.NavigationGroup)
	return res, st
}

// readPrices reads the price fields of a form.
func readPrices(data map[string]any, currency string) (companies.Prices, error) {
	out := companies.Prices{}
	bad := func(f, msg string) error { return &forms.ValidationError{Errors: map[string]string{f: msg}} }
	price := func(f, v string) (int64, error) {
		// amounts are kept in hundredths whatever the currency
		n, err := payment.ParseDecimal(strings.ReplaceAll(v, ",", ""), "LKR")
		if err != nil || n < 0 {
			return 0, bad(f, "“"+v+"” isn't a price.")
		}
		return n, nil
	}
	if v := text(data["default_price"]); v != "" {
		n, err := price("default_price", v)
		if err != nil {
			return nil, err
		}
		out[""] = n
	}
	areas := map[string]any{}
	switch v := data["areas"].(type) {
	case map[string]any:
		areas = v
	case string:
		if v != "" {
			if err := json.Unmarshal([]byte(v), &areas); err != nil {
				return nil, bad("areas", "These prices could not be read.")
			}
		}
	}
	for a, v := range areas {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if len(out) > 500 {
			return nil, bad("areas", "That is too many areas.")
		}
		n, err := price("areas", text(v))
		if err != nil {
			return nil, err
		}
		out[a] = n
	}
	if len(out) == 0 {
		return nil, bad("default_price", "Enter at least one price.")
	}
	return out, nil
}

// StatementRow is a statement, seen from either side.
type StatementRow struct {
	ID        string `json:"id"`
	Number    string `json:"number"`
	Name      string `json:"name"`
	Date      string `json:"date"`
	Jobs      int64  `json:"jobs"`
	Collected string `json:"collected"`
	Charges   string `json:"charges"`
	Due       string `json:"due"`
	State     string `json:"state"`
	Reference string `json:"reference,omitempty"`

	Statement companies.Statement `json:"-"`
	Currency  string              `json:"-"`
}

// statements lists a shop's statements, or a company's when shop is nil.
func statements(m *companies.Manager, slug string, shop func(*filament.Context) (companies.Shop, error), settle *tables.TableAction[*StatementRow]) *filament.BaseResource[*StatementRow] {
	who, due := "Company", "They pay you"
	see := isManager
	if shop == nil {
		who, due = "Shop", "You pay them"
	} else {
		see = func(ctx *filament.Context) bool { _, err := shop(ctx); return err == nil }
	}
	res := listOnly(filament.NewResource[*StatementRow](slug).ModelName("Statement").PluralModelName("Delivery statements").
		NavigationIcon("heroicon-document-text").NavigationSort(5)).CanCreate(never).CanViewAny(see)
	res.Table(func(t *tables.Table[*StatementRow]) *tables.Table[*StatementRow] {
		t = t.Columns(
			tables.TextColumn[*StatementRow]("number").Label("Statement").Weight("bold"),
			tables.TextColumn[*StatementRow]("name").Label(who),
			tables.TextColumn[*StatementRow]("date").Label("Date"),
			tables.TextColumn[*StatementRow]("jobs").Label("Deliveries"),
			tables.TextColumn[*StatementRow]("collected").Label("Collected"),
			tables.TextColumn[*StatementRow]("charges").Label("Charges"),
			tables.TextColumn[*StatementRow]("due").Label(due),
			tables.BadgeColumn[*StatementRow]("state").Label("State").Colors(map[string]string{"Paid": "success", "Not paid": "warning"}),
			tables.TextColumn[*StatementRow]("reference").Label("Reference"),
		)
		if settle != nil {
			t = t.Actions(settle)
		}
		return t
	})
	rows(res, func(r *StatementRow) string { return r.ID }, func(r *StatementRow) string { return r.Number + " " + r.Name + " " + r.Reference },
		func(ctx *filament.Context) ([]*StatementRow, error) {
			var company int64
			var shopID string
			if shop != nil {
				s, err := shop(ctx)
				if err != nil {
					return nil, err
				}
				shopID = s.ID
			} else {
				b, err := manager(ctx)
				if err != nil {
					return nil, err
				}
				company = b.CompanyID
			}
			list, err := m.StatementsOf(ctx.GoContext(), company, shopID)
			if err != nil {
				return nil, err
			}
			out := make([]*StatementRow, len(list))
			for i, s := range list {
				cur := s.Link.Shop.Currency
				r := &StatementRow{ID: strconv.FormatInt(s.ID, 10), Number: "DS-" + strconv.FormatInt(s.ID, 10), Name: s.Link.CompanyName,
					Date: s.CreatedAt.Format("2006-01-02"), Jobs: s.Jobs, Collected: payment.FormatMoney(s.Collected, cur), Charges: payment.FormatMoney(s.Charges, cur),
					Due: payment.FormatMoney(s.Due(), cur), State: "Not paid", Reference: s.Reference, Statement: s, Currency: cur}
				if shop == nil {
					r.Name = s.Link.Shop.Name
				}
				if s.SettledAt != nil {
					r.State = "Paid"
				}
				out[i] = r
			}
			return out, nil
		})
	return res
}

// CompanyRow is a company, for the platform.
type CompanyRow struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Phone string `json:"phone"`
	State string `json:"state"`
	// Nearby is that it takes orders from shops nearby.
	Nearby string `json:"nearby"`
	Since  string `json:"since"`
	c      companies.Company
}

// PlatformScreen lists the companies, to approve and suspend them. may is
// who can.
func PlatformScreen(m *companies.Manager, group string, may func(ctx *filament.Context) bool) *filament.BaseResource[*CompanyRow] {
	res := listOnly(filament.NewResource[*CompanyRow]("delivery-companies").ModelName("Delivery company").PluralModelName("Delivery companies").
		NavigationGroup(group).NavigationIcon("heroicon-truck")).CanCreate(never).CanViewAny(may)
	set := func(status string) func(context.Context, *CompanyRow, map[string]any) error {
		return func(ctx context.Context, r *CompanyRow, _ map[string]any) error {
			if fc := filament.FromContext(ctx); fc == nil || !may(fc) {
				return errors.New("You are not allowed to do this.")
			}
			return m.SetStatus(ctx, r.c.ID, status)
		}
	}
	states := map[string]string{companies.Pending: "Waiting", companies.Active: "Active", companies.Suspended: "Suspended"}
	res.Table(func(t *tables.Table[*CompanyRow]) *tables.Table[*CompanyRow] {
		return t.Columns(
			tables.TextColumn[*CompanyRow]("name").Label("Company").Weight("bold"),
			tables.TextColumn[*CompanyRow]("email").Label("Email"),
			tables.TextColumn[*CompanyRow]("phone").Label("Phone"),
			tables.BadgeColumn[*CompanyRow]("state").Label("State").Colors(map[string]string{"Waiting": "warning", "Active": "success", "Suspended": "danger"}),
			tables.TextColumn[*CompanyRow]("nearby").Label("Orders nearby"),
			tables.TextColumn[*CompanyRow]("since").Label("Since"),
		).Actions(
			tables.Action[*CompanyRow]("approve").Label("Approve").Icon("heroicon-check").Color("success").
				Visible(func(r *CompanyRow) bool { return r.c.Status != companies.Active }).Handle(set(companies.Active)).SuccessMessage("Approved"),
			tables.Action[*CompanyRow]("suspend").Label("Suspend").Icon("heroicon-x-circle").Color("danger").
				Visible(func(r *CompanyRow) bool { return r.c.Status == companies.Active }).RequiresConfirmation().
				ModalDescription("Its people are signed out and shops can't send it orders. Orders already on the road can only be finished by the shop.").
				Handle(set(companies.Suspended)).SuccessMessage("Suspended"),
		)
	})
	rows(res, func(r *CompanyRow) string { return r.ID }, func(r *CompanyRow) string { return r.Name + " " + r.Email + " " + r.Phone },
		func(ctx *filament.Context) ([]*CompanyRow, error) {
			if !may(ctx) {
				return nil, errors.New("not allowed")
			}
			list, err := m.Companies(ctx.GoContext())
			slices.SortStableFunc(list, func(a, b companies.Company) int { // waiting ones first
				return strings.Compare(b2s(a.Status != companies.Pending), b2s(b.Status != companies.Pending))
			})
			out := make([]*CompanyRow, len(list))
			for i, c := range list {
				out[i] = &CompanyRow{ID: strconv.FormatInt(c.ID, 10), Name: c.Name, Email: c.Email, Phone: c.Phone, State: states[c.Status],
					Nearby: map[bool]string{true: "Yes", false: "No"}[c.Network],
					Since:  c.CreatedAt.Format("2006-01-02"), c: c}
			}
			return out, err
		})
	return res
}

func b2s(b bool) string { return strconv.FormatBool(b) }
