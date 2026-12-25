package companies

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/courier"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// An outside courier is a company without people: an account with a courier
// service, that takes jobs through the courier's API. The account is one
// shop's own, or the platform's, which shops may use when it is Active.
//
// Its jobs go like any other company's, except that an offer is booked with
// the courier there and then (assigned) or refused, and that CheckCouriers
// and Notification bring in what the courier did.

// Encrypter keeps couriers' settings (golaravel's session.Encrypter).
type Encrypter interface {
	Encrypt(plaintext []byte) (string, error)
	Decrypt(ciphertext string) ([]byte, error)
}

const (
	// checkEvery is how often a parcel is asked about, chargeFor how long
	// after delivery the courier's charge is waited for.
	checkEvery = 30 * time.Minute
	chargeFor  = 14 * 24 * time.Hour
	// numbersFor is how long a courier's list of free numbers is used.
	numbersFor = time.Minute
	// callFor limits one talk with a courier.
	callFor = 45 * time.Second
)

type numberList struct {
	at   time.Time
	list []string
}

func (m *Manager) courier(key string) courier.Courier {
	for _, c := range m.o.Couriers {
		if c.Key() == key {
			return c
		}
	}
	return nil
}

// Couriers are the courier services this app can use.
func (m *Manager) Couriers() []courier.Courier { return m.o.Couriers }

// Account is an account with a courier.
type Account struct {
	// ID is the company's, 0 when there is no account yet.
	ID      int64
	Courier courier.Courier
	// Shop is whose it is; "" is the platform's.
	Shop, Status string
	// Hook is the secret end of the address the courier reports to.
	Hook string
	// Settings without the secret ones.
	Settings courier.Settings
	// LinkID is the asking shop's link with it, 0 when it doesn't use it.
	LinkID int64
}

// account reads an account with its settings.
func (m *Manager) account(ctx context.Context, id int64) (*Account, courier.Settings, error) {
	a := &Account{ID: id}
	var key, sealed string
	if err := m.db.QueryRowContext(ctx, `SELECT courier, owner_shop, status, hook, settings FROM delivery_companies
		WHERE id = $1 AND courier <> ''`, id).Scan(&key, &a.Shop, &a.Status, &a.Hook, &sealed); err != nil {
		return nil, nil, notFound(err)
	}
	if a.Courier = m.courier(key); a.Courier == nil {
		return nil, nil, delivery.Error("This courier is switched off.")
	}
	s, err := m.open(sealed)
	if err != nil {
		return nil, nil, err
	}
	a.Settings = maps.Clone(s)
	for _, f := range a.Courier.Fields() {
		if f.Secret {
			delete(a.Settings, f.Name)
		}
	}
	return a, s, nil
}

func (m *Manager) open(sealed string) (courier.Settings, error) {
	s := courier.Settings{}
	if sealed == "" {
		return s, nil
	}
	if m.o.Encrypter == nil {
		return nil, errors.New("companies: no Encrypter")
	}
	b, err := m.o.Encrypter.Decrypt(sealed)
	if err != nil {
		return nil, fmt.Errorf("companies: a courier's settings: %w", err)
	}
	return s, json.Unmarshal(b, &s)
}

