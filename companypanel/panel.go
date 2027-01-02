// Package companypanel is the screens of delivery companies (package
// companies) for GoFilament panels: Company is a company's own panel, for
// its managers and drivers; ShopScreens go in the admin of a shop that uses
// companies; PlatformScreens in the panel of whoever runs the platform.
package companypanel

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/gofilament/pkg/widgets"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/payment"
	"github.com/hmmdlthf/golaravel/pkg/router"

	"github.com/hmmdlthf/gofilament-delivery/companies"
	"github.com/hmmdlthf/gofilament-delivery/delivery"
	"github.com/hmmdlthf/gofilament-delivery/deliveryapi"
)

// scope marks the tokens of this panel, so that another panel's token made
// with the same key doesn't work here, nor these there.
const scope = "delivery_company"

// User is a signed-in member of a company.
type User struct {
	filament.PanelUser
	Member *companies.Member
}

func user(b *companies.Member) *User {
	id := strconv.FormatInt(b.ID, 10)
	return &User{filament.PanelUser{ID: id, Login: id, Name: b.Name, Email: b.Login, Role: b.Role}, b}
}

func member(ctx *filament.Context) *companies.Member {
	if ctx == nil {
		return nil
	}
	if u, ok := ctx.User().(*User); ok {
		return u.Member
	}
	return nil
}

// manager is the signed-in member when they run the company.
func manager(ctx *filament.Context) (*companies.Member, error) {
	if b := member(ctx); b != nil && b.Role == companies.RoleManager {
		return b, nil
	}
	return nil, delivery.Error("Only the company's managers can do this.")
}

func isManager(ctx *filament.Context) bool {
	b := member(ctx)
	return b != nil && b.Role == companies.RoleManager
}

// CompanyOptions of a company panel.
type CompanyOptions struct {
	// Key signs the panel's tokens.
	Key string
	// Registration lets companies sign up themselves; they wait for approval.
	Registration bool
	// Currencies a company can set its prices in. None: it types the code.
	Currencies []string
	// SiteURL is where the app is, for the addresses of the pages where a
	// company's own customers send deliveries (SendPages). None: the panel
	// doesn't offer them.
	SiteURL string
}

// Company turns a panel into the delivery companies' own: a manager gets the
// dispatch board, the drivers, the shops and the statements, a driver only
// their deliveries. Call Routes once the panel is registered.
func Company(p *filament.Panel, m *companies.Manager, o CompanyOptions) {
	tokens := func(d time.Duration) *auth.JWTManager { return auth.NewJWTManager(o.Key, d) }
	p.AuthValidator(func(ctx *filament.Context, name, pass string) (auth.Authenticatable, string, error) {
		b, err := m.Login(ctx.GoContext(), name, pass)
		if err != nil {
			return nil, "", err
		}
		t, err := tokens(ctx.TokenDuration()).GenerateToken(strconv.FormatInt(b.ID, 10), map[string]any{"scope": scope, "v": strconv.FormatInt(b.Version, 10)})
		if err != nil {
			return nil, "", err
		}
		return user(b), t, nil
	})
	p.TokenValidator(func(ctx *filament.Context, token string) (auth.Authenticatable, error) {
		claims, err := tokens(time.Hour).VerifyToken(token)
		if err != nil {
			return nil, err
		}
		v, _ := claims.Custom["v"].(string)
		version, verr := strconv.ParseInt(v, 10, 64)
		id, ierr := strconv.ParseInt(claims.Sub, 10, 64)
		if claims.Custom["scope"] != scope || verr != nil || ierr != nil {
			return nil, auth.ErrTokenInvalid
		}
		b, err := m.SignedIn(ctx.GoContext(), id, version)
		if errors.Is(err, delivery.ErrNotFound) {
			return nil, auth.ErrTokenInvalid
		}
		if err != nil {
			return nil, err
		}
		return user(b), nil
	})
	who := func(u auth.Authenticatable) (*companies.Member, error) {
		if v, ok := u.(*User); ok {
			return v.Member, nil
		}
		return nil, auth.ErrTokenInvalid
	}
	acc := filament.Accounts{
		Profile: func(_ *filament.Context, u auth.Authenticatable) (string, string, error) {
			b, err := who(u)
			if err != nil {
				return "", "", err
			}
			return b.Name, b.Login, nil
		},
		UpdateProfile: func(ctx *filament.Context, u auth.Authenticatable, name, login string) error {
			b, err := who(u)
			if err != nil {
				return err
			}
			if login != b.Login {
				return field("email", errors.New("What you sign in with can't be changed here."))
			}
			return field("name", m.SetName(ctx.GoContext(), b.ID, name))
		},
		PasswordHash: func(ctx *filament.Context, u auth.Authenticatable) (string, error) {
			b, err := who(u)
			if err != nil {
				return "", err
			}
			return m.PasswordHash(ctx.GoContext(), b.ID)
		},
		UpdatePassword: func(ctx *filament.Context, u auth.Authenticatable, h string) error {
			b, err := who(u)
			if err != nil {
				return err
			}
			return m.SetPasswordHash(ctx.GoContext(), b.ID, h)
		},
	}
	if o.Registration {
		acc.Register = func(ctx *filament.Context, name, email, h string) (auth.Authenticatable, error) {
			c, err := m.Create(ctx.GoContext(), companies.NewCompany{Name: name, Email: email, PasswordHash: h})
			if err != nil {
				return nil, field("email", err)
			}
			list, err := m.Members(ctx.GoContext(), c.ID)
			if err != nil || len(list) == 0 {
				return nil, errors.Join(err, delivery.ErrNotFound)
			}
			return user(&list[0]), nil
		}
		p.Registration()
	}
	p.Accounts(acc).Login().Profile()

	// a driver may not open anything else, so the panel opens on it; a
	// manager may not open this one and gets the dashboard
	p.StartPage("driver")
	p.Page(filament.FlutterPage("driver", "My deliveries").Icon("truck").
		Visible(func(ctx *filament.Context) bool { b := member(ctx); return b != nil && b.Role == companies.RoleDriver }))
	p.Page(filament.FlutterPage("dispatch", "Dispatch board").Icon("truck").Visible(isManager))
	p.Resources(shops(m), nearby(m, o.Currencies), drivers(m), statements(m, "delivery-statements", nil, settleOwn(m)),
		customers(m, o.Currencies, o.SiteURL), ownJobs(m), driversPay(m), profit(m))
	p.Widgets(stats(m))
}

