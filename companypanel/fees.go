package companypanel

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/hmmdlthf/golaravel/pkg/payment"

	"github.com/hmmdlthf/gofilament-delivery/companies"
)

// FeeRow is what a company owes the platform.
type FeeRow struct {
	ID      string `json:"id"`
	Company string `json:"company"`
	Email   string `json:"email"`
	Jobs    int64  `json:"jobs"`
	Due     string `json:"due"`
	f       companies.FeesOwed
}

// NetworkFees is the platform's screen for the fee it takes of deliveries
// the network brings companies: the fee itself, who owes what, and who
// paid. may is who can see and change it, currencies what to choose from.
func NetworkFees(m *companies.Manager, group string, may func(ctx *filament.Context) bool, currencies []string) *filament.BaseResource[*FeeRow] {
	res := listOnly(filament.NewResource[*FeeRow]("delivery-network-fees").ModelName("Delivery network fee").PluralModelName("Delivery network fees").
		NavigationGroup(group).NavigationIcon("heroicon-receipt-percent")).CanCreate(never).CanViewAny(may)
	allowed := func(ctx context.Context) error {
		if fc := filament.FromContext(ctx); fc == nil || !may(fc) {
			return errors.New("You are not allowed to do this.")
		}
		return nil
	}
	res.Table(func(t *tables.Table[*FeeRow]) *tables.Table[*FeeRow] {
		return t.Columns(
			tables.TextColumn[*FeeRow]("company").Label("Company").Weight("bold"),
			tables.TextColumn[*FeeRow]("email").Label("Email"),
			tables.TextColumn[*FeeRow]("jobs").Label("Deliveries"),
			tables.TextColumn[*FeeRow]("due").Label("Owes you"),
		).Actions(
			tables.Action[*FeeRow]("paid").Label("Record as paid").Icon("heroicon-check-circle").Color("success").RequiresConfirmation().
				ModalDescription("Only when the company has paid you all of it.").
				Handle(func(ctx context.Context, r *FeeRow, _ map[string]any) error {
					if err := allowed(ctx); err != nil {
						return err
					}
					return m.FeesPaid(ctx, r.f)
				}).SuccessMessage("Paid"),
		).HeaderActions(
			tables.Action[*FeeRow]("fee").Label("Set the fee").Icon("heroicon-receipt-percent").
				VisibleUsing(func(ctx context.Context, _ *FeeRow) bool { return allowed(ctx) == nil }).
				Authorize(func(ctx context.Context, _ *FeeRow) bool { return allowed(ctx) == nil }).
				ModalDescription("Companies pay it for each delivery the network brought them, not for shops they have an agreement with. It counts for orders offered from now on. Companies see it on their dashboard.").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						currencyField(currencies),
						forms.TextInput("amount").Label("Amount for each delivery").HelperText("Such as 20. Leave empty for none"),
						forms.TextInput("percent").Label("Percentage of the company's price").HelperText("Such as 5. Leave empty for none. Both empty: no fee"),
					)
				}).
				Handle(func(ctx context.Context, _ *FeeRow, data map[string]any) error {
					if err := allowed(ctx); err != nil {
						return err
					}
					amount, err := readPrices(map[string]any{"default_price": data["amount"]}, "")
					if text(data["amount"]) == "" {
						amount, err = companies.Prices{}, nil
					}
					if err != nil {
						return &forms.ValidationError{Errors: map[string]string{"amount": "Enter an amount, such as 20 or 12.50."}}
					}
					percent := 0.0
					if v := strings.TrimSpace(strings.TrimSuffix(text(data["percent"]), "%")); v != "" {
						if percent, err = strconv.ParseFloat(v, 64); err != nil {
							return &forms.ValidationError{Errors: map[string]string{"percent": "Enter a percentage from 0 to 100."}}
						}
					}
					return field("percent", m.SetNetworkFee(ctx, companies.NetworkFee{Currency: text(data["currency"]), Amount: amount[""], Percent: percent}))
				}).SuccessMessage("Saved"),
		)
	})
	rows(res, func(r *FeeRow) string { return r.ID }, func(r *FeeRow) string { return r.Company + " " + r.Email }, func(ctx *filament.Context) ([]*FeeRow, error) {
		if !may(ctx) {
			return nil, errors.New("not allowed")
		}
		list, err := m.FeesOwed(ctx.GoContext(), 0)
		out := make([]*FeeRow, len(list))
		for i, f := range list {
			out[i] = &FeeRow{ID: strconv.FormatInt(f.CompanyID, 10) + "-" + f.Currency, Company: f.Company, Email: f.Email, Jobs: f.Jobs,
				Due: payment.FormatMoney(f.Amount, f.Currency), f: f}
		}
		return out, err
	})
	return res
}

func currencyField(currencies []string) forms.Component {
	if len(currencies) == 0 {
		return forms.TextInput("currency").Label("Currency").Required()
	}
	of := map[string]string{}
	for _, c := range currencies {
		of[c] = c
	}
	return forms.Select("currency").Label("Currency").Required().Options(of)
}

// feeText is a fee in words, "" for none.
func feeText(f companies.NetworkFee) string {
	var out []string
	if f.Amount > 0 {
		out = append(out, payment.FormatMoney(f.Amount, f.Currency))
	}
	if f.Percent > 0 {
		out = append(out, strconv.FormatFloat(f.Percent, 'f', -1, 64)+"%")
	}
	return strings.Join(out, " + ")
}

// feeStat is what a company owes the platform, and the fee.
func feeStat(ctx context.Context, m *companies.Manager, companyID int64) (value, why string, err error) {
	owed, err := m.FeesOwed(ctx, companyID)
	if err != nil {
		return "", "", err
	}
	n, err := m.Network(ctx, companyID)
	if err != nil {
		return "", "", err
	}
	f, err := m.NetworkFee(ctx, n.Currency)
	if err != nil {
		return "", "", err
	}
	by := map[string]int64{}
	for _, o := range owed {
		by[o.Currency] += o.Amount
	}
	if t := feeText(f); t != "" {
		return moneyList(by), fmt.Sprintf("%s for each order from a shop nearby that you deliver", t), nil
	}
	return moneyList(by), "Orders from shops nearby are free of fees now", nil
}
