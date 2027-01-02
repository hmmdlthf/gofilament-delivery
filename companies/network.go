package companies

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// The network lets a shop reach companies it never met. A company says where
// its drivers wait, how far they go to collect, and its prices; a shop asks
// for the companies near an order (Nearby) and offers it to the first
// (SendNearby). One that says no, or doesn't answer in time
// (ExpireOffers), is a Declined record like any other: the shop then calls
// SendNearby again with the record's SearchAt, and the next one is asked.

// Base is where a company's drivers wait.
type Base struct {
	ID                            int64
	Name                          string
	Latitude, Longitude, RadiusKM float64
}

// Network is how a company takes part in the network.
type Network struct {
	On       bool
	Currency string
	Prices   Prices
	Bases    []Base
}

// Network returns how a company takes part.
func (m *Manager) Network(ctx context.Context, companyID int64) (*Network, error) {
	n := &Network{Bases: []Base{}}
	var raw []byte
	err := m.db.QueryRowContext(ctx, `SELECT network, currency, network_prices FROM delivery_companies WHERE id = $1 AND courier = ''`, companyID).
		Scan(&n.On, &n.Currency, &raw)
	if err != nil {
		return nil, notFound(err)
	}
	if err := json.Unmarshal(raw, &n.Prices); err != nil {
		return nil, err
	}
	rows, err := m.db.QueryContext(ctx, `SELECT id, name, latitude, longitude, radius_km FROM delivery_bases WHERE company_id = $1 ORDER BY lower(name), id`, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b Base
		if err := rows.Scan(&b.ID, &b.Name, &b.Latitude, &b.Longitude, &b.RadiusKM); err != nil {
			return nil, err
		}
		n.Bases = append(n.Bases, b)
	}
	return n, rows.Err()
}

// SetNetwork changes a company's prices for the network and whether it takes
// jobs from it. Jobs it already has keep their price.
func (m *Manager) SetNetwork(ctx context.Context, companyID int64, on bool, currency string, p Prices) error {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if len(currency) != 3 {
		return delivery.Error("Choose a currency.")
	}
	if err := p.check(); err != nil {
		return err
	}
	b, _ := json.Marshal(p)
	return m.one(ctx, `UPDATE delivery_companies SET network = $2, currency = $3, network_prices = $4 WHERE id = $1 AND courier = ''`,
		companyID, on, currency, string(b))
}

// maxBases and maxRadius keep a company's reach believable.
const (
	maxBases  = 100
	maxRadius = 200
)

