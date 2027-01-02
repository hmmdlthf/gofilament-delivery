// Package companies keeps delivery companies that work for many shops: their
// people, the shops they agreed to work with and at what price, the jobs
// those shops give them, and the statements that settle the money.
//
// The app that has the shops calls Offer, HandOver and Cancel for a shop's
// order and hears what the company does through Unseen (or OnChange, which is
// only a nudge: a change that was missed is still in Unseen). A company never
// reaches a shop's orders, only the jobs it was sent.
package companies

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/courier"
	"github.com/hmmdlthf/golaravel/pkg/hash"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// Schema creates the tables (PostgreSQL).
//
//go:embed schema.sql
var Schema string

// Company statuses.
const (
	Pending   = "pending" // signed up, waits for the platform
	Active    = "active"
	Suspended = "suspended"
)

// Link statuses.
const (
	Invited = "invited"
	Linked  = "active"
	Ended   = "ended"
)

// Roles of a company's people.
const (
	RoleManager = "manager"
	RoleDriver  = "driver"
)

// Statuses of a job a company doesn't have any more.
const (
	Declined  delivery.Status = "declined"
	Cancelled delivery.Status = "cancelled"
)

// Company is a delivery company.
type Company struct {
	ID                         int64
	Name, Email, Phone, Status string
	CreatedAt                  time.Time
	// Network is that it takes jobs from shops nearby (SetNetwork).
	Network bool

	courier string
}

// Member is someone who signs in for a company.
type Member struct {
	ID, CompanyID            int64
	Name, Login, Phone, Role string
	Active, OnDuty           bool
	// Pay and PayPercent are what a driver earns of each delivery (SetPay).
	Pay        int64
	PayPercent float64
	// Version changes when the member must sign in again: put it in the
	// token and compare.
	Version int64
}

// Prices are what a company charges per delivery in hundredths, by area; ""
// is every other area.
type Prices map[string]int64

// For is the price of an area, and whether there is one.
func (p Prices) For(area string) (int64, bool) {
	for a, v := range p {
		if a != "" && strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(area)) {
			return v, true
		}
	}
	v, ok := p[""]
	return v, ok
}

func (p Prices) check() error {
	if len(p) == 0 {
		return delivery.Error("Enter at least one price.")
	}
	for _, v := range p {
		if v < 0 {
			return delivery.Error("A price can't be less than zero.")
		}
	}
	return nil
}

// Shop is a shop as the app knows it.
type Shop struct{ ID, Name, Currency string }

// Link is a shop and a company that work together.
type Link struct {
	ID, CompanyID       int64
	CompanyName, Status string
	// Courier is the key of the outside courier it is ("": a company with
	// people), and Platform that the account is the platform's.
	Courier  string
	Platform bool
	// Network is that the network brought them together: the company's
	// prices apply, and there was nothing to agree.
	Network bool
	// Own is that the shop is a customer of the company's own (own.go).
	Own    bool
	Shop   Shop
	Prices Prices
	// Proposed are new prices the company hasn't agreed to yet (nil: none).
	Proposed Prices
	// Owed is the cash collected and not on a statement yet; Charges, the
	// company's charges for the same jobs.
	Owed, Charges int64
}

// Options of a Manager.
type Options struct {
	Now func() time.Time
	// StoreProof keeps a photo or signature and returns where.
	StoreProof func(ctx context.Context, image []byte) (string, error)
	// ProofURL is a link to a stored proof.
	ProofURL func(path string) string
	// CheckCode refuses a wrong delivery code. It must limit the tries.
	CheckCode func(ctx context.Context, shopID, ref, code string) error
	// OnChange is called after a job changed on the company's side.
	OnChange func(shopID string)
	// OnCompany is called after a company signed up (Pending), was approved
	// (Active) or suspended, such as to write to it. It must not take long.
	OnCompany func(c Company)
	// Zone is where a currency is used, for busy hours and days (nil: the
	// zone of Now).
	Zone func(currency string) *time.Location
	// Couriers are the outside couriers shops can use (couriers.go), and
	// Encrypter keeps their settings.
	Couriers  []courier.Courier
	Encrypter Encrypter
}