// Routes serves the panel's two delivery screens.
func Routes(r *router.Router, p *filament.Panel, m *companies.Manager) {
	deliveryapi.Register(r, p, deliveryapi.Options{
		Driver: func(ctx *filament.Context) (delivery.Driver, error) {
			b := member(ctx)
			if b == nil {
				return nil, delivery.Error("You are not a driver.")
			}
			return m.DriverApp(b), nil
		},
		Dispatcher: func(ctx *filament.Context) (delivery.Dispatcher, error) {
			b := member(ctx)
			if b == nil {
				return nil, delivery.Error("You are not allowed to give out deliveries.")
			}
			return m.Dispatcher(b)
		},
	})
}

// field shows a message on a form's field; other errors stay as they are.
func field(name string, err error) error {
	var e delivery.Error
	if err == nil {
		return nil
	}
	if errors.As(err, &e) || name == "email" && !errors.Is(err, delivery.ErrNotFound) {
		return &forms.ValidationError{Errors: map[string]string{name: err.Error()}}
	}
	return err
}

func stats(m *companies.Manager) *widgets.StatsOverviewWidget {
	return widgets.NewStatsOverviewWidget(func(ctx *filament.Context) []widgets.Stat {
		if !isManager(ctx) {
			return nil
		}
		b, c := member(ctx), ctx.GoContext()
		co, err := m.Company(c, b.CompanyID)
		if err != nil {
			return nil
		}
		if co.Status == companies.Pending {
			return []widgets.Stat{*widgets.NewStat("Account", "Waiting for approval").Color("warning").
				Description("You can add your drivers. Shops can ask you to deliver once you are approved.")}
		}
		links, err := m.CompanyLinks(c, b.CompanyID)
		if err != nil {
			return nil
		}
		var asked, active, own int
		owed, charges := map[string]int64{}, map[string]int64{}
		for _, l := range links {
			if l.Status == companies.Invited || l.Proposed != nil {
				asked++
			}
			switch {
			case l.Own:
				own++
			case l.Status == companies.Linked:
				active++
			}
			owed[l.Shop.Currency] += l.Owed
			charges[l.Shop.Currency] += l.Charges
		}
		waiting := widgets.NewStat("Waiting for your answer", strconv.Itoa(asked)).Description("Invitations and new prices")
		if asked > 0 {
			waiting.Color("warning")
		}
		near, err := nearbyStat(c, m, b.CompanyID)
		if err != nil {
			return nil
		}
		fees, why, err := feeStat(c, m, b.CompanyID)
		if err != nil {
			return nil
		}
		return []widgets.Stat{*near, *widgets.NewStat("Shops", strconv.Itoa(active)), *widgets.NewStat("Own customers", strconv.Itoa(own)), *waiting,
			*widgets.NewStat("Collected for shops and customers", moneyList(owed)).Description("Not on a statement yet"),
			*widgets.NewStat("Your charges", moneyList(charges)).Description("For the same deliveries"),
			*widgets.NewStat("Platform fees to pay", fees).Description(why)}
	}).Span(3).Key("delivery-company-stats")
}

