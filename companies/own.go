package companies

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// A company also delivers for customers who don't use the app: a shop with
// another till, an office, a person. Such a customer is a Link the company
// makes and prices itself (Link.Own). Its jobs are typed in by a manager
// (AddJob) or sent by the customer from a page of theirs (SendJob), and go
// through the same board, drivers and statements as any other. As there is
// no shop that says when one leaves, the driver or a manager does
// (CollectJob).

// ownPrefix begins the shop id of a company's own customers, so that no app
// takes their jobs for its own. Shop ids of an app must not begin with it.
const ownPrefix = "own:"

// roadFactor makes a road of a straight line, which is what two places on
// the map give.
const roadFactor = 1.3

// Customer is a customer of a company's own.
type Customer struct {
	ID int64
	// Name and Phone are who they are, Address and the place where drivers
	// collect.
	Name, Phone, Address string
	// Latitude and Longitude are zero when not known.
	Latitude, Longitude float64
	Currency            string
	Prices              Prices
	// KMPrice is added for each kilometre after FreeKM.
	KMPrice int64
	FreeKM  float64
	// Proof is what drivers must show for their deliveries.
	Proof delivery.ProofKind
	// Key is the secret part of their page's address ("": they have none).
	Key string
	// Owed is cash collected and not on a statement yet, and Charges the
	// company's for the same jobs.
	Owed, Charges int64
}

func (c *Customer) check() error {
	c.Name, c.Phone, c.Address = clip(c.Name), clip(c.Phone), clip(c.Address)
	c.Currency = strings.ToUpper(strings.TrimSpace(c.Currency))
	switch {
	case c.Name == "":
		return delivery.Error("Enter the customer's name.")
	case len(c.Currency) != 3:
		return delivery.Error("Choose a currency.")
	case c.KMPrice < 0 || !(c.FreeKM >= 0 && c.FreeKM <= 10000):
		return delivery.Error("A price can't be less than zero.")
	case (c.Latitude != 0 || c.Longitude != 0) && !validPoint(c.Latitude, c.Longitude):
		return delivery.Error("This isn't a place on the map.")
	case c.Proof != "" && c.Proof != delivery.PhotoProof && c.Proof != delivery.SignatureProof:
		return fmt.Errorf("companies: no proof %q for a company's own customer", c.Proof)
	}
	return c.Prices.check()
}

// place is the customer's point for the database.
func (c *Customer) place() (lat, lng sql.NullFloat64) {
	on := validPoint(c.Latitude, c.Longitude)
	return sql.NullFloat64{Float64: c.Latitude, Valid: on}, sql.NullFloat64{Float64: c.Longitude, Valid: on}
}

func secret() (string, error) {
	b := make([]byte, 20)
	_, err := rand.Read(b)
	return hex.EncodeToString(b), err
}

// AddCustomer adds a customer of a company's own. The company must be
// approved.
func (m *Manager) AddCustomer(ctx context.Context, companyID int64, c Customer) (int64, error) {
	if err := c.check(); err != nil {
		return 0, err
	}
	id, err := secret()
	if err != nil {
		return 0, err
	}
	lat, lng := c.place()
	p, _ := json.Marshal(c.Prices)
	err = m.db.QueryRowContext(ctx, `INSERT INTO delivery_links (company_id, shop_id, shop_name, currency, status, prices, created_at, own, phone, address, latitude, longitude, km_price, free_km, proof)
		SELECT id, $2, $3, $4, 'active', $5, $6, TRUE, $7, $8, $9, $10, $11, $12, $13 FROM delivery_companies WHERE id = $1 AND status = 'active' AND courier = '' RETURNING id`,
		companyID, ownPrefix+id, c.Name, c.Currency, string(p), m.o.Now(), c.Phone, c.Address, lat, lng, c.KMPrice, c.FreeKM, string(c.Proof)).Scan(&c.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, delivery.Error("You can add customers once your company is approved.")
	}
	return c.ID, err
}