// Accounts are a shop's own courier accounts and the platform's that it may
// use; for shop "", only the platform's. A courier without an account is
// listed too, to connect it.
func (m *Manager) Accounts(ctx context.Context, shop string) ([]Account, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT c.id, c.courier, c.owner_shop, c.status, COALESCE(l.id, 0) FROM delivery_companies c
		LEFT JOIN delivery_links l ON l.company_id = c.id AND l.shop_id = $1 AND l.status = 'active'
		WHERE c.courier <> '' AND c.settings <> '' AND (c.owner_shop = $1 OR c.owner_shop = '' AND (c.status = 'active' OR l.id IS NOT NULL))
		ORDER BY c.owner_shop = $1 DESC, c.id`, shop)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Account
	own := map[string]bool{}
	for rows.Next() {
		var a Account
		var key string
		if err := rows.Scan(&a.ID, &key, &a.Shop, &a.Status, &a.LinkID); err != nil {
			return nil, err
		}
		if a.Courier = m.courier(key); a.Courier == nil {
			continue
		}
		own[key] = own[key] || a.Shop == shop
		found = append(found, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []Account{}
	for _, c := range m.o.Couriers {
		if !own[c.Key()] {
			out = append(out, Account{Courier: c, Shop: shop})
		}
	}
	for _, a := range found {
		full, _, err := m.account(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		full.LinkID = a.LinkID
		out = append(out, *full)
	}
	return out, nil
}

// Connect saves an account with a courier after signing in to it: shop's
// own, or the platform's when shop is nil. A secret left empty keeps the
// one saved before. A shop can send with its account at once; the
// platform's waits for SetStatus.
func (m *Manager) Connect(ctx context.Context, shop *Shop, key string, in courier.Settings) (*Account, error) {
	c := m.courier(key)
	if c == nil {
		return nil, delivery.ErrNotFound
	}
	if m.o.Encrypter == nil {
		return nil, errors.New("companies: no Encrypter")
	}
	owner, status := "", Suspended
	if shop != nil {
		if shop.ID == "" {
			return nil, errors.New("companies: a shop without an id")
		}
		if shop.Currency != c.Currency() {
			return nil, delivery.Error(c.Name() + " only delivers for shops that sell in " + c.Currency() + ".")
		}
		owner, status = shop.ID, Active
	}
	var sealed string
	err := m.db.QueryRowContext(ctx, `SELECT settings FROM delivery_companies WHERE courier = $1 AND owner_shop = $2`, key, owner).Scan(&sealed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	old, err := m.open(sealed)
	if err != nil {
		old = courier.Settings{} // sealed with another key: enter them again
	}
	s := courier.Settings{}
	for _, f := range c.Fields() {
		v := in.Get(f.Name)
		if v == "" && f.Secret {
			v = old.Get(f.Name)
		}
		if v == "" {
			v = f.Default
		}
		if v == "" && f.Required {
			return nil, delivery.Error("Enter the " + f.Label + ".")
		}
		s[f.Name] = v
	}
	talk, cancel := context.WithTimeout(ctx, callFor)
	defer cancel()
	if err := c.Check(talk, s); err != nil {
		return nil, m.said(c, err)
	}
	plain, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if sealed, err = m.o.Encrypter.Encrypt(plain); err != nil {
		return nil, err
	}
	var id int64
	err = m.tx(ctx, func(tx *sql.Tx) error {
		// the email is only there to be unique: nobody signs in with it
		if err := tx.QueryRowContext(ctx, `INSERT INTO delivery_companies (name, email, status, created_at, courier, owner_shop, settings, hook)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (courier, owner_shop) WHERE courier <> '' DO UPDATE SET settings = EXCLUDED.settings, name = EXCLUDED.name RETURNING id`,
			c.Name(), "courier:"+key+":"+owner, status, m.o.Now(), key, owner, sealed, rand.Text()).Scan(&id); err != nil {
			return err
		}
		if shop == nil {
			return nil
		}
		return m.link(ctx, tx, id, *shop)
	})
	if err != nil {
		return nil, err
	}
	m.forget(id)
	a, _, err := m.account(ctx, id)
	return a, err
}

func (m *Manager) link(ctx context.Context, tx *sql.Tx, company int64, shop Shop) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO delivery_links (company_id, shop_id, shop_name, currency, status, prices, created_at)
		VALUES ($1, $2, $3, $4, 'active', '{"": 0}', $5)
		ON CONFLICT (company_id, shop_id) WHERE status <> 'ended' DO UPDATE SET shop_name = EXCLUDED.shop_name`,
		company, shop.ID, shop.Name, shop.Currency, m.o.Now())
	return err
}

