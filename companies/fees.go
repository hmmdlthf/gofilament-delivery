package companies

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/hmmdlthf/golaravel/pkg/payment"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// NetworkFee is what the platform takes of each delivery the network brings
// a company: an amount, a percentage of the company's price, or both, and
// never more than that price. The company pays it. Jobs under an agreement
// of a shop and a company have none.
type NetworkFee struct {
	Currency string
	Amount   int64
	Percent  float64
}

// Of is the fee of a delivery the company charges price for.
func (f NetworkFee) Of(price int64) int64 {
	return min(price, f.Amount+int64(math.Round(float64(price)*f.Percent/100)))
}

// String is the fee in words, such as "LKR 20.00 + 5%"; "" for none.
func (f NetworkFee) String() string {
	var out []string
	if f.Amount > 0 {
		out = append(out, payment.FormatMoney(f.Amount, f.Currency))
	}
	if f.Percent > 0 {
		out = append(out, strconv.FormatFloat(f.Percent, 'f', -1, 64)+"%")
	}
	return strings.Join(out, " + ")
}

// NetworkFees lists the fees that are set.
func (m *Manager) NetworkFees(ctx context.Context) ([]NetworkFee, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT currency, amount, percent FROM delivery_network_fees WHERE amount > 0 OR percent > 0 ORDER BY currency`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NetworkFee{}
	for rows.Next() {
		var f NetworkFee
		if err := rows.Scan(&f.Currency, &f.Amount, &f.Percent); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// NetworkFee is the fee of a currency, nothing when none is set.
func (m *Manager) NetworkFee(ctx context.Context, currency string) (NetworkFee, error) {
	f := NetworkFee{Currency: strings.ToUpper(currency)}
	err := m.db.QueryRowContext(ctx, `SELECT amount, percent FROM delivery_network_fees WHERE currency = $1`, f.Currency).Scan(&f.Amount, &f.Percent)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return f, err
}

// SetNetworkFee changes the fee of jobs offered from now on.
func (m *Manager) SetNetworkFee(ctx context.Context, f NetworkFee) error {
	f.Currency = strings.ToUpper(strings.TrimSpace(f.Currency))
	switch {
	case len(f.Currency) != 3:
		return delivery.Error("Choose a currency.")
	case f.Amount < 0 || !(f.Percent >= 0 && f.Percent <= 100):
		return delivery.Error("Enter an amount, and a percentage from 0 to 100.")
	}
	_, err := m.db.ExecContext(ctx, `INSERT INTO delivery_network_fees (currency, amount, percent) VALUES ($1, $2, $3)
		ON CONFLICT (currency) DO UPDATE SET amount = EXCLUDED.amount, percent = EXCLUDED.percent`, f.Currency, f.Amount, f.Percent)
	return err
}

// FeesOwed are the fees of a company's delivered jobs it hasn't paid the
// platform, in one currency.
type FeesOwed struct {
	CompanyID      int64
	Company, Email string
	Currency       string
	Jobs, Amount   int64
}

const unpaidFee = `j.status = 'delivered' AND j.platform_fee > 0 AND j.platform_paid_at IS NULL`

// FeesOwed lists what companies owe the platform; one company's with its
// id, everyone's with 0.
func (m *Manager) FeesOwed(ctx context.Context, companyID int64) ([]FeesOwed, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT c.id, c.name, c.email, upper(l.currency), COUNT(*), SUM(j.platform_fee)
		FROM delivery_jobs j JOIN delivery_companies c ON c.id = j.company_id JOIN delivery_links l ON l.id = j.link_id
		WHERE `+unpaidFee+` AND ($1 = 0 OR j.company_id = $1)
		GROUP BY c.id, upper(l.currency) ORDER BY lower(c.name), c.id, upper(l.currency)`, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FeesOwed{}
	for rows.Next() {
		var f FeesOwed
		if err := rows.Scan(&f.CompanyID, &f.Company, &f.Email, &f.Currency, &f.Jobs, &f.Amount); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FeesPaid records that a company paid what it owes. It is refused when
// that isn't what was listed any more, as more was delivered since.
func (m *Manager) FeesPaid(ctx context.Context, owed FeesOwed) error {
	return m.tx(ctx, func(tx *sql.Tx) error {
		var jobs, amount int64
		if err := tx.QueryRowContext(ctx, `WITH paid AS (UPDATE delivery_jobs j SET platform_paid_at = $3 FROM delivery_links l
				WHERE l.id = j.link_id AND j.company_id = $1 AND upper(l.currency) = $2 AND `+unpaidFee+` RETURNING j.platform_fee)
			SELECT COUNT(*), COALESCE(SUM(platform_fee), 0) FROM paid`, owed.CompanyID, owed.Currency, m.o.Now()).Scan(&jobs, &amount); err != nil {
			return err
		}
		if jobs != owed.Jobs || amount != owed.Amount {
			return delivery.Error("The amount has changed since. Look at it again.")
		}
		return nil
	})
}