func moneyList(by map[string]int64) string {
	var out []string
	for _, c := range slices.Sorted(maps.Keys(by)) {
		out = append(out, payment.FormatMoney(by[c], c))
	}
	if len(out) == 0 {
		return "0"
	}
	return strings.Join(out, ", ")
}

func priceList(p companies.Prices, currency string) string {
	var out []string
	for _, a := range slices.Sorted(maps.Keys(p)) {
		if a != "" {
			out = append(out, a+" "+payment.FormatMoney(p[a], currency))
		}
	}
	if v, ok := p[""]; ok {
		price := payment.FormatMoney(v, currency)
		if len(out) > 0 {
			price = "Elsewhere " + price
		}
		out = append(out, price)
	}
	return strings.Join(out, ", ")
}

// listOnly is a screen whose rows only change through their actions.
func listOnly[T any](res *filament.BaseResource[T]) *filament.BaseResource[T] {
	return res.CanEdit(func(*filament.Context, T) bool { return false }).
		CanDelete(func(*filament.Context, T) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
}

func never(*filament.Context) bool { return false }

// rows serves a short list held in memory: all is what the user may see,
// so a record outside it is not found.
func rows[T any](res *filament.BaseResource[T], id, text func(T) string, all func(ctx *filament.Context) ([]T, error)) {
	res.RecordID(id)
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]T, int, error) {
		list, err := all(ctx)
		if err != nil {
			return nil, 0, err
		}
		if q := strings.ToLower(strings.TrimSpace(search)); q != "" {
			list = slices.DeleteFunc(list, func(r T) bool { return !strings.Contains(strings.ToLower(text(r)), q) })
		}
		n := len(list)
		if perPage > 0 {
			from := min(max(page-1, 0)*perPage, n)
			list = list[from:min(from+perPage, n)]
		}
		return list, n, nil
	})
	res.OnFind(func(ctx *filament.Context, want string) (T, error) {
		var none T
		list, err := all(ctx)
		if err != nil {
			return none, err
		}
		for _, r := range list {
			if id(r) == want {
				return r, nil
			}
		}
		return none, delivery.ErrNotFound
	})
}

// LinkRow is a shop and a company that work together, seen from either side.
type LinkRow struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Prices   string `json:"prices"`
	Proposed string `json:"proposed,omitempty"`
	Owed     string `json:"owed"`
	Charges  string `json:"charges"`
	Due      string `json:"due"`
	link     companies.Link
}

var linkStates = map[string]string{companies.Invited: "Invited", companies.Linked: "Active", companies.Ended: "Ended"}
var linkColors = map[string]string{"Invited": "warning", "New prices": "warning", "Active": "success", "Nearby": "info", "Ended": "gray"}

func linkRow(l companies.Link, name string) *LinkRow {
	cur := l.Shop.Currency
	r := &LinkRow{ID: strconv.FormatInt(l.ID, 10), Name: name, State: linkStates[l.Status], Prices: priceList(l.Prices, cur),
		Owed: payment.FormatMoney(l.Owed, cur), Charges: payment.FormatMoney(l.Charges, cur), Due: payment.FormatMoney(l.Owed-l.Charges, cur), link: l}
	if l.Network {
		r.State = "Nearby"
	}
	if l.Courier != "" {
		r.Prices = "As the courier charges"
	}
	if l.Proposed != nil {
		r.State, r.Proposed = "New prices", priceList(l.Proposed, cur)
	}
	return r
}