// SetCustomer changes a customer. The currency stays once there are jobs;
// jobs there are keep their price.
func (m *Manager) SetCustomer(ctx context.Context, companyID int64, c Customer) error {
	if err := c.check(); err != nil {
		return err
	}
	lat, lng := c.place()
	p, _ := json.Marshal(c.Prices)
	return m.tx(ctx, func(tx *sql.Tx) error {
		var currency string
		var jobs bool
		if err := tx.QueryRowContext(ctx, `SELECT l.currency, EXISTS (SELECT 1 FROM delivery_jobs j WHERE j.link_id = l.id) FROM delivery_links l
			WHERE l.id = $1 AND l.company_id = $2 AND l.own AND l.status = 'active' FOR UPDATE OF l`, c.ID, companyID).Scan(&currency, &jobs); err != nil {
			return notFound(err)
		}
		if jobs && currency != c.Currency {
			return delivery.Error("The currency can't change any more, as this customer has deliveries.")
		}
		_, err := tx.ExecContext(ctx, `UPDATE delivery_links SET shop_name = $2, currency = $3, prices = $4, phone = $5, address = $6,
			latitude = $7, longitude = $8, km_price = $9, free_km = $10, proof = $11 WHERE id = $1`,
			c.ID, c.Name, c.Currency, string(p), c.Phone, c.Address, lat, lng, c.KMPrice, c.FreeKM, string(c.Proof))
		return err
	})
}

// SetPage gives a customer a page to send deliveries from, with a new
// address, or takes it away. The address they had stops working.
func (m *Manager) SetPage(ctx context.Context, companyID, id int64, on bool) (key string, err error) {
	if on {
		if key, err = secret(); err != nil {
			return "", err
		}
	}
	return key, m.one(ctx, `UPDATE delivery_links SET send_key = $3 WHERE id = $1 AND company_id = $2 AND own AND status = 'active'`, id, companyID, key)
}

// EndCustomer takes a customer off the list. Their money must be on a
// statement, as they aren't listed any more.
func (m *Manager) EndCustomer(ctx context.Context, companyID, id int64) error {
	c, err := m.customer(ctx, companyID, id)
	if err != nil {
		return err
	}
	if c.Owed != 0 || c.Charges != 0 {
		return delivery.Error("Make a statement first: there are deliveries that aren't on one yet.")
	}
	return m.End(ctx, id, companyID, "")
}

// Customers lists a company's own customers by name.
func (m *Manager) Customers(ctx context.Context, companyID int64) ([]Customer, error) {
	return m.customers(ctx, `l.company_id = $1 AND l.status = 'active'`, companyID)
}

