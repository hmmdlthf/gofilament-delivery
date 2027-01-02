package companies

import (
	"context"
	"database/sql"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// ------------------------------------------------------------ busy hours

// Busy is when a company charges more: hours of every day, and the
// percentage added to its price. It counts for its own customers and for
// orders of the network, not for prices agreed with a shop.
type Busy struct {
	// Hours are such as "12:00-14:00, 18:00-21:30". One past midnight
	// ("22:00-02:00") goes on into the next day.
	Hours   string
	Percent float64
}

// span is from a minute of the day until before another.
type span struct{ from, to int }

func (b Busy) spans() ([]span, error) {
	var out []span
	for _, part := range strings.FieldsFunc(b.Hours, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		from, to, ok := strings.Cut(strings.ReplaceAll(part, "–", "-"), "-")
		f, err1 := time.Parse("15:04", strings.TrimSpace(from))
		t, err2 := time.Parse("15:04", strings.TrimSpace(to))
		if !ok || err1 != nil || err2 != nil || f.Equal(t) {
			return nil, delivery.Error("Enter hours such as 12:00-14:00, 18:00-21:30.")
		}
		out = append(out, span{f.Hour()*60 + f.Minute(), t.Hour()*60 + t.Minute()})
	}
	return out, nil
}

// On is whether t is in the busy hours.
func (b Busy) On(t time.Time) bool {
	list, _ := b.spans()
	n := t.Hour()*60 + t.Minute()
	for _, s := range list {
		if s.from < s.to && n >= s.from && n < s.to || s.from > s.to && (n >= s.from || n < s.to) {
			return true
		}
	}
	return false
}

// Of is a price at t.
func (b Busy) Of(price int64, t time.Time) int64 {
	if b.Percent <= 0 || !b.On(t) {
		return price
	}
	return price + int64(math.Round(float64(price)*b.Percent/100))
}

// Busy returns a company's busy hours.
func (m *Manager) Busy(ctx context.Context, companyID int64) (Busy, error) {
	var b Busy
	err := m.db.QueryRowContext(ctx, `SELECT busy, busy_percent FROM delivery_companies WHERE id = $1`, companyID).Scan(&b.Hours, &b.Percent)
	return b, notFound(err)
}

// SetBusy changes them. Jobs the company has keep their price.
func (m *Manager) SetBusy(ctx context.Context, companyID int64, b Busy) error {
	b.Hours = strings.TrimSpace(b.Hours)
	if _, err := b.spans(); err != nil {
		return err
	}
	if !(b.Percent >= 0 && b.Percent <= 300) {
		return delivery.Error("Enter a percentage from 0 to 300.")
	}
	return m.one(ctx, `UPDATE delivery_companies SET busy = $2, busy_percent = $3 WHERE id = $1`, companyID, clip(b.Hours), b.Percent)
}

// Zone is where a currency is used (Options.Zone).
func (m *Manager) Zone(currency string) *time.Location {
	if m.o.Zone != nil {
		if z := m.o.Zone(strings.ToUpper(currency)); z != nil {
			return z
		}
	}
	return m.o.Now().Location()
}

func (m *Manager) local(currency string) time.Time { return m.o.Now().In(m.Zone(currency)) }

// ------------------------------------------------------------ drivers' pay

// SetPay changes what a driver earns of each delivery from now on: an
// amount, a percentage of what the company charges for it, or both.
func (m *Manager) SetPay(ctx context.Context, companyID, memberID, amount int64, percent float64) error {
	if amount < 0 || !(percent >= 0 && percent <= 100) {
		return delivery.Error("Enter an amount, or a percentage from 0 to 100.")
	}
	return m.one(ctx, `UPDATE delivery_company_members SET pay = $3, pay_percent = $4 WHERE id = $2 AND company_id = $1`, companyID, memberID, amount, percent)
}

// driverPay is what the driver of a job j earns when the company charges
// fee.
func driverPay(fee string) string {
	return `COALESCE((SELECT d.pay + round(` + fee + ` * d.pay_percent::numeric / 100)::bigint FROM delivery_company_members d WHERE d.id = j.driver_id), 0)`
}

// paid sets a job's pay as it is delivered; saying it again changes
// nothing.
var paid = `driver_pay = CASE WHEN j.status = 'delivered' THEN j.driver_pay ELSE ` + driverPay("j.fee") + ` END`

// DriverOwed is what a driver and the company owe each other in one
// currency: the cash of deliveries not settled yet, and the pay for them.
type DriverOwed struct {
	DriverID       int64
	Driver         string
	Currency       string
	Jobs           int64
	Collected, Pay int64
}

// Due is what the driver hands in once their pay is taken off. Below zero,
// the company pays it.
func (o DriverOwed) Due() int64 { return o.Collected - o.Pay }

// DriversOwed lists what isn't settled, by driver.
func (m *Manager) DriversOwed(ctx context.Context, companyID int64) ([]DriverOwed, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT d.id, d.name, upper(l.currency), COUNT(*), SUM(j.collect), SUM(j.driver_pay)
		FROM delivery_jobs j JOIN delivery_company_members d ON d.id = j.driver_id JOIN delivery_links l ON l.id = j.link_id
		WHERE j.company_id = $1 AND j.status = 'delivered' AND j.settlement_id IS NULL
		GROUP BY d.id, upper(l.currency) ORDER BY lower(d.name), d.id, upper(l.currency)`, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DriverOwed{}
	for rows.Next() {
		var o DriverOwed
		if err := rows.Scan(&o.DriverID, &o.Driver, &o.Currency, &o.Jobs, &o.Collected, &o.Pay); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SettleDriver records that a driver handed in the cash and got their pay.
// It is refused when that isn't what was listed any more.
func (m *Manager) SettleDriver(ctx context.Context, companyID int64, o DriverOwed) error {
	return m.tx(ctx, func(tx *sql.Tx) error {
		var id, jobs, collected, pay int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO delivery_driver_settlements (company_id, driver_id, currency, jobs, collected, pay, created_at)
			SELECT $1, id, $3, $4, $5, $6, $7 FROM delivery_company_members WHERE id = $2 AND company_id = $1 RETURNING id`,
			companyID, o.DriverID, o.Currency, o.Jobs, o.Collected, o.Pay, m.o.Now()).Scan(&id); err != nil {
			return notFound(err)
		}
		if err := tx.QueryRowContext(ctx, `WITH took AS (UPDATE delivery_jobs j SET settlement_id = $4 FROM delivery_links l
				WHERE l.id = j.link_id AND upper(l.currency) = $3 AND j.company_id = $1 AND j.driver_id = $2
				AND j.status = 'delivered' AND j.settlement_id IS NULL RETURNING j.collect, j.driver_pay)
			SELECT COUNT(*), COALESCE(SUM(collect), 0), COALESCE(SUM(driver_pay), 0) FROM took`, companyID, o.DriverID, o.Currency, id).Scan(&jobs, &collected, &pay); err != nil {
			return err
		}
		if jobs != o.Jobs || collected != o.Collected || pay != o.Pay {
			return delivery.Error("The amount has changed since. Look at it again.")
		}
		return nil
	})
}