func linkColumns(name, due string) []tables.ColumnRenderer[*LinkRow] {
	return []tables.ColumnRenderer[*LinkRow]{
		tables.TextColumn[*LinkRow]("name").Label(name).Weight("bold"),
		tables.BadgeColumn[*LinkRow]("state").Label("State").Colors(linkColors),
		tables.TextColumn[*LinkRow]("prices").Label("Price per delivery"),
		tables.TextColumn[*LinkRow]("proposed").Label("New prices"),
		tables.TextColumn[*LinkRow]("owed").Label("Collected"),
		tables.TextColumn[*LinkRow]("charges").Label("Charges"),
		tables.TextColumn[*LinkRow]("due").Label(due),
	}
}

// shops are the shops a company delivers for.
func shops(m *companies.Manager) *filament.BaseResource[*LinkRow] {
	res := listOnly(filament.NewResource[*LinkRow]("delivery-shops").ModelName("Shop").PluralModelName("Shops").
		NavigationIcon("heroicon-building-storefront").NavigationSort(2)).CanCreate(never).CanViewAny(isManager)
	res.NavigationBadge(func(ctx *filament.Context) string {
		b := member(ctx)
		if b == nil {
			return ""
		}
		links, _ := m.CompanyLinks(ctx.GoContext(), b.CompanyID)
		n := 0
		for _, l := range links {
			if l.Status == companies.Invited || l.Proposed != nil {
				n++
			}
		}
		if n == 0 {
			return ""
		}
		return strconv.Itoa(n)
	})
	asks := func(r *LinkRow) bool { return r.link.Status == companies.Invited || r.link.Proposed != nil }
	do := func(fn func(ctx context.Context, companyID, linkID int64) error) func(context.Context, *LinkRow, map[string]any) error {
		return func(ctx context.Context, r *LinkRow, _ map[string]any) error {
			b, err := manager(filament.FromContext(ctx))
			if err != nil {
				return err
			}
			return fn(ctx, b.CompanyID, r.link.ID)
		}
	}
	res.Table(func(t *tables.Table[*LinkRow]) *tables.Table[*LinkRow] {
		return t.Columns(linkColumns("Shop", "You owe them")...).Actions(
			tables.Action[*LinkRow]("accept").Label("Accept").Icon("heroicon-check").Color("success").Visible(asks).
				RequiresConfirmation().ModalHeading("Accept these prices").ModalDescription("Orders this shop sends you from now on are charged at these prices.").
				Handle(do(m.Accept)).SuccessMessage("Accepted"),
			tables.Action[*LinkRow]("refuse").Label("Decline").Icon("heroicon-x-mark").Color("danger").Visible(asks).
				RequiresConfirmation().Handle(do(m.Refuse)).SuccessMessage("Declined"),
			tables.Action[*LinkRow]("end").Label("Stop working together").Icon("heroicon-x-circle").Color("danger").
				Visible(func(r *LinkRow) bool { return r.link.Status == companies.Linked }).RequiresConfirmation().
				ModalDescription("The shop can't send you orders any more. Money still owed stays on the list until it is settled.").
				Handle(do(func(ctx context.Context, company, id int64) error { return m.End(ctx, id, company, "") })).SuccessMessage("Ended"),
		)
	})
	rows(res, func(r *LinkRow) string { return r.ID }, func(r *LinkRow) string { return r.Name }, func(ctx *filament.Context) ([]*LinkRow, error) {
		b, err := manager(ctx)
		if err != nil {
			return nil, err
		}
		list, err := m.CompanyLinks(ctx.GoContext(), b.CompanyID)
		list = slices.DeleteFunc(list, func(l companies.Link) bool { return l.Own })
		out := make([]*LinkRow, len(list))
		for i, l := range list {
			out[i] = linkRow(l, l.Shop.Name)
		}
		return out, err
	})
	return res
}

// MemberRow is one of a company's people.
type MemberRow struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Login string `json:"login"`
	Phone string `json:"phone"`
	Role  string `json:"role"`
	State string `json:"state"`
	// Pay is what a driver earns of each delivery.
	Pay string `json:"pay"`
	b   companies.Member
}

