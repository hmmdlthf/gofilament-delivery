package companypanel

import (
	"context"
	"fmt"
	"strconv"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/golaravel/gofilament/pkg/widgets"

	"github.com/hmmdlthf/gofilament-delivery/companies"
)

// BaseRow is a place a company's drivers collect around.
type BaseRow struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Place  string `json:"place"`
	Radius string `json:"radius"`
	b      companies.Base
}

// nearby is where a company says which shops can find it: the places its
// drivers wait, its prices, and whether it takes those orders at all.
func nearby(m *companies.Manager, currencies []string) *filament.BaseResource[*BaseRow] {
	res := listOnly(filament.NewResource[*BaseRow]("delivery-nearby").ModelName("Place").PluralModelName("Orders nearby").
		NavigationIcon("heroicon-map-pin").NavigationSort(3)).CanViewAny(isManager).CanCreate(isManager)
	// what the company's form opens with
	now := func(read func(n *companies.Network) any) func(ctx context.Context) any {
		return func(ctx context.Context) any {
			b, err := manager(filament.FromContext(ctx))
			if err != nil {
				return nil
			}
			n, err := m.Network(ctx, b.CompanyID)
			if err != nil {
				return nil
			}
			return read(n)
		}
	}
	price := func(v int64) string { return fmt.Sprintf("%d.%02d", v/100, v%100) }
	// set on its own, as it returns the plain field
	var currency forms.Component
	if len(currencies) > 0 {
		of := map[string]string{}
		for _, c := range currencies {
			of[c] = c
		}
		f := forms.Select("currency").Label("Currency").Required().Options(of)
		f.HelperText("Only shops that sell in this currency find you")
		f.DefaultUsing(now(func(n *companies.Network) any { return n.Currency }))
		currency = f
	} else {
		f := forms.TextInput("currency").Label("Currency").Required()
		f.HelperText("Such as LKR or SAR. Only shops that sell in this currency find you")
		f.DefaultUsing(now(func(n *companies.Network) any { return n.Currency }))
		currency = f
	}
	areas := forms.KeyValue("areas").Label("Prices of areas. An area counts when its name is in the customer's address.").KeyLabel("Area").ValueLabel("Price")
	areas.DefaultUsing(now(func(n *companies.Network) any {
		out := map[string]any{}
		for a, v := range n.Prices {
			if a != "" {
				out[a] = price(v)
			}
		}
		return out
	}))
	res.Table(func(t *tables.Table[*BaseRow]) *tables.Table[*BaseRow] {
		return t.Columns(
			tables.TextColumn[*BaseRow]("name").Label("Place").Weight("bold"),
			tables.TextColumn[*BaseRow]("place").Label("Latitude and longitude"),
			tables.TextColumn[*BaseRow]("radius").Label("Collects within"),
		).Actions(
			tables.Action[*BaseRow]("remove").Label("Remove").Icon("heroicon-trash").Color("danger").RequiresConfirmation().
				ModalDescription("Shops around it don't find you any more. Orders you already have stay with you.").
				Handle(func(ctx context.Context, r *BaseRow, _ map[string]any) error {
					b, err := manager(filament.FromContext(ctx))
					if err != nil {
						return err
					}
					return m.RemoveBase(ctx, b.CompanyID, r.b.ID)
				}).SuccessMessage("Removed"),
		).HeaderActions(
			busyAction[*BaseRow](m),
			tables.Action[*BaseRow]("prices").Label("Prices and on or off").Icon("heroicon-currency-dollar").
				VisibleUsing(func(ctx context.Context, _ *BaseRow) bool { return isManager(filament.FromContext(ctx)) }).
				Authorize(func(ctx context.Context, _ *BaseRow) bool { return isManager(filament.FromContext(ctx)) }).
				ModalDescription("Orders of shops near you are offered to you at these prices. You still accept or decline each order. Your dashboard shows the platform's fee for these orders. Shops you agreed prices with keep those.").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.Toggle("on").Label("Take orders from shops nearby").DefaultUsing(now(func(n *companies.Network) any { return n.On })),
						currency,
						forms.TextInput("default_price").Label("Price per delivery, everywhere else").
							HelperText("What the shop pays you. Leave empty if you only deliver to the areas below").
							DefaultUsing(now(func(n *companies.Network) any {
								if v, ok := n.Prices[""]; ok {
									return price(v)
								}
								return ""
							})),
						areas,
					)
				}).
				Handle(func(ctx context.Context, _ *BaseRow, data map[string]any) error {
					b, err := manager(filament.FromContext(ctx))
					if err != nil {
						return err
					}
					p, err := readPrices(data, "")
					if err != nil {
						return err
					}
					on, _ := strconv.ParseBool(text(data["on"]))
					return field("default_price", m.SetNetwork(ctx, b.CompanyID, on, text(data["currency"]), p))
				}).SuccessMessage("Saved"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Where your drivers wait").Schema(
			forms.TextInput("name").Label("Name of the place").Required().HelperText("Such as the town"),
			forms.TextInput("place").Label("Latitude and longitude").Required().
				HelperText("Such as 6.9271, 79.8612. In Google Maps, hold a finger on the place (or right-click it) and copy the numbers."),
			forms.TextInput("radius").Label("How far they go to collect, in kilometres").Numeric().Required().Default("5"),
		))
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		b, err := manager(ctx)
		if err != nil {
			return err
		}
		lat, lng, err := companies.ParsePoint(text(data["place"]))
		if err != nil {
			return field("place", err)
		}
		km, _ := strconv.ParseFloat(text(data["radius"]), 64)
		return field("radius", m.AddBase(ctx.GoContext(), b.CompanyID, companies.Base{Name: text(data["name"]), Latitude: lat, Longitude: lng, RadiusKM: km}))
	})
	rows(res, func(r *BaseRow) string { return r.ID }, func(r *BaseRow) string { return r.Name }, func(ctx *filament.Context) ([]*BaseRow, error) {
		b, err := manager(ctx)
		if err != nil {
			return nil, err
		}
		n, err := m.Network(ctx.GoContext(), b.CompanyID)
		if err != nil {
			return nil, err
		}
		out := make([]*BaseRow, len(n.Bases))
		for i, v := range n.Bases {
			out[i] = &BaseRow{ID: strconv.FormatInt(v.ID, 10), Name: v.Name, Place: fmt.Sprintf("%.5f, %.5f", v.Latitude, v.Longitude),
				Radius: strconv.FormatFloat(v.RadiusKM, 'f', -1, 64) + " km", b: v}
		}
		return out, nil
	})
	return res
}

// nearbyStat says whether shops nearby find the company, and if not what is
// missing.
func nearbyStat(ctx context.Context, m *companies.Manager, companyID int64) (*widgets.Stat, error) {
	n, err := m.Network(ctx, companyID)
	if err != nil {
		return nil, err
	}
	people, err := m.Members(ctx, companyID)
	if err != nil {
		return nil, err
	}
	onDuty := 0
	for _, b := range people {
		if b.Role == companies.RoleDriver && b.Active && b.OnDuty {
			onDuty++
		}
	}
	s := func(value, why, color string) (*widgets.Stat, error) {
		return widgets.NewStat("Orders nearby", value).Description(why).Color(color), nil
	}
	switch {
	case !n.On:
		return s("Off", "Set your prices under Orders nearby to be found by shops", "gray")
	case len(n.Bases) == 0:
		return s("Not ready", "Add where your drivers wait under Orders nearby", "warning")
	case onDuty == 0:
		return s("Paused", "No driver is on duty", "warning")
	}
	return s("On", "Shops around your places can find you", "success")
}
