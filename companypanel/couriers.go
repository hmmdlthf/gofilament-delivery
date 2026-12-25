package companypanel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	gcontext "github.com/hmmdlthf/golaravel/pkg/context"
	"github.com/hmmdlthf/golaravel/pkg/courier"
	"github.com/hmmdlthf/golaravel/pkg/payment"
	"github.com/hmmdlthf/golaravel/pkg/router"

	"github.com/hmmdlthf/gofilament-delivery/companies"
	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// HookPath is where CourierHooks listens; a courier's account reports to
// HookPath + "/" + its Hook.
const HookPath = "/delivery-couriers"

// CourierHooks takes the status updates couriers send. They come without a
// session: exempt HookPath from CSRF checks.
func CourierHooks(r router.RouteRegistrar, m *companies.Manager) {
	r.POST(HookPath+"/:hook", func(c *gcontext.Context) error {
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, 64<<10))
		if err != nil {
			return c.JSON(http.StatusBadRequest, map[string]bool{"ok": false})
		}
		err = m.Notification(c.Request.Context(), c.Param("hook"), body)
		var refused delivery.Error
		switch {
		case err == nil:
			return c.JSON(http.StatusOK, map[string]bool{"ok": true})
		case errors.Is(err, delivery.ErrNotFound):
			return c.JSON(http.StatusNotFound, map[string]bool{"ok": false})
		case errors.As(err, &refused):
			return c.JSON(http.StatusBadRequest, map[string]any{"ok": false, "error": refused.Error()})
		}
		// the courier sends it again
		slog.Error("courier: a status update wasn't taken in", "error", err)
		return c.JSON(http.StatusInternalServerError, map[string]bool{"ok": false})
	})
}

// CourierOptions of the couriers' screens.
type CourierOptions struct {
	// Shop is the signed-in user's shop, or an error when they may not see
	// its couriers. nil is the platform's screen.
	Shop func(ctx *filament.Context) (companies.Shop, error)
	// May is that they may change couriers (nil: everyone who sees them),
	// and for the platform also that they see them.
	May func(ctx *filament.Context) bool
	// SiteURL is where CourierHooks can be reached, and Platform what the
	// platform is called.
	SiteURL, Platform string

	NavigationGroup string
}

// CourierRow is a courier and the account with it.
type CourierRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Account string `json:"account"`
	State   string `json:"state"`
	Updates string `json:"updates,omitempty"`
	a       companies.Account
}