// AddBase adds a place a company's drivers collect around.
func (m *Manager) AddBase(ctx context.Context, companyID int64, b Base) error {
	b.Name = strings.TrimSpace(b.Name)
	switch {
	case b.Name == "":
		return delivery.Error("Enter a name for the place.")
	case !validPoint(b.Latitude, b.Longitude):
		return delivery.Error("This isn't a place on the map.")
	case !(b.RadiusKM > 0 && b.RadiusKM <= maxRadius):
		return delivery.Error("Enter how far your drivers go to collect, up to 200 km.")
	}
	return m.tx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM delivery_companies WHERE id = $1 AND courier = '' FOR UPDATE`, companyID).Scan(new(int)); err != nil {
			return notFound(err)
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_bases WHERE company_id = $1`, companyID).Scan(&n); err != nil {
			return err
		}
		if n >= maxBases {
			return delivery.Error("That is too many places.")
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO delivery_bases (company_id, name, latitude, longitude, radius_km, created_at) VALUES ($1, $2, $3, $4, $5, $6)`,
			companyID, b.Name, b.Latitude, b.Longitude, b.RadiusKM, m.o.Now())
		return err
	})
}

// RemoveBase takes a place away.
func (m *Manager) RemoveBase(ctx context.Context, companyID, id int64) error {
	return m.one(ctx, `DELETE FROM delivery_bases WHERE id = $1 AND company_id = $2`, id, companyID)
}

// ------------------------------------------------------------ places

func validPoint(lat, lng float64) bool {
	return lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180 && (lat != 0 || lng != 0)
}

// points finds a place in what people copy from a map: "6.9271, 79.8612",
// or a long Google Maps link. The pin of a link comes before the middle of
// the map it shows.
var points = []*regexp.Regexp{
	regexp.MustCompile(`!3d(-?\d{1,2}(?:\.\d+)?)!4d(-?\d{1,3}(?:\.\d+)?)`),
	regexp.MustCompile(`[?&](?:q|query|ll|destination)=(?:loc:)?(-?\d{1,2}(?:\.\d+)?)(?:,|%2C)[+ ]?(-?\d{1,3}(?:\.\d+)?)`),
	regexp.MustCompile(`@(-?\d{1,2}(?:\.\d+)?),(-?\d{1,3}(?:\.\d+)?)`),
	regexp.MustCompile(`^\(?\s*(-?\d{1,2}(?:\.\d+)?)\s*[, ]\s*(-?\d{1,3}(?:\.\d+)?)\s*\)?$`),
}

// ParsePoint reads a latitude and longitude.
func ParsePoint(s string) (lat, lng float64, err error) {
	s = strings.TrimSpace(s)
	for _, re := range points {
		if f := re.FindStringSubmatch(s); f != nil {
			lat, _ = strconv.ParseFloat(f[1], 64)
			lng, _ = strconv.ParseFloat(f[2], 64)
			if validPoint(lat, lng) {
				return lat, lng, nil
			}
		}
	}
	return 0, 0, delivery.Error("Enter the latitude and longitude, such as 6.9271, 79.8612. In Google Maps, hold a finger on the place (or right-click it) and copy the numbers.")
}

// Distance is how far two places are from each other in a straight line, in
// kilometres.
func Distance(lat1, lng1, lat2, lng2 float64) float64 {
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	a := math.Pow(math.Sin(rad(lat2-lat1)/2), 2) + math.Cos(rad(lat1))*math.Cos(rad(lat2))*math.Pow(math.Sin(rad(lng2-lng1)/2), 2)
	return 2 * 6371 * math.Asin(math.Min(1, math.Sqrt(a)))
}

// words are the words of an address, one space apart and around them.
func words(s string) string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
	return " " + strings.Join(f, " ") + " "
}

// ForAddress is the price of an address: of its area when that has one, of
// the longest area named in the address, or of everywhere else. The network
// uses it, as a shop's names for its areas aren't the company's.
func (p Prices) ForAddress(area, address string) (int64, bool) {
	for a, v := range p {
		if words(a) != "  " && words(a) == words(area) {
			return v, true
		}
	}
	in, best := words(address), ""
	for a := range p {
		w := words(a)
		if w != "  " && strings.Contains(in, w) && (len(a) > len(best) || len(a) == len(best) && a < best) {
			best = a
		}
	}
	v, ok := p[best]
	return v, ok
}

// ------------------------------------------------------------ finding a company

// Search is what a shop looks for.
type Search struct {
	Shop Shop
	// Latitude and Longitude are where to collect.
	Latitude, Longitude float64
	// Area and Address are where it goes, and Collect what the customer
	// pays the driver.
	Area, Address string
	Collect       int64
	// MaxFee is the most the shop pays for a delivery (0: any price), and
	// MaxCash the most of its money a company it has no agreement with may
	// hold, with this order's.
	MaxFee, MaxCash int64
}

// Near is a company that can take a job.
type Near struct {
	CompanyID int64
	Company   string
	Fee       int64
	// KM is how far its nearest base is.
	KM float64

	prices []byte
	link   int64
	// network is that the two have no agreement
	network bool
}

// Nearby finds the companies that can take a job now, the nearest first and
// the cheaper one among those about as near. Each is active, has a driver on
// duty, collects that far and has a price for the address. ref and searchAt
// leave out those that said no since a search began. The error is a
// delivery.Error that says why when there are none.
func (m *Manager) Nearby(ctx context.Context, s Search, ref string, searchAt time.Time) ([]Near, error) {
	if !validPoint(s.Latitude, s.Longitude) {
		return nil, delivery.Error("Enter where your branch is (latitude and longitude) to find delivery companies nearby.")
	}
	// A shop's own agreement keeps its prices. A company that was only
	// invited, or that either side stopped working with, isn't asked.
	rows, err := m.db.QueryContext(ctx, `
		SELECT c.id, c.name, c.network_prices, c.busy, c.busy_percent, b.latitude, b.longitude, b.radius_km,
		       COALESCE(l.id, 0), COALESCE(l.network, TRUE), COALESCE(l.prices, '{}'),
		       COALESCE((SELECT SUM(j.collect) FROM delivery_jobs j LEFT JOIN delivery_statements st ON st.id = j.statement_id
		                 JOIN delivery_links jl ON jl.id = j.link_id
		                 WHERE jl.company_id = c.id AND jl.shop_id = $1 AND j.status IN ('offered', 'ready', 'assigned', 'out', 'delivered')
		                   AND st.settled_at IS NULL), 0)
		FROM delivery_companies c
		JOIN delivery_bases b ON b.company_id = c.id
		LEFT JOIN LATERAL (SELECT * FROM delivery_links x WHERE x.company_id = c.id AND x.shop_id = $1 ORDER BY x.id DESC LIMIT 1) l ON TRUE
		WHERE c.network AND c.status = 'active' AND c.courier = '' AND upper(c.currency) = upper($2)
		  AND COALESCE(l.status, 'active') = 'active'
		  AND EXISTS (SELECT 1 FROM delivery_company_members d WHERE d.company_id = c.id AND d.role = 'driver' AND d.active AND d.on_duty)
		  AND NOT EXISTS (SELECT 1 FROM delivery_jobs j WHERE j.company_id = c.id AND j.shop_id = $1 AND j.ref = $3
		                  AND j.status = 'declined' AND j.search_at = $4)`, s.Shop.ID, s.Shop.Currency, ref, searchAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[int64]Near{}
	var far, area, price, cash bool
	for rows.Next() {
		var n Near
		var lat, lng, radius float64
		var agreed []byte
		var held int64
		var busy Busy
		if err := rows.Scan(&n.CompanyID, &n.Company, &n.prices, &busy.Hours, &busy.Percent, &lat, &lng, &radius, &n.link, &n.network, &agreed, &held); err != nil {
			return nil, err
		}
		if n.KM = Distance(s.Latitude, s.Longitude, lat, lng); n.KM > radius {
			far = true
			continue
		}
		use := n.prices
		if !n.network {
			use = agreed
		}
		var p Prices
		if err := json.Unmarshal(use, &p); err != nil {
			return nil, err
		}
		fee, ok := p.For(s.Area)
		if n.network {
			fee, ok = p.ForAddress(s.Area, s.Address)
			fee = busy.Of(fee, m.local(s.Shop.Currency))
		}
		switch {
		case !ok:
			area = true
			continue
		case s.MaxFee > 0 && fee > s.MaxFee:
			price = true
			continue
		case n.network && s.Collect > 0 && held+s.Collect > s.MaxCash:
			cash = true
			continue
		}
		n.Fee = fee
		if old, ok := found[n.CompanyID]; !ok || n.KM < old.KM {
			found[n.CompanyID] = n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Near, 0, len(found))
	for _, n := range found {
		out = append(out, n)
	}
	// within the same two kilometres the price decides
	slices.SortFunc(out, func(a, b Near) int {
		return cmp.Or(cmp.Compare(math.Floor(a.KM/2), math.Floor(b.KM/2)), cmp.Compare(a.Fee, b.Fee), cmp.Compare(a.KM, b.KM), cmp.Compare(a.CompanyID, b.CompanyID))
	})
	if len(out) > 0 {
		return out, nil
	}
	switch {
	case cash:
		return nil, delivery.Error("The delivery companies nearby would hold more of your money than you allow. Raise the limit in the settings, settle a statement, or ask the customer to pay first.")
	case price:
		return nil, delivery.Error("Every delivery company nearby charges more than you allow.")
	case area:
		return nil, delivery.Error("No delivery company nearby goes to this address.")
	case far:
		return nil, delivery.Error("No delivery company collects from your branch.")
	}
	return nil, delivery.Error("No delivery company nearby is free to take this order.")
}

// SendNearby offers a job to the nearest company that can take it. It may
// answer until wait has passed. in.LinkID is not used. searchAt is the zero
// time for a new search, or the SearchAt of the record that was declined.
// before, when set, runs with the company's link once it is known and
// before it is offered anything: an error there stops it.
func (m *Manager) SendNearby(ctx context.Context, s Search, in Offer, searchAt time.Time, wait time.Duration, before func(link int64, n Near) error) (*Record, error) {
	again := !searchAt.IsZero()
	if !again {
		// as the database keeps it, so that it is found again
		searchAt = m.o.Now().Truncate(time.Microsecond)
	}
	s.Area, s.Address, s.Collect = in.Job.Area, in.Job.Address, in.Job.Collect
	list, err := m.Nearby(ctx, s, in.Ref, searchAt)
	if refused := delivery.Error(""); again && errors.As(err, &refused) {
		// why the others can't says nothing of those that were asked
		return nil, delivery.Error("No other delivery company nearby can take this order.")
	}
	if err != nil {
		return nil, err
	}
	n := list[0]
	if n.link, err = m.networkLink(ctx, s.Shop, n); err != nil {
		return nil, err
	}
	if before != nil {
		if err := before(n.link, n); err != nil {
			return nil, err
		}
	}
	in.LinkID, in.fee, in.search, in.answer, in.platform = n.link, &n.Fee, &searchAt, nil, 0
	if n.network {
		f, err := m.NetworkFee(ctx, s.Shop.Currency)
		if err != nil {
			return nil, err
		}
		in.platform = f.Of(n.Fee)
	}
	if wait > 0 {
		until := m.o.Now().Add(wait).Truncate(time.Microsecond)
		in.answer = &until
	}
	return m.Offer(ctx, s.Shop.ID, in)
}

// networkLink is the link jobs of a shop go to a company with. The network
// makes one the first time, and keeps its prices as the company's are.
func (m *Manager) networkLink(ctx context.Context, shop Shop, n Near) (int64, error) {
	if n.link != 0 {
		_, err := m.db.ExecContext(ctx, `UPDATE delivery_links SET prices = $2, shop_name = $3 WHERE id = $1 AND network`, n.link, string(n.prices), shop.Name)
		return n.link, err
	}
	// two orders of a shop may come first at the same time
	var id int64
	err := m.db.QueryRowContext(ctx, `INSERT INTO delivery_links (company_id, shop_id, shop_name, currency, status, prices, network, created_at)
		VALUES ($1, $2, $3, $4, 'active', $5, TRUE, $6)
		ON CONFLICT (company_id, shop_id) WHERE status <> 'ended' DO UPDATE SET shop_name = EXCLUDED.shop_name RETURNING id`,
		n.CompanyID, shop.ID, shop.Name, shop.Currency, string(n.prices), m.o.Now()).Scan(&id)
	return id, err
}

// ExpireOffers takes jobs back from companies that didn't answer in time, up
// to limit at once. Their shops hear of it as of any job that was declined.
// Call it every minute or so.
func (m *Manager) ExpireOffers(ctx context.Context, limit int) error {
	rows, err := m.db.QueryContext(ctx, `SELECT id FROM delivery_jobs WHERE status = 'offered' AND answer_by < $1 ORDER BY answer_by LIMIT $2`, m.o.Now(), limit)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		_, err := m.step(ctx, step{from: []delivery.Status{delivery.Offered}, to: Declined, theirs: true,
			where: `j.id = $1`, keys: 1, set: `reason = $2`, args: []any{id, NoAnswer}, refuse: "This job was already answered."})
		// answered, or taken back, just now
		if refused := delivery.Error(""); err != nil && !errors.As(err, &refused) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// NoAnswer is the reason of a job taken back by ExpireOffers.
const NoAnswer = "No answer in time"