// Manager keeps the companies. db must be able to use the tables of Schema,
// and must not be a shop's own session.
type Manager struct {
	db *sql.DB
	o  Options

	mu      sync.Mutex
	numbers map[int64]numberList // free parcel numbers, by courier account
}

// New returns a Manager.
func New(db *sql.DB, o Options) *Manager {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Manager{db: db, o: o, numbers: map[int64]numberList{}}
}

func (m *Manager) tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return delivery.ErrNotFound
	}
	return err
}

// ------------------------------------------------------------ companies and people

// NewCompany is a company signing up, with its first manager.
type NewCompany struct {
	Name, Email, Phone, Person, Password string
	// PasswordHash is used instead of Password when the app hashed it
	// already (golaravel's hash.Make).
	PasswordHash string
}

// Create signs a company up. It is Pending until SetStatus.
func (m *Manager) Create(ctx context.Context, in NewCompany) (*Company, error) {
	in.Name, in.Email = strings.TrimSpace(in.Name), strings.TrimSpace(in.Email)
	if in.Name == "" {
		return nil, delivery.Error("Enter the company's name.")
	}
	if i := strings.Index(in.Email, "@"); i < 1 || i == len(in.Email)-1 {
		return nil, delivery.Error("Enter an email address.")
	}
	c := &Company{Name: in.Name, Email: in.Email, Phone: strings.TrimSpace(in.Phone), Status: Pending, CreatedAt: m.o.Now()}
	err := m.tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `INSERT INTO delivery_companies (name, email, phone, created_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT DO NOTHING RETURNING id`, c.Name, c.Email, c.Phone, c.CreatedAt).Scan(&c.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return delivery.Error("There is already a company with this email address.")
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(in.Person) == "" {
			in.Person = in.Name
		}
		_, err = m.addMember(ctx, tx, c.ID, NewMember{Name: in.Person, Login: in.Email, Phone: in.Phone, Password: in.Password, Role: RoleManager, hash: in.PasswordHash})
		return err
	})
	if err != nil {
		return nil, err
	}
	m.told(ctx, c.ID)
	return c, nil
}

// told passes a company that changed to OnCompany.
func (m *Manager) told(ctx context.Context, id int64) {
	if m.o.OnCompany == nil {
		return
	}
	if c, err := m.Company(ctx, id); err == nil && c.courier == "" {
		m.o.OnCompany(*c)
	}
}

// SetStatus approves or suspends a company. A suspended one can't sign in or
// be given jobs.
func (m *Manager) SetStatus(ctx context.Context, id int64, status string) error {
	if status != Active && status != Suspended {
		return fmt.Errorf("companies: unknown status %q", status)
	}
	err := m.one(ctx, `UPDATE delivery_companies SET status = $2 WHERE id = $1`, id, status)
	if err == nil {
		m.told(ctx, id)
	}
	return err
}

func (m *Manager) one(ctx context.Context, q string, args ...any) error {
	res, err := m.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, delivery.ErrNotFound)
	}
	return nil
}