// UsePlatform lets a shop send with the platform's account. The courier
// pays the platform, which owes the shop: the shop's statement says what.
func (m *Manager) UsePlatform(ctx context.Context, shop Shop, companyID int64) error {
	a, _, err := m.account(ctx, companyID)
	if err != nil {
		return err
	}
	switch {
	case a.Shop != "" || a.Status != Active:
		return delivery.ErrNotFound
	case shop.Currency != a.Courier.Currency():
		return delivery.Error(a.Courier.Name() + " only delivers for shops that sell in " + a.Courier.Currency() + ".")
	}
	return m.tx(ctx, func(tx *sql.Tx) error { return m.link(ctx, tx, companyID, shop) })
}

// Disconnect stops a shop using an account, and forgets the keys when it is
// the shop's own. What the courier still owes stays on the link.
func (m *Manager) Disconnect(ctx context.Context, shopID string, companyID int64) error {
	var link int64
	err := m.db.QueryRowContext(ctx, `SELECT l.id FROM delivery_links l JOIN delivery_companies c ON c.id = l.company_id
		WHERE l.company_id = $1 AND l.shop_id = $2 AND l.status <> 'ended' AND c.courier <> ''`, companyID, shopID).Scan(&link)
	if err != nil {
		return notFound(err)
	}
	if err := m.End(ctx, link, 0, shopID); err != nil {
		return err
	}
	_, err = m.db.ExecContext(ctx, `UPDATE delivery_companies SET settings = '' WHERE id = $1 AND owner_shop = $2`, companyID, shopID)
	return err
}

// said is a courier's error as one the screens show.
func (m *Manager) said(c courier.Courier, err error) error {
	var e courier.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &e):
		return delivery.Error(e)
	case errors.Is(err, courier.ErrUnsure), errors.Is(err, context.DeadlineExceeded):
		slog.Warn("courier: no answer", "courier", c.Key(), "error", err)
		return delivery.Error(c.Name() + " isn't answering. Try again in a few minutes.")
	case errors.Is(err, courier.ErrNotFound):
		return delivery.Error(c.Name() + " doesn't know this parcel.")
	}
	return err
}

// ------------------------------------------------------------ booking

// Parcel is what a courier needs to know besides the job.
type Parcel struct {
	// Place is the id of one of the courier's places.
	Place string `json:"place"`
	// Contents says what is in it; the job's items when empty.
	Contents string `json:"contents"`
	// Value is what it is worth, in hundredths.
	Value int64 `json:"-"`
}

// linkCourier is the account behind a shop's link, nil when it is a company
// with people.
func (m *Manager) linkCourier(ctx context.Context, shopID string, linkID int64) (*Account, courier.Settings, error) {
	var company int64
	var key string
	if err := m.db.QueryRowContext(ctx, `SELECT c.id, c.courier FROM delivery_links l JOIN delivery_companies c ON c.id = l.company_id
		WHERE l.id = $1 AND l.shop_id = $2`, linkID, shopID).Scan(&company, &key); err != nil {
		return nil, nil, notFound(err)
	}
	if key == "" {
		return nil, nil, nil
	}
	return m.account(ctx, company)
}

// LinkCourier is the courier behind a shop's link, nil when it is a company
// with people. It refuses one the platform stopped offering.
func (m *Manager) LinkCourier(ctx context.Context, shopID string, linkID int64) (courier.Courier, error) {
	a, _, err := m.linkCourier(ctx, shopID, linkID)
	if a == nil {
		return nil, err
	}
	if err == nil && a.Status != Active {
		return nil, delivery.Error(a.Courier.Name() + " isn't delivering for you now.")
	}
	return a.Courier, err
}

// book books an offered job with the courier. When it can't, the job is
// gone again.
func (m *Manager) book(ctx context.Context, a *Account, s courier.Settings, id int64, p Parcel) (*Record, error) {
	// a browser that goes away must not leave it half done
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callFor)
	defer cancel()
	r, err := m.record(ctx, id)
	if err != nil {
		return nil, err
	}
	number, err := m.bookNow(ctx, a, s, r, p)
	if err != nil {
		if errors.Is(err, courier.ErrUnsure) {
			// it may be booked: keep the number, to look before the next try
			_, _ = m.db.ExecContext(context.WithoutCancel(ctx), `UPDATE delivery_jobs SET status = 'cancelled', progress = 'unsure' WHERE id = $1`, id)
		} else {
			_, _ = m.db.ExecContext(context.WithoutCancel(ctx), `DELETE FROM delivery_jobs WHERE id = $1`, id)
		}
		m.forget(a.ID)
		return nil, m.said(a.Courier, err)
	}
	return m.step(context.WithoutCancel(ctx), step{from: []delivery.Status{delivery.Offered}, to: delivery.Assigned,
		where: `j.id = $1`, set: `number = $2, checked_at = $3::timestamptz`, args: []any{id, number, m.o.Now()}, keys: 1,
		refuse: "This order was taken back meanwhile."})
}