func (m *Manager) customers(ctx context.Context, where string, arg any) ([]Customer, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT l.id, l.shop_name, l.phone, l.address, COALESCE(l.latitude, 0), COALESCE(l.longitude, 0),
		l.currency, l.prices, l.km_price, l.free_km, l.proof, l.send_key, COALESCE(SUM(j.collect), 0), COALESCE(SUM(j.fee), 0)
		FROM delivery_links l LEFT JOIN delivery_jobs j ON j.link_id = l.id AND j.status = 'delivered' AND j.statement_id IS NULL
		WHERE l.own AND `+where+` GROUP BY l.id ORDER BY lower(l.shop_name), l.id`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Customer{}
	for rows.Next() {
		var c Customer
		var p []byte
		if err := rows.Scan(&c.ID, &c.Name, &c.Phone, &c.Address, &c.Latitude, &c.Longitude, &c.Currency, &p, &c.KMPrice, &c.FreeKM, &c.Proof, &c.Key, &c.Owed, &c.Charges); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(p, &c.Prices); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (m *Manager) customer(ctx context.Context, companyID, id int64) (*Customer, error) {
	list, err := m.Customers(ctx, companyID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], nil
		}
	}
	return nil, delivery.ErrNotFound
}

// StateCustomer puts what a company and its own customer owe each other on
// a statement, and SettleCustomer records that it was paid. For a shop of
// the app, the shop does both.
func (m *Manager) StateCustomer(ctx context.Context, companyID, id int64) (*Statement, error) {
	shop, err := m.ownShop(ctx, `l.id = $1`, companyID, id)
	if err != nil {
		return nil, err
	}
	s, err := m.MakeStatement(ctx, shop, id)
	var refused delivery.Error
	if errors.As(err, &refused) {
		return nil, delivery.Error("There is nothing to settle with this customer.")
	}
	return s, err
}

func (m *Manager) SettleCustomer(ctx context.Context, companyID, statementID int64, reference string) error {
	shop, err := m.ownShop(ctx, `l.id = (SELECT link_id FROM delivery_statements WHERE id = $1)`, companyID, statementID)
	if err != nil {
		return err
	}
	return m.Settle(ctx, shop, statementID, reference)
}

func (m *Manager) ownShop(ctx context.Context, where string, companyID, id int64) (string, error) {
	var shop string
	err := m.db.QueryRowContext(ctx, `SELECT l.shop_id FROM delivery_links l WHERE l.own AND l.company_id = $2 AND `+where, id, companyID).Scan(&shop)
	return shop, notFound(err)
}

// ------------------------------------------------------------ their deliveries

// NewJob is a delivery for a company's own customer.
type NewJob struct {
	CustomerID int64
	// Receiver, Phone and Address are who it goes to.
	Receiver, Phone, Address, Area string
	Items                          []string
	Note                           string
	// Collect is what the receiver pays the driver.
	Collect int64
	Due     *time.Time
	// KM is the distance, when it is known. Otherwise it is worked out from
	// the customer's place and this one (zero: not known).
	KM                  float64
	Latitude, Longitude float64
	// Charge is the price when a manager sets it, instead of the customer's
	// prices.
	Charge *int64
}

// distance is how far a delivery goes by road, or nil.
func (c *Customer) distance(in NewJob) *float64 {
	km := in.KM
	if km <= 0 && validPoint(c.Latitude, c.Longitude) && validPoint(in.Latitude, in.Longitude) {
		km = Distance(c.Latitude, c.Longitude, in.Latitude, in.Longitude) * roadFactor
	}
	if !(km > 0 && km <= 2000) {
		return nil
	}
	km = math.Round(km*10) / 10
	return &km
}

// Price is what a delivery of a customer costs before busy hours, and false
// when there is no price for its area.
func (c *Customer) Price(area, address string, km *float64) (int64, bool) {
	v, ok := c.Prices.ForAddress(area, address)
	if km != nil {
		v += int64(math.Round(math.Max(0, *km-c.FreeKM) * float64(c.KMPrice)))
	}
	return v, ok
}

// AddJob adds a delivery a manager typed in. It is accepted at once.
func (m *Manager) AddJob(ctx context.Context, companyID int64, in NewJob) (*Record, error) {
	c, err := m.customer(ctx, companyID, in.CustomerID)
	if err != nil {
		return nil, err
	}
	if in.Charge == nil && c.KMPrice > 0 && c.distance(in) == nil {
		return nil, delivery.Error("This customer pays by distance. Enter the kilometres, where it goes on the map, or the charge.")
	}
	return m.addJob(ctx, companyID, c, in, delivery.Ready)
}

func (m *Manager) addJob(ctx context.Context, companyID int64, c *Customer, in NewJob, status delivery.Status) (*Record, error) {
	in.Receiver, in.Phone, in.Address, in.Note = clip(in.Receiver), clip(in.Phone), clip(in.Address), clip(in.Note)
	const most = 1_000_000_000_00
	switch {
	case in.Receiver == "":
		return nil, delivery.Error("Enter who it goes to.")
	case in.Address == "":
		return nil, delivery.Error("Enter the address it goes to.")
	case in.Collect < 0 || in.Collect > most || in.Charge != nil && (*in.Charge < 0 || *in.Charge > most):
		return nil, delivery.Error("This amount isn't right.")
	}
	items := []string{}
	for _, i := range in.Items {
		if i = clip(i); i != "" && len(items) < 100 {
			items = append(items, i)
		}
	}
	km := c.distance(in)
	fee := in.Charge
	if fee == nil {
		v, ok := c.Price(in.Area, in.Address, km)
		if !ok {
			return nil, delivery.Error("There is no price for this address. Add one for the area or for everywhere else.")
		}
		busy, err := m.Busy(ctx, companyID)
		if err != nil {
			return nil, err
		}
		v = busy.Of(v, m.local(c.Currency))
		fee = &v
	}
	var id int64
	err := m.tx(ctx, func(tx *sql.Tx) error {
		var n int64
		// one at a time, as the numbers follow each other
		err := tx.QueryRowContext(ctx, `UPDATE delivery_companies SET own_number = own_number + 1 WHERE id = $1 AND status = 'active' RETURNING own_number`, companyID).Scan(&n)
		if errors.Is(err, sql.ErrNoRows) {
			return delivery.Error("This company can't take deliveries now.")
		}
		if err != nil {
			return err
		}
		ref := strconv.FormatInt(n, 10)
		body, err := json.Marshal(delivery.Job{Number: "D-" + ref, Shop: c.Name, PickupAddress: c.Address, PickupPhone: c.Phone, Customer: in.Receiver,
			Phone: in.Phone, Address: in.Address, Area: clip(in.Area), Items: items, Note: in.Note, Currency: c.Currency, Due: in.Due})
		if err != nil {
			return err
		}
		// their own feed is not read by anyone: it is seen already
		err = tx.QueryRowContext(ctx, `INSERT INTO delivery_jobs (link_id, company_id, shop_id, ref, status, collect, fee, proof, due_at, body, created_at, km, change, seen)
			SELECT l.id, l.company_id, l.shop_id, $3, $4, $5, $6, l.proof, $7, $8, $9, $10, n, n
			FROM delivery_links l, (SELECT nextval('delivery_jobs_seq') AS n) s WHERE l.id = $1 AND l.company_id = $2 AND l.own AND l.status = 'active' RETURNING id`,
			c.ID, companyID, ref, string(status), in.Collect, *fee, in.Due, string(body), m.o.Now(), km).Scan(&id)
		return notFound(err)
	})
	if err != nil {
		return nil, err
	}
	return m.record(ctx, id)
}

// SetCharge changes what a company charges its own customer for a delivery
// that isn't on a statement yet.
func (m *Manager) SetCharge(ctx context.Context, companyID, id, charge int64) error {
	if charge < 0 {
		return delivery.Error("A price can't be less than zero.")
	}
	err := m.one(ctx, `UPDATE delivery_jobs j SET fee = $3,
			driver_pay = CASE WHEN j.status = 'delivered' AND j.settlement_id IS NULL THEN `+driverPay("$3::bigint")+` ELSE j.driver_pay END
		FROM delivery_links l WHERE l.id = j.link_id AND l.own AND j.id = $2 AND j.company_id = $1 AND j.statement_id IS NULL
			AND j.status NOT IN ('declined', 'cancelled')`, companyID, id, charge)
	if errors.Is(err, delivery.ErrNotFound) {
		return delivery.Error("This charge can't be changed any more.")
	}
	return err
}

// CollectJob says a delivery of a company's own customer was collected and
// is on the road. driverID 0 is a manager.
func (m *Manager) CollectJob(ctx context.Context, companyID, driverID, id int64) (*Record, error) {
	return m.step(ctx, step{from: []delivery.Status{delivery.Assigned}, to: delivery.Out, theirs: true,
		where: `j.company_id = $1 AND j.id = $2 AND ($3::bigint = 0 OR j.driver_id = $3::bigint)`, set: `out_at = $4::timestamptz`,
		args: []any{companyID, id, driverID, m.o.Now()}, keys: 3, refuse: "Give this delivery to a driver first.",
		check: func(_ *sql.Tx, r *Record) error {
			if !r.Own() {
				return delivery.Error("The shop says when this order leaves.")
			}
			return nil
		}})
}

// Own is that the job is of a customer of the company's own.
func (r *Record) Own() bool { return strings.HasPrefix(r.ShopID, ownPrefix) }

// OwnJobs are the deliveries of a company's own customers, newest first,
// and how many there are. search looks in their number, names and address.
func (m *Manager) OwnJobs(ctx context.Context, companyID int64, search string, page, size int) ([]Record, int, error) {
	const where = `j.company_id = $1 AND j.shop_id LIKE '` + ownPrefix + `%' AND ($2 = '' OR strpos(lower(concat_ws(' ',
		j.body->>'number', j.body->>'shop', j.body->>'customer', j.body->>'phone', j.body->>'address')), $2) > 0)`
	search = strings.ToLower(strings.TrimSpace(search))
	var n int
	if err := m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_jobs j WHERE `+where, companyID, search).Scan(&n); err != nil {
		return nil, 0, err
	}
	list, err := m.records(ctx, m.db, where, `j.id DESC`, size, (max(page, 1)-1)*size, companyID, search)
	return list, n, err
}