// Companies lists companies, by name, without the couriers.
func (m *Manager) Companies(ctx context.Context) ([]Company, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT id, name, email, phone, status, created_at, network FROM delivery_companies WHERE courier = '' ORDER BY lower(name), id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Company{}
	for rows.Next() {
		var c Company
		if err := rows.Scan(&c.ID, &c.Name, &c.Email, &c.Phone, &c.Status, &c.CreatedAt, &c.Network); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// NewMember is someone a company adds.
type NewMember struct {
	Name, Login, Phone, Password, Role string

	hash string
}

// AddMember adds a driver or a manager to a company.
func (m *Manager) AddMember(ctx context.Context, companyID int64, in NewMember) (*Member, error) {
	var out *Member
	err := m.tx(ctx, func(tx *sql.Tx) (err error) {
		out, err = m.addMember(ctx, tx, companyID, in)
		return err
	})
	return out, err
}

func (m *Manager) addMember(ctx context.Context, tx *sql.Tx, companyID int64, in NewMember) (*Member, error) {
	b := &Member{CompanyID: companyID, Name: strings.TrimSpace(in.Name), Login: strings.TrimSpace(in.Login),
		Phone: strings.TrimSpace(in.Phone), Role: in.Role, Active: true, OnDuty: true}
	if b.Name == "" || b.Login == "" {
		return nil, delivery.Error("Enter a name and what they sign in with.")
	}
	if b.Role != RoleManager && b.Role != RoleDriver {
		return nil, fmt.Errorf("companies: unknown role %q", b.Role)
	}
	h := in.hash
	if h == "" {
		var err error
		if h, err = password(in.Password); err != nil {
			return nil, err
		}
	}
	err := tx.QueryRowContext(ctx, `INSERT INTO delivery_company_members (company_id, name, login, phone, password_hash, role, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING RETURNING id`,
		companyID, b.Name, b.Login, b.Phone, h, b.Role, m.o.Now()).Scan(&b.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, delivery.Error("Someone already signs in with that. Choose another.")
	}
	return b, err
}

func password(p string) (string, error) {
	if len([]rune(p)) < 8 {
		return "", delivery.Error("The password needs at least 8 characters.")
	}
	return hash.Make(p)
}

const memberCols = `m.id, m.company_id, m.name, m.login, m.phone, m.role, m.active, m.on_duty, m.token_version, m.pay, m.pay_percent`

func (b *Member) scan(more ...any) []any {
	return append([]any{&b.ID, &b.CompanyID, &b.Name, &b.Login, &b.Phone, &b.Role, &b.Active, &b.OnDuty, &b.Version, &b.Pay, &b.PayPercent}, more...)
}

// Members lists a company's people.
func (m *Manager) Members(ctx context.Context, companyID int64) ([]Member, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT `+memberCols+` FROM delivery_company_members m
		WHERE m.company_id = $1 ORDER BY m.active DESC, lower(m.name), m.id`, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var b Member
		if err := rows.Scan(b.scan()...); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ErrLogin is a wrong name or password, or an account that may not sign in.
var ErrLogin = delivery.Error("That name and password don't match.")

// wrong is compared with when nobody has the name, so that a wrong name
// takes as long as a wrong password.
var wrong, _ = hash.Make("nobody has this password")

// Login checks a member's password. The caller limits the tries.
func (m *Manager) Login(ctx context.Context, login, pass string) (*Member, error) {
	var b Member
	var h, status string
	err := m.db.QueryRowContext(ctx, `SELECT `+memberCols+`, m.password_hash, c.status
		FROM delivery_company_members m JOIN delivery_companies c ON c.id = m.company_id
		WHERE lower(m.login) = lower($1)`, strings.TrimSpace(login)).Scan(b.scan(&h, &status)...)
	if errors.Is(err, sql.ErrNoRows) {
		hash.Check(pass, wrong)
		return nil, ErrLogin
	}
	if err != nil {
		return nil, err
	}
	if !hash.Check(pass, h) || !b.Active || status == Suspended {
		return nil, ErrLogin
	}
	return &b, nil
}

// SignedIn is the member of a token made for version, if they may still
// sign in.
func (m *Manager) SignedIn(ctx context.Context, id, version int64) (*Member, error) {
	var b Member
	err := m.db.QueryRowContext(ctx, `SELECT `+memberCols+` FROM delivery_company_members m
		JOIN delivery_companies c ON c.id = m.company_id
		WHERE m.id = $1 AND m.token_version = $2 AND m.active AND c.status <> 'suspended'`, id, version).Scan(b.scan()...)
	if err != nil {
		return nil, notFound(err)
	}
	return &b, nil
}

// SetPassword gives a member a new password and signs them out.
func (m *Manager) SetPassword(ctx context.Context, companyID, id int64, pass string) error {
	h, err := password(pass)
	if err != nil {
		return err
	}
	return m.one(ctx, `UPDATE delivery_company_members SET password_hash = $3, token_version = token_version + 1
		WHERE id = $1 AND company_id = $2`, id, companyID, h)
}

// PasswordHash is a member's stored password, and SetPasswordHash stores a
// new one made with golaravel's hash.Make, for a panel's profile page. The
// member stays signed in.
func (m *Manager) PasswordHash(ctx context.Context, id int64) (string, error) {
	var h string
	err := m.db.QueryRowContext(ctx, `SELECT password_hash FROM delivery_company_members WHERE id = $1`, id).Scan(&h)
	return h, notFound(err)
}

func (m *Manager) SetPasswordHash(ctx context.Context, id int64, h string) error {
	return m.one(ctx, `UPDATE delivery_company_members SET password_hash = $2 WHERE id = $1`, id, h)
}

// SetName changes a member's name.
func (m *Manager) SetName(ctx context.Context, id int64, name string) error {
	if name = strings.TrimSpace(name); name == "" {
		return delivery.Error("Enter a name.")
	}
	return m.one(ctx, `UPDATE delivery_company_members SET name = $2 WHERE id = $1`, id, name)
}

// Company returns a company.
func (m *Manager) Company(ctx context.Context, id int64) (*Company, error) {
	var c Company
	err := m.db.QueryRowContext(ctx, `SELECT id, name, email, phone, status, created_at, network, courier FROM delivery_companies WHERE id = $1`, id).
		Scan(&c.ID, &c.Name, &c.Email, &c.Phone, &c.Status, &c.CreatedAt, &c.Network, &c.courier)
	if err != nil {
		return nil, notFound(err)
	}
	return &c, nil
}

// SetActive lets a member in or keeps them out. Someone with deliveries on
// the road, and the last manager, can't be switched off.
func (m *Manager) SetActive(ctx context.Context, companyID, id int64, on bool) error {
	return m.tx(ctx, func(tx *sql.Tx) error {
		// one change of a company's people at a time, so that two managers
		// can't switch each other off
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM delivery_companies WHERE id = $1 FOR UPDATE`, companyID); err != nil {
			return err
		}
		var role string
		var busy, managers int
		if err := tx.QueryRowContext(ctx, `SELECT m.role,
			(SELECT COUNT(*) FROM delivery_jobs j WHERE j.driver_id = m.id AND j.status IN ('assigned', 'out')),
			(SELECT COUNT(*) FROM delivery_company_members o WHERE o.company_id = m.company_id AND o.role = 'manager' AND o.active AND o.id <> m.id)
			FROM delivery_company_members m WHERE m.id = $1 AND m.company_id = $2`, id, companyID).Scan(&role, &busy, &managers); err != nil {
			return notFound(err)
		}
		if !on && busy > 0 {
			return delivery.Error("They still have deliveries. Give those to someone else first.")
		}
		if !on && role == RoleManager && managers == 0 {
			return delivery.Error("A company needs at least one manager.")
		}
		_, err := tx.ExecContext(ctx, `UPDATE delivery_company_members SET active = $2,
			token_version = token_version + CASE WHEN $2 THEN 0 ELSE 1 END WHERE id = $1`, id, on)
		return err
	})
}