func (m *Manager) bookNow(ctx context.Context, a *Account, s courier.Settings, r *Record, in Parcel) (string, error) {
	c := a.Courier
	place, ok := courier.ByID(c.Places(), in.Place)
	if !ok {
		return "", courier.Error("Choose the city " + c.Name() + " delivers to.")
	}
	if err := m.clearUnsure(ctx, a, s, r); err != nil {
		return "", err
	}
	p := courier.Parcel{Reference: r.Number, Name: r.Customer, Phone: r.Phone, Address: r.Address, Place: place,
		Contents: strings.TrimSpace(in.Contents), Collect: r.Collect, Value: max(in.Value, r.Collect), Note: r.Note}
	if p.Contents == "" {
		p.Contents = strings.Join(r.Items, ", ")
	}
	p.Contents = clip(p.Contents)
	if a.Shop == "" { // the courier only knows the platform
		p.Note = strings.TrimSpace("From " + firstOf(r.Shop, r.PickupAddress) + ". " + p.Note)
	}
	if n, ok := c.(courier.Numberer); ok {
		var err error
		if p.Number, err = m.reserve(ctx, a, s, n, r.ID); err != nil {
			return "", err
		}
	}
	number, err := c.Book(ctx, s, p)
	if !errors.Is(err, courier.ErrUnsure) || p.Number == "" {
		return number, err
	}
	// no answer: ask whether it was booked
	switch _, look := c.Track(ctx, s, p.Number); {
	case look == nil:
		return p.Number, nil
	case errors.Is(look, courier.ErrNotFound):
		return "", courier.Error(c.Name() + " didn't answer, and the parcel isn't booked. Try again.")
	}
	return "", err
}