// Couriers is the screen where a shop (or the platform) enters its accounts
// with outside couriers.
func Couriers(m *companies.Manager, o CourierOptions) *filament.BaseResource[*CourierRow] {
	platform := o.Shop == nil
	shopOf := func(ctx *filament.Context) (companies.Shop, error) {
		if !platform {
			return o.Shop(ctx)
		}
		if o.May == nil || !o.May(ctx) {
			return companies.Shop{}, delivery.Error("You are not allowed to see couriers.")
		}
		return companies.Shop{}, nil
	}
	see := func(ctx *filament.Context) bool { _, err := shopOf(ctx); return err == nil }
	may := func(ctx context.Context, _ *CourierRow) bool {
		fc := filament.FromContext(ctx)
		return fc != nil && see(fc) && (o.May == nil || o.May(fc))
	}
	// do runs a change for the user's shop
	do := func(fn func(ctx context.Context, s companies.Shop, r *CourierRow, data map[string]any) error) func(context.Context, *CourierRow, map[string]any) error {
		return func(ctx context.Context, r *CourierRow, data map[string]any) error {
			if !may(ctx, r) {
				return delivery.Error("You are not allowed to change couriers.")
			}
			s, err := shopOf(filament.FromContext(ctx))
			if err != nil {
				return err
			}
			return fn(ctx, s, r, data)
		}
	}
	own := func(r *CourierRow) bool { return platform || r.a.Shop != "" || r.a.ID == 0 }

	actions := []*tables.TableAction[*CourierRow]{}
	for _, c := range m.Couriers() {
		actions = append(actions, tables.Action[*CourierRow]("connect-"+c.Key()).Label("Enter the keys").Icon("heroicon-key").
			Visible(func(r *CourierRow) bool { return own(r) && r.a.Courier.Key() == c.Key() }).VisibleUsing(may).Authorize(may).
			ModalDescription("The keys are checked with "+c.Name()+", kept encrypted, and never shown again. Leave a key empty to keep the one saved before.").
			Form(func(f *forms.Form) *forms.Form { return f.Schema(courierFields(c)...) }).
			Handle(do(func(ctx context.Context, s companies.Shop, _ *CourierRow, data map[string]any) error {
				in := courier.Settings{}
				for _, f := range c.Fields() {
					in[f.Name] = text(data[f.Name])
				}
				var shop *companies.Shop
				if !platform {
					shop = &s
				}
				_, err := m.Connect(ctx, shop, c.Key(), in)
				return field(c.Fields()[0].Name, err)
			})).SuccessMessage("Connected"))
	}
	if platform {
		set := func(status string) func(context.Context, *CourierRow, map[string]any) error {
			return do(func(ctx context.Context, _ companies.Shop, r *CourierRow, _ map[string]any) error {
				return m.SetStatus(ctx, r.a.ID, status)
			})
		}
		actions = append(actions,
			tables.Action[*CourierRow]("offer").Label("Let shops use it").Icon("heroicon-check").Color("success").
				Visible(func(r *CourierRow) bool { return r.a.ID != 0 && r.a.Status != companies.Active }).VisibleUsing(may).Authorize(may).
				RequiresConfirmation().ModalDescription("Shops can send parcels with your account. The courier pays you the money it collects, and you pay each shop its share: Courier balances shows how much.").
				Handle(set(companies.Active)).SuccessMessage("Shops can use it"),
			tables.Action[*CourierRow]("stop").Label("Stop offering it").Icon("heroicon-no-symbol").Color("danger").
				Visible(func(r *CourierRow) bool { return r.a.ID != 0 && r.a.Status == companies.Active }).VisibleUsing(may).Authorize(may).
				RequiresConfirmation().ModalDescription("Shops can't send new parcels with your account. Those already booked go on.").
				Handle(set(companies.Suspended)).SuccessMessage("Stopped"))
	} else {
		actions = append(actions,
			tables.Action[*CourierRow]("use").Label("Use it").Icon("heroicon-check").Color("success").
				Visible(func(r *CourierRow) bool { return !own(r) && r.a.LinkID == 0 }).VisibleUsing(may).Authorize(may).
				RequiresConfirmation().ModalDescription("Your parcels go with "+firstOf(o.Platform, "the platform")+"'s account, so you need no keys. The courier pays the money it collects to "+firstOf(o.Platform, "the platform")+", which pays you.").
				Handle(do(func(ctx context.Context, s companies.Shop, r *CourierRow, _ map[string]any) error {
					return m.UsePlatform(ctx, s, r.a.ID)
				})).SuccessMessage("You can send parcels with it"),
			tables.Action[*CourierRow]("disconnect").Label("Stop using it").Icon("heroicon-no-symbol").Color("danger").
				Visible(func(r *CourierRow) bool { return r.a.LinkID != 0 }).VisibleUsing(may).Authorize(may).
				RequiresConfirmation().ModalDescription("Your own keys are deleted. Money the courier still owes you stays on Delivery companies.").
				Handle(do(func(ctx context.Context, s companies.Shop, r *CourierRow, _ map[string]any) error {
					return m.Disconnect(ctx, s.ID, r.a.ID)
				})).SuccessMessage("Stopped"))
	}

	res := listOnly(filament.NewResource[*CourierRow]("delivery-couriers").ModelName("Courier").PluralModelName("Couriers").
		NavigationGroup(o.NavigationGroup).NavigationIcon("heroicon-paper-airplane")).CanCreate(never).CanViewAny(see)
	res.Table(func(t *tables.Table[*CourierRow]) *tables.Table[*CourierRow] {
		cols := []tables.ColumnRenderer[*CourierRow]{tables.TextColumn[*CourierRow]("name").Label("Courier").Weight("bold")}
		if !platform {
			cols = append(cols, tables.TextColumn[*CourierRow]("account").Label("Account"))
		}
		return t.Columns(append(cols,
			tables.BadgeColumn[*CourierRow]("state").Label("State").Colors(map[string]string{"Ready": "success", "Shops can use it": "success",
				"Not connected": "gray", "Not used": "gray", "Only connected": "warning"}),
			tables.TextColumn[*CourierRow]("updates").Label("Address for status updates (enter it in the courier's portal)"),
		)...).Actions(actions...)
	})
	rows(res, func(r *CourierRow) string { return r.ID }, func(r *CourierRow) string { return r.Name + " " + r.Account }, func(ctx *filament.Context) ([]*CourierRow, error) {
		s, err := shopOf(ctx)
		if err != nil {
			return nil, err
		}
		list, err := m.Accounts(ctx.GoContext(), s.ID)
		out := make([]*CourierRow, len(list))
		for i, a := range list {
			r := &CourierRow{ID: a.Courier.Key() + "-" + strconv.FormatInt(a.ID, 10), Name: a.Courier.Name(), Account: "Your own", a: a}
			if !own(r) {
				r.Account = firstOf(o.Platform, "The platform") + "'s"
			}
			switch {
			case a.ID == 0:
				r.State = "Not connected"
			case platform && a.Status == companies.Active:
				r.State = "Shops can use it"
			case platform:
				r.State = "Only connected"
			case a.LinkID == 0:
				r.State = "Not used"
			default:
				r.State = "Ready"
			}
			if _, ok := a.Courier.(courier.Notifier); ok && a.ID != 0 && own(r) && o.SiteURL != "" {
				r.Updates = o.SiteURL + HookPath + "/" + a.Hook
			}
			out[i] = r
		}
		return out, err
	})
	return res
}