func text(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func drivers(m *companies.Manager) *filament.BaseResource[*MemberRow] {
	res := listOnly(filament.NewResource[*MemberRow]("delivery-drivers").ModelName("Driver").PluralModelName("Drivers & managers").
		NavigationIcon("heroicon-users").NavigationSort(4)).CanViewAny(isManager).CanCreate(isManager)
	turn := func(on bool) func(context.Context, *MemberRow, map[string]any) error {
		return func(ctx context.Context, r *MemberRow, _ map[string]any) error {
			b, err := manager(filament.FromContext(ctx))
			if err != nil {
				return err
			}
			return m.SetActive(ctx, b.CompanyID, r.b.ID, on)
		}
	}
	res.Table(func(t *tables.Table[*MemberRow]) *tables.Table[*MemberRow] {
		return t.Columns(
			tables.TextColumn[*MemberRow]("name").Label("Name").Weight("bold"),
			tables.TextColumn[*MemberRow]("login").Label("Signs in with"),
			tables.TextColumn[*MemberRow]("phone").Label("Phone"),
			tables.TextColumn[*MemberRow]("role").Label("Role"),
			tables.TextColumn[*MemberRow]("pay").Label("Earns per delivery"),
			tables.BadgeColumn[*MemberRow]("state").Label("State").Colors(map[string]string{"On duty": "success", "Off duty": "gray", "Active": "success", "Switched off": "danger"}),
		).Actions(
			payAction(m),
			tables.Action[*MemberRow]("password").Label("New password").Icon("heroicon-key").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.TextInput("password").Label("New password").Password().Required().HelperText("At least 8 characters. They are signed out everywhere."))
				}).
				Handle(func(ctx context.Context, r *MemberRow, data map[string]any) error {
					b, err := manager(filament.FromContext(ctx))
					if err != nil {
						return err
					}
					pass, _ := data["password"].(string)
					return field("password", m.SetPassword(ctx, b.CompanyID, r.b.ID, pass))
				}).SuccessMessage("Password changed"),
			tables.Action[*MemberRow]("off").Label("Switch off").Icon("heroicon-pause").Color("danger").
				Visible(func(r *MemberRow) bool { return r.b.Active }).RequiresConfirmation().
				ModalDescription("They are signed out and can't sign in until you switch them on again.").
				Handle(turn(false)).SuccessMessage("Switched off"),
			tables.Action[*MemberRow]("on").Label("Switch on").Icon("heroicon-play").
				Visible(func(r *MemberRow) bool { return !r.b.Active }).Handle(turn(true)).SuccessMessage("Switched on"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("New driver").Columns(2).Schema(
			forms.TextInput("name").Label("Name").Required(),
			forms.TextInput("phone").Label("Phone"),
			forms.TextInput("login").Label("Signs in with").Required().HelperText("A username or an email address, not used by anyone else"),
			forms.TextInput("password").Label("Password").Password().Required().HelperText("At least 8 characters"),
			forms.Select("role").Label("Role").Required().Default(companies.RoleDriver).
				Options(map[string]string{companies.RoleDriver: "Driver: only their own deliveries", companies.RoleManager: "Manager: everything"}),
		))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		b, err := manager(ctx)
		if err != nil {
			return err
		}
		role := text(data["role"])
		if role != companies.RoleManager {
			role = companies.RoleDriver
		}
		pass, _ := data["password"].(string)
		_, err = m.AddMember(ctx.GoContext(), b.CompanyID, companies.NewMember{Name: text(data["name"]), Login: text(data["login"]),
			Phone: text(data["phone"]), Password: pass, Role: role})
		return field("login", err)
	})
	rows(res, func(r *MemberRow) string { return r.ID }, func(r *MemberRow) string { return r.Name + " " + r.Login + " " + r.Phone },
		func(ctx *filament.Context) ([]*MemberRow, error) {
			b, err := manager(ctx)
			if err != nil {
				return nil, err
			}
			list, err := m.Members(ctx.GoContext(), b.CompanyID)
			out := make([]*MemberRow, len(list))
			for i, d := range list {
				r := &MemberRow{ID: strconv.FormatInt(d.ID, 10), Name: d.Name, Login: d.Login, Phone: d.Phone, Role: "Manager", State: "Active", b: d}
				if d.Role == companies.RoleDriver {
					r.Role, r.State, r.Pay = "Driver", "On duty", payText(d.Pay, d.PayPercent)
					if !d.OnDuty {
						r.State = "Off duty"
					}
				}
				if !d.Active {
					r.State = "Switched off"
				}
				out[i] = r
			}
			return out, err
		})
	return res
}