// clearUnsure takes back what an earlier try may have booked for the same
// order.
func (m *Manager) clearUnsure(ctx context.Context, a *Account, s courier.Settings, r *Record) error {
	rows, err := m.db.QueryContext(ctx, `SELECT number FROM delivery_jobs WHERE company_id = $1 AND shop_id = $2 AND ref = $3
		AND status = 'cancelled' AND progress = 'unsure' AND number <> ''`, a.ID, r.ShopID, r.Ref)
	if err != nil {
		return err
	}
	defer rows.Close()
	var numbers []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		numbers = append(numbers, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, n := range numbers {
		if err := a.Courier.Cancel(ctx, s, n); err != nil && !errors.Is(err, courier.ErrNotFound) {
			return err
		}
		if _, err := m.db.ExecContext(ctx, `UPDATE delivery_jobs SET number = '', progress = '' WHERE company_id = $1 AND number = $2`, a.ID, n); err != nil {
			return err
		}
	}
	return nil
}

// reserve gives a job a parcel number no other job has.
func (m *Manager) reserve(ctx context.Context, a *Account, s courier.Settings, n courier.Numberer, job string) (string, error) {
	for fresh := range 2 {
		m.mu.Lock()
		l := m.numbers[a.ID]
		m.mu.Unlock()
		if fresh == 1 || m.o.Now().Sub(l.at) > numbersFor {
			list, err := n.Numbers(ctx, s)
			if err != nil {
				if errors.Is(err, courier.ErrUnsure) { // nothing was booked
					return "", courier.Error(a.Courier.Name() + " isn't answering. Try again in a few minutes.")
				}
				return "", err
			}
			l = numberList{m.o.Now(), list}
			m.mu.Lock()
			m.numbers[a.ID] = l
			m.mu.Unlock()
		}
		list, err := json.Marshal(append([]string{}, l.list...))
		if err != nil {
			return "", err
		}
		number := ""
		err = m.tx(ctx, func(tx *sql.Tx) error {
			// one at a time for an account
			if _, err := tx.ExecContext(ctx, `SELECT 1 FROM delivery_companies WHERE id = $1 FOR UPDATE`, a.ID); err != nil {
				return err
			}
			err := tx.QueryRowContext(ctx, `UPDATE delivery_jobs SET number = (
					SELECT n FROM jsonb_array_elements_text($2::jsonb) WITH ORDINALITY AS f(n, i)
					WHERE n <> '' AND NOT EXISTS (SELECT 1 FROM delivery_jobs j WHERE j.company_id = $3 AND j.number = n)
					ORDER BY i LIMIT 1)
				WHERE id::text = $1 AND EXISTS (SELECT 1 FROM jsonb_array_elements_text($2::jsonb) AS f(n)
					WHERE n <> '' AND NOT EXISTS (SELECT 1 FROM delivery_jobs j WHERE j.company_id = $3 AND j.number = n))
				RETURNING number`, job, string(list), a.ID).Scan(&number)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		})
		if err != nil || number != "" {
			return number, err
		}
	}
	return "", courier.Error("There are no " + a.Courier.Name() + " parcel numbers left. Ask " + a.Courier.Name() + " for more.")
}

func (m *Manager) forget(company int64) {
	m.mu.Lock()
	delete(m.numbers, company)
	m.mu.Unlock()
}

// unbook cancels a parcel with the courier before its job is taken back.
func (m *Manager) unbook(ctx context.Context, shopID, ref string) error {
	r, err := m.openRecord(ctx, shopID, ref)
	if err != nil || r == nil || r.Courier == "" || r.Tracking == "" || r.Status == delivery.Out {
		return err // the step says what is wrong
	}
	a, s, err := m.account(ctx, r.CompanyID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, callFor)
	defer cancel()
	if err := a.Courier.Cancel(ctx, s, r.Tracking); err != nil && !errors.Is(err, courier.ErrNotFound) {
		return m.said(a.Courier, err)
	}
	m.forget(a.ID)
	return nil
}

func (m *Manager) openRecord(ctx context.Context, shopID, ref string) (*Record, error) {
	list, err := m.records(ctx, m.db, `j.shop_id = $1 AND j.ref = $2 AND j.status IN ('offered', 'ready', 'assigned', 'out')`, `j.id`, 1, 0, shopID, ref)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// Labels are the labels of a shop's booked parcels, as one PDF. They must
// all be with the same courier account.
func (m *Manager) Labels(ctx context.Context, shopID string, refs []string) ([]byte, error) {
	var company int64
	var numbers []string
	for _, ref := range refs {
		r, err := m.openRecord(ctx, shopID, ref)
		if err != nil {
			return nil, err
		}
		if r == nil || r.Courier == "" || r.Tracking == "" {
			return nil, delivery.Error("This order isn't booked with a courier.")
		}
		if company != 0 && company != r.CompanyID {
			return nil, delivery.Error("Print the labels of one courier at a time.")
		}
		company = r.CompanyID
		numbers = append(numbers, r.Tracking)
	}
	if len(numbers) == 0 {
		return nil, delivery.Error("Choose the orders to print labels for.")
	}
	a, s, err := m.account(ctx, company)
	if err != nil {
		return nil, err
	}
	l, ok := a.Courier.(courier.Labeler)
	if !ok {
		return nil, delivery.Error(a.Courier.Name() + " has no labels to print.")
	}
	ctx, cancel := context.WithTimeout(ctx, callFor)
	defer cancel()
	pdf, err := l.Labels(ctx, s, numbers)
	return pdf, m.said(a.Courier, err)
}

// RequestPickup asks the courier of an account the shop uses to come, and
// returns what it answered.
func (m *Manager) RequestPickup(ctx context.Context, shopID string, companyID int64, p courier.Pickup) (string, error) {
	if err := m.db.QueryRowContext(ctx, `SELECT 1 FROM delivery_links WHERE company_id = $1 AND shop_id = $2 AND status = 'active'`,
		companyID, shopID).Scan(new(int)); err != nil {
		return "", notFound(err)
	}
	a, s, err := m.account(ctx, companyID)
	if err != nil {
		return "", err
	}
	c, ok := a.Courier.(courier.Collector)
	if !ok {
		return "", delivery.Error(a.Courier.Name() + " can't be asked for a pickup here.")
	}
	ctx, cancel := context.WithTimeout(ctx, callFor)
	defer cancel()
	msg, err := c.RequestPickup(ctx, s, p)
	return msg, m.said(a.Courier, err)
}

// ------------------------------------------------------------ what it did

// open jobs, and delivered ones whose charge isn't known yet
const checkable = `c.courier <> '' AND c.settings <> '' AND j.number <> '' AND (j.status IN ('assigned', 'out')
	OR j.status = 'delivered' AND j.fee = 0 AND j.statement_id IS NULL AND j.done_at > $1)`

// CheckCouriers asks couriers about the parcels that weren't looked at for a
// while, at most limit. Run it every minute or so; several may run.
func (m *Manager) CheckCouriers(ctx context.Context, limit int) error {
	now := m.o.Now()
	rows, err := m.db.QueryContext(ctx, `UPDATE delivery_jobs SET checked_at = $2 WHERE id IN (
			SELECT j.id FROM delivery_jobs j JOIN delivery_companies c ON c.id = j.company_id
			WHERE `+checkable+` AND (j.checked_at IS NULL OR j.checked_at < $3)
			ORDER BY j.checked_at NULLS FIRST LIMIT $4 FOR UPDATE OF j SKIP LOCKED)
		RETURNING id, company_id`, now.Add(-chargeFor), now, now.Add(-checkEvery), limit)
	if err != nil {
		return err
	}
	defer rows.Close()
	type job struct{ id, company int64 }
	var list []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.company); err != nil {
			return err
		}
		list = append(list, j)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var errs []error
	down := map[int64]bool{} // one failure is enough to leave an account for later
	for _, j := range list {
		if down[j.company] {
			continue
		}
		if err := m.check(ctx, j.id, j.company); err != nil {
			down[j.company] = true
			errs = append(errs, fmt.Errorf("courier account %d: %w", j.company, err))
		}
	}
	return errors.Join(errs...)
}

// Notification takes a courier's message that a parcel changed. It only
// says which one: the courier is asked what happened. hook is Account.Hook.
func (m *Manager) Notification(ctx context.Context, hook string, body []byte) error {
	var company, job int64
	var key string
	if hook == "" {
		return delivery.ErrNotFound
	}
	if err := m.db.QueryRowContext(ctx, `SELECT id, courier FROM delivery_companies WHERE hook = $1`, hook).Scan(&company, &key); err != nil {
		return notFound(err)
	}
	n, ok := m.courier(key).(courier.Notifier)
	if !ok {
		return delivery.ErrNotFound
	}
	number, err := n.ReadNotification(body)
	if err != nil {
		return delivery.Error("This isn't a status update.")
	}
	err = m.db.QueryRowContext(ctx, `SELECT j.id FROM delivery_jobs j JOIN delivery_companies c ON c.id = j.company_id
		WHERE `+checkable+` AND j.company_id = $2 AND j.number = $3`, m.o.Now().Add(-chargeFor), company, number).Scan(&job)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // a parcel that wasn't sent from here, or is finished
	}
	if err != nil {
		return err
	}
	return m.check(ctx, job, company)
}