// OwnJob is one of them.
func (m *Manager) OwnJob(ctx context.Context, companyID, id int64) (*Record, error) {
	r, err := m.record(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.CompanyID != companyID || !r.Own() {
		return nil, delivery.ErrNotFound
	}
	return r, nil
}

// ------------------------------------------------------------ the customer's page

// Page is what a customer sees on their own page.
type Page struct {
	Customer
	CompanyID             int64
	Company, CompanyPhone string
	// Jobs are their latest deliveries.
	Jobs []Record
}

// PageOf finds the page with a key.
func (m *Manager) PageOf(ctx context.Context, key string) (*Page, error) {
	if len(key) != 40 {
		return nil, delivery.ErrNotFound
	}
	list, err := m.customers(ctx, `l.send_key = $1 AND l.status = 'active'`, key)
	if err != nil {
		return nil, err
	}
	if len(list) != 1 {
		return nil, delivery.ErrNotFound
	}
	p := &Page{Customer: list[0]}
	if err := m.db.QueryRowContext(ctx, `SELECT c.id, c.name, c.phone FROM delivery_companies c JOIN delivery_links l ON l.company_id = c.id
		WHERE l.id = $1 AND c.status = 'active'`, p.ID).Scan(&p.CompanyID, &p.Company, &p.CompanyPhone); err != nil {
		return nil, notFound(err)
	}
	p.Jobs, err = m.records(ctx, m.db, `j.link_id = $1`, `j.id DESC`, 20, 0, p.ID)
	return p, err
}

// maxWaiting is how many deliveries a page may have waiting for an answer.
const maxWaiting = 50

// SendJob is a customer sending a delivery from their page. The company
// answers it on its board, and may change the charge.
func (m *Manager) SendJob(ctx context.Context, key string, in NewJob) (*Record, error) {
	p, err := m.PageOf(ctx, key)
	if err != nil {
		return nil, err
	}
	var waiting int
	if err := m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_jobs WHERE link_id = $1 AND status = 'offered'`, p.ID).Scan(&waiting); err != nil {
		return nil, err
	}
	if waiting >= maxWaiting {
		return nil, delivery.Error("Too many deliveries are waiting for an answer. Call the delivery company.")
	}
	in.CustomerID, in.Charge = p.ID, nil
	return m.addJob(ctx, p.CompanyID, &p.Customer, in, delivery.Offered)
}