// ------------------------------------------------------------ profit

// Earned is what a company made in a month in one currency.
type Earned struct {
	// Month is such as "2027-01".
	Month, Currency string
	Jobs            int64
	// Charges are what the customers pay for the deliveries, PlatformFees
	// and DriverPay what goes off.
	Charges, PlatformFees, DriverPay int64
}

// Profit is what is left.
func (e Earned) Profit() int64 { return e.Charges - e.PlatformFees - e.DriverPay }

// Earnings lists what a company made by month, the newest first.
func (m *Manager) Earnings(ctx context.Context, companyID int64, months int) ([]Earned, error) {
	now := m.o.Now()
	since := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, 1-months, 0)
	zone := now.Location().String()
	if zone == "Local" || zone == "" {
		// the month of the server's own clock
		_, off := now.Zone()
		zone = posixZone(off)
	}
	rows, err := m.db.QueryContext(ctx, `SELECT to_char(j.done_at AT TIME ZONE $3, 'YYYY-MM') AS month, upper(l.currency), COUNT(*), SUM(j.fee), SUM(j.platform_fee), SUM(j.driver_pay)
		FROM delivery_jobs j JOIN delivery_links l ON l.id = j.link_id
		WHERE j.company_id = $1 AND j.status = 'delivered' AND j.done_at >= $2 GROUP BY 1, 2 ORDER BY 1 DESC, 2`, companyID, since, zone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Earned{}
	for rows.Next() {
		var e Earned
		if err := rows.Scan(&e.Month, &e.Currency, &e.Jobs, &e.Charges, &e.PlatformFees, &e.DriverPay); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// posixZone names an offset for PostgreSQL, whose sign is the other way
// round.
func posixZone(seconds int) string {
	sign := "-"
	if seconds < 0 {
		sign, seconds = "+", -seconds
	}
	return "X" + sign + strconv.Itoa(seconds/3600) + ":" + strconv.Itoa(seconds%3600/60)
}