// check asks the courier about one job and records the answer.
func (m *Manager) check(ctx context.Context, id, company int64) error {
	a, s, err := m.account(ctx, company)
	if err != nil {
		return err
	}
	r, err := m.record(ctx, id)
	if err != nil {
		return err
	}
	talk, cancel := context.WithTimeout(ctx, callFor)
	defer cancel()
	t, err := a.Courier.Track(talk, s, r.Tracking)
	if errors.Is(err, courier.ErrNotFound) {
		t, err = &courier.Tracking{State: courier.Moving, Label: a.Courier.Name() + " doesn't know this parcel"}, nil
	}
	if err != nil {
		return err
	}
	if r.Status == delivery.Delivered {
		if t.Charge == 0 || t.State != courier.Delivered {
			return nil
		}
		_, err := m.step(ctx, step{from: []delivery.Status{delivery.Delivered}, to: delivery.Delivered, theirs: true,
			where: `j.id = $1 AND j.statement_id IS NULL`, set: `fee = $2::bigint`, args: []any{id, t.Charge}, keys: 1, refuse: "gone"})
		return ignoreGone(err)
	}
	progress := t.Label
	if t.Reason != "" && !strings.EqualFold(t.Reason, t.Label) {
		progress += ": " + t.Reason
	}
	progress = clip(progress)
	if r.Status == delivery.Out {
		switch t.State {
		case courier.Delivered:
			_, err := m.step(ctx, step{from: []delivery.Status{delivery.Out}, to: delivery.Delivered, theirs: true, where: `j.id = $1`,
				set:  `done_at = $2::timestamptz, reason = '', fee = CASE WHEN $3::bigint > 0 THEN $3::bigint ELSE j.fee END, progress = $4`,
				args: []any{id, m.o.Now(), t.Charge, progress}, keys: 1, refuse: "gone"})
			return ignoreGone(err)
		case courier.Returned:
			_, err := m.step(ctx, step{from: []delivery.Status{delivery.Out}, to: delivery.Failed, theirs: true, where: `j.id = $1`,
				set: `done_at = $2::timestamptz, reason = $3, progress = $3`, args: []any{id, m.o.Now(), progress}, keys: 1, refuse: "gone"})
			return ignoreGone(err)
		}
	}
	// a job that hasn't left the shop's books yet waits for HandOver
	_, err = m.db.ExecContext(ctx, `UPDATE delivery_jobs SET progress = $2 WHERE id = $1 AND status IN ('assigned', 'out')`, id, progress)
	return err
}