// ------------------------------------------------------------ shops and prices

// Invite asks a company, by its email address, to deliver for a shop at
// these prices.
func (m *Manager) Invite(ctx context.Context, shop Shop, email string, p Prices) (*Link, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	l := &Link{Shop: shop, Prices: p, Status: Invited}
	var status string
	err := m.db.QueryRowContext(ctx, `SELECT id, name, status FROM delivery_companies WHERE lower(email) = lower($1) AND courier = ''`,
		strings.TrimSpace(email)).Scan(&l.CompanyID, &l.CompanyName, &status)
	if errors.Is(err, sql.ErrNoRows) || err == nil && status != Active {
		return nil, delivery.Error("No delivery company uses that email address yet. Ask them to sign up first.")
	}
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(p)
	err = m.db.QueryRowContext(ctx, `INSERT INTO delivery_links (company_id, shop_id, shop_name, currency, prices, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		-- a company the network found: this asks it for an agreement
		ON CONFLICT (company_id, shop_id) WHERE status <> 'ended' DO UPDATE SET proposed = EXCLUDED.prices
		WHERE delivery_links.network AND delivery_links.proposed IS NULL RETURNING id`,
		l.CompanyID, shop.ID, shop.Name, shop.Currency, string(b), m.o.Now()).Scan(&l.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, delivery.Error("You already work with this company, or asked it.")
	}
	return l, err
}