func courierFields(c courier.Courier) []forms.Component {
	var out []forms.Component
	for _, f := range c.Fields() {
		if len(f.Options) > 0 {
			opts := map[string]string{}
			for _, v := range f.Options {
				opts[v.Value] = v.Label
			}
			out = append(out, forms.Select(f.Name).Label(f.Label).Options(opts).Default(f.Default))
			continue
		}
		in := forms.TextInput(f.Name).Label(f.Label).HelperText(f.Help)
		if f.Secret {
			in.Password()
		}
		out = append(out, in)
	}
	return out
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// BalanceRow is what the platform owes a shop for parcels sent with its own
// courier account.
type BalanceRow struct {
	ID        string `json:"id"`
	Shop      string `json:"shop"`
	Courier   string `json:"courier"`
	Collected string `json:"collected"`
	Charges   string `json:"charges"`
	Due       string `json:"due"`
}

// CourierBalances lists, for the platform, what it owes each shop that
// sends with its courier accounts: jobs delivered and not settled, whether
// they are on a statement yet or not.
func CourierBalances(m *companies.Manager, group string, may func(ctx *filament.Context) bool) *filament.BaseResource[*BalanceRow] {
	res := listOnly(filament.NewResource[*BalanceRow]("courier-balances").ModelName("Courier balance").PluralModelName("Courier balances").
		NavigationGroup(group).NavigationIcon("heroicon-banknotes")).CanCreate(never).CanViewAny(may)
	res.Table(func(t *tables.Table[*BalanceRow]) *tables.Table[*BalanceRow] {
		return t.Columns(
			tables.TextColumn[*BalanceRow]("shop").Label("Shop").Weight("bold"),
			tables.TextColumn[*BalanceRow]("courier").Label("Courier"),
			tables.TextColumn[*BalanceRow]("collected").Label("Collected"),
			tables.TextColumn[*BalanceRow]("charges").Label("Courier's charges"),
			tables.TextColumn[*BalanceRow]("due").Label("You owe the shop"),
		)
	})
	rows(res, func(r *BalanceRow) string { return r.ID }, func(r *BalanceRow) string { return r.Shop + " " + r.Courier }, func(ctx *filament.Context) ([]*BalanceRow, error) {
		if !may(ctx) {
			return nil, errors.New("not allowed")
		}
		list, err := m.PlatformBalances(ctx.GoContext())
		out := make([]*BalanceRow, len(list))
		for i, l := range list {
			cur := l.Shop.Currency
			out[i] = &BalanceRow{ID: strconv.FormatInt(l.ID, 10), Shop: l.Shop.Name, Courier: l.CompanyName, Collected: payment.FormatMoney(l.Owed, cur),
				Charges: payment.FormatMoney(l.Charges, cur), Due: payment.FormatMoney(l.Owed-l.Charges, cur)}
		}
		return out, err
	})
	return res
}