// ignoreGone drops the refusal of a job that changed meanwhile.
func ignoreGone(err error) error {
	if errors.Is(err, delivery.Error("gone")) || errors.Is(err, delivery.ErrNotFound) {
		return nil
	}
	return err
}

// returned tells the courier that the shop has a parcel back. It is only a
// courtesy: the job has ended either way.
func (m *Manager) returned(ctx context.Context, r *Record) {
	a, s, err := m.account(ctx, r.CompanyID)
	if err != nil {
		return
	}
	if c, ok := a.Courier.(courier.Receiver); ok {
		ctx, cancel := context.WithTimeout(ctx, callFor)
		defer cancel()
		if err := c.ReceiveReturn(ctx, s, r.Tracking); err != nil {
			slog.Info("courier: return not recorded", "courier", a.Courier.Key(), "job", strconv.Quote(r.ID), "error", err)
		}
	}
}

// PlatformBalances are the shops that sent parcels with the platform's
// courier accounts and weren't paid for them yet, on a statement or not:
// Owed was collected for them and Charges are the courier's.
func (m *Manager) PlatformBalances(ctx context.Context) ([]Link, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT l.id, l.company_id, c.name, c.courier, l.status, l.shop_id, l.shop_name, l.currency,
			SUM(j.collect), SUM(j.fee)
		FROM delivery_jobs j JOIN delivery_links l ON l.id = j.link_id JOIN delivery_companies c ON c.id = j.company_id
		LEFT JOIN delivery_statements s ON s.id = j.statement_id
		WHERE c.courier <> '' AND c.owner_shop = '' AND j.status = 'delivered' AND s.settled_at IS NULL
		GROUP BY l.id, c.id ORDER BY lower(l.shop_name), l.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Link{}
	for rows.Next() {
		l := Link{Platform: true}
		if err := rows.Scan(&l.ID, &l.CompanyID, &l.CompanyName, &l.Courier, &l.Status, &l.Shop.ID, &l.Shop.Name, &l.Shop.Currency,
			&l.Owed, &l.Charges); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