// Accept agrees to a shop's invitation, or to its new prices.
func (m *Manager) Accept(ctx context.Context, companyID, linkID int64) error {
	return m.one(ctx, `UPDATE delivery_links SET prices = COALESCE(proposed, prices), proposed = NULL, status = 'active', network = FALSE
		WHERE id = $1 AND company_id = $2 AND (status = 'invited' OR status = 'active' AND proposed IS NOT NULL)`, linkID, companyID)
}

// Refuse turns down new prices (the old ones stay) or an invitation.
func (m *Manager) Refuse(ctx context.Context, companyID, linkID int64) error {
	return m.one(ctx, `UPDATE delivery_links SET proposed = NULL, status = CASE WHEN status = 'invited' THEN 'ended' ELSE status END
		WHERE id = $1 AND company_id = $2 AND (status = 'invited' OR status = 'active' AND proposed IS NOT NULL)`, linkID, companyID)
}

// Propose sends a company new prices. Until it accepts, the old ones apply.
func (m *Manager) Propose(ctx context.Context, shopID string, linkID int64, p Prices) error {
	if err := p.check(); err != nil {
		return err
	}
	b, _ := json.Marshal(p)
	return m.one(ctx, `UPDATE delivery_links SET proposed = $3 WHERE id = $1 AND shop_id = $2 AND status <> 'ended'`, linkID, shopID, string(b))
}

// End stops a shop and a company working together. companyID or shopID says
// who ends it; the other is zero. Money still owed stays on the link.
func (m *Manager) End(ctx context.Context, linkID, companyID int64, shopID string) error {
	return m.tx(ctx, func(tx *sql.Tx) error {
		var open int
		if err := tx.QueryRowContext(ctx, `SELECT id FROM delivery_links
			WHERE id = $1 AND (company_id = $2 OR shop_id = $3) AND status <> 'ended' FOR UPDATE`, linkID, companyID, shopID).Scan(&open); err != nil {
			return notFound(err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_jobs WHERE link_id = $1
			AND status IN ('offered', 'ready', 'assigned', 'out')`, linkID).Scan(&open); err != nil {
			return err
		}
		if open > 0 {
			return delivery.Error("There are deliveries that aren't finished yet.")
		}
		_, err := tx.ExecContext(ctx, `UPDATE delivery_links SET status = 'ended', proposed = NULL WHERE id = $1`, linkID)
		return err
	})
}

// ShopLinks are a shop's companies, CompanyLinks a company's shops. Ended
// ones are listed while money is owed.
func (m *Manager) ShopLinks(ctx context.Context, shopID string) ([]Link, error) {
	return m.links(ctx, `l.shop_id = $1`, shopID)
}

func (m *Manager) CompanyLinks(ctx context.Context, companyID int64) ([]Link, error) {
	return m.links(ctx, `l.company_id = $1`, companyID)
}

func (m *Manager) links(ctx context.Context, where string, arg any) ([]Link, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT * FROM (
		SELECT l.id, l.company_id, c.name, c.courier, c.courier <> '' AND c.owner_shop = '' AS platform, l.network, l.own, l.status, l.shop_id, l.shop_name, l.currency, l.prices, l.proposed,
		       COALESCE(SUM(j.collect), 0) AS owed, COALESCE(SUM(j.fee), 0) AS charges
		FROM delivery_links l JOIN delivery_companies c ON c.id = l.company_id
		LEFT JOIN delivery_jobs j ON j.link_id = l.id AND j.status = 'delivered' AND j.statement_id IS NULL
		WHERE `+where+` GROUP BY l.id, c.id) x
		WHERE status <> 'ended' OR owed <> 0 OR charges <> 0 ORDER BY id`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Link{}
	for rows.Next() {
		var l Link
		var p, prop []byte
		if err := rows.Scan(&l.ID, &l.CompanyID, &l.CompanyName, &l.Courier, &l.Platform, &l.Network, &l.Own, &l.Status, &l.Shop.ID, &l.Shop.Name, &l.Shop.Currency, &p, &prop, &l.Owed, &l.Charges); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(p, &l.Prices); err != nil {
			return nil, err
		}
		if prop != nil {
			if err := json.Unmarshal(prop, &l.Proposed); err != nil {
				return nil, err
			}
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
