package companypanel

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/hmmdlthf/golaravel/pkg/payment"

	"github.com/hmmdlthf/gofilament-delivery/companies"
)

// payText is what a driver earns of each delivery. The amount has no
// currency, as it is that of each delivery.
func payText(amount int64, percent float64) string {
	var out []string
	if amount > 0 {
		out = append(out, plain(amount))
	}
	if percent > 0 {
		out = append(out, strconv.FormatFloat(percent, 'f', -1, 64)+"%")
	}
	return strings.Join(out, " + ")
}

// payAction sets it.
func payAction(m *companies.Manager) *tables.TableAction[*MemberRow] {
	return tables.Action[*MemberRow]("pay").Label("What they earn").Icon("heroicon-banknotes").
		Visible(func(r *MemberRow) bool { return r.b.Role == companies.RoleDriver }).
		ModalDescription("For each delivery they finish from now on. Use an amount, a percentage of what you charge, or both.").
		Form(func(f *forms.Form) *forms.Form {
			return f.Schema(
				forms.TextInput("amount").Label("Amount per delivery"),
				forms.TextInput("percent").Label("Percentage of your charge").Numeric(),
			)
		}).
		Handle(managed(func(ctx context.Context, company int64, r *MemberRow, data map[string]any) error {
			v, err := amount("amount", data["amount"])
			if err != nil {
				return err
			}
			if v == nil {
				v = new(int64)
			}
			p, err := decimal("percent", data["percent"])
			if err != nil {
				return err
			}
			return field("percent", m.SetPay(ctx, company, r.b.ID, *v, p))
		})).SuccessMessage("Saved")
}

// OwedRow is what a driver and the company owe each other.
type OwedRow struct {
	ID        string `json:"id"`
	Driver    string `json:"driver"`
	Jobs      int64  `json:"jobs"`
	Collected string `json:"collected"`
	Pay       string `json:"pay"`
	HandIn    string `json:"hand_in"`
	YouPay    string `json:"you_pay"`
	o         companies.DriverOwed
}

// driversPay is the cash each driver holds and the pay they earned with it.
func driversPay(m *companies.Manager) *filament.BaseResource[*OwedRow] {
	res := listOnly(filament.NewResource[*OwedRow]("delivery-driver-pay").ModelName("Driver").PluralModelName("Drivers' cash and pay").
		NavigationIcon("heroicon-banknotes").NavigationSort(8)).CanViewAny(isManager).CanCreate(never)
	res.Table(func(t *tables.Table[*OwedRow]) *tables.Table[*OwedRow] {
		return t.Columns(
			tables.TextColumn[*OwedRow]("driver").Label("Driver").Weight("bold"),
			tables.TextColumn[*OwedRow]("jobs").Label("Deliveries"),
			tables.TextColumn[*OwedRow]("collected").Label("Cash collected"),
			tables.TextColumn[*OwedRow]("pay").Label("Earned"),
			tables.TextColumn[*OwedRow]("hand_in").Label("They hand in"),
			tables.TextColumn[*OwedRow]("you_pay").Label("You pay them"),
		).Actions(
			tables.Action[*OwedRow]("settle").Label("Record as settled").Icon("heroicon-check-circle").Color("success").RequiresConfirmation().
				ModalDescription("The driver handed in the cash and has their pay: they kept the pay out of the cash, or you paid the difference. The list starts again from zero.").
				Handle(managed(func(ctx context.Context, company int64, r *OwedRow, _ map[string]any) error {
					return m.SettleDriver(ctx, company, r.o)
				})).
				SuccessMessage("Settled"),
		)
	})
	// the amounts are in the id, so that what a manager confirms is what
	// they saw
	rows(res, func(r *OwedRow) string { return r.ID }, func(r *OwedRow) string { return r.Driver }, func(ctx *filament.Context) ([]*OwedRow, error) {
		b, err := manager(ctx)
		if err != nil {
			return nil, err
		}
		list, err := m.DriversOwed(ctx.GoContext(), b.CompanyID)
		out := make([]*OwedRow, len(list))
		for i, o := range list {
			r := &OwedRow{ID: fmt.Sprintf("%d-%s-%d-%d-%d", o.DriverID, o.Currency, o.Jobs, o.Collected, o.Pay), Driver: o.Driver, Jobs: o.Jobs,
				Collected: payment.FormatMoney(o.Collected, o.Currency), Pay: payment.FormatMoney(o.Pay, o.Currency), o: o}
			if d := o.Due(); d >= 0 {
				r.HandIn = payment.FormatMoney(d, o.Currency)
			} else {
				r.YouPay = payment.FormatMoney(-d, o.Currency)
			}
			out[i] = r
		}
		return out, err
	})
	return res
}

// EarnedRow is a month of a company.
type EarnedRow struct {
	ID        string `json:"id"`
	Month     string `json:"month"`
	Jobs      int64  `json:"jobs"`
	Charges   string `json:"charges"`
	Fees      string `json:"fees"`
	DriverPay string `json:"driver_pay"`
	Profit    string `json:"profit"`
}

// profit is what a company made of its deliveries, by month.
func profit(m *companies.Manager) *filament.BaseResource[*EarnedRow] {
	res := listOnly(filament.NewResource[*EarnedRow]("delivery-profit").ModelName("Month").PluralModelName("Profit").
		NavigationIcon("heroicon-chart-bar").NavigationSort(9)).CanViewAny(isManager).CanCreate(never)
	res.Table(func(t *tables.Table[*EarnedRow]) *tables.Table[*EarnedRow] {
		return t.Columns(
			tables.TextColumn[*EarnedRow]("month").Label("Month").Weight("bold"),
			tables.TextColumn[*EarnedRow]("jobs").Label("Deliveries"),
			tables.TextColumn[*EarnedRow]("charges").Label("Your charges"),
			tables.TextColumn[*EarnedRow]("fees").Label("Platform fees"),
			tables.TextColumn[*EarnedRow]("driver_pay").Label("Drivers' pay"),
			tables.TextColumn[*EarnedRow]("profit").Label("Left for you"),
		)
	})
	rows(res, func(r *EarnedRow) string { return r.ID }, func(r *EarnedRow) string { return r.Month }, func(ctx *filament.Context) ([]*EarnedRow, error) {
		b, err := manager(ctx)
		if err != nil {
			return nil, err
		}
		list, err := m.Earnings(ctx.GoContext(), b.CompanyID, 24)
		out := make([]*EarnedRow, len(list))
		for i, e := range list {
			f := func(v int64) string { return payment.FormatMoney(v, e.Currency) }
			out[i] = &EarnedRow{ID: e.Month + "-" + e.Currency, Month: e.Month, Jobs: e.Jobs, Charges: f(e.Charges), Fees: f(e.PlatformFees),
				DriverPay: f(e.DriverPay), Profit: f(e.Profit())}
		}
		return out, err
	})
	return res
}
