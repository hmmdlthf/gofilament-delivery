package companies

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// A job a shop gives a company goes
//
//	offered -> ready (accepted) -> assigned -> out -> delivered or failed
//
// The shop says when it leaves (HandOver), because that is when it bills.
// Before that the company can decline it and the shop can take it back.

// Offer is an order a shop offers a company.
type Offer struct {
	LinkID int64
	// Ref is the shop's own id of the order.
	Ref string
	// Job says what the driver needs: number, customer, address, items,
	// what to collect, when, the proof to take and where to pick it up. Its
	// id, status, carrier and pay are not used.
	Job delivery.Job
	// Parcel is what an outside courier also needs.
	Parcel Parcel

	// of the network (SendNearby): its price, the platform's part of it, when the search began and
	// until when the company may answer
	fee            *int64
	platform       int64
	search, answer *time.Time
}

// Record is a job with what the shop needs to know about it.
type Record struct {
	delivery.Job
	Ref, ShopID       string
	CompanyID, LinkID int64
	Company           string
	// Courier is the key of the outside courier that has it. Tracking and
	// Progress of the job are the courier's.
	Courier             string
	Fee                 int64
	ProofPath, Receiver string
	// SearchAt is when the search for a company nearby began, for a job sent
	// through the network (SendNearby).
	SearchAt *time.Time
	// KM is how far a job of a company's own customer goes (nil: not known),
	// and DriverPay what its driver earned.
	KM        *float64
	DriverPay int64
	// CreatedAt is when it was offered or typed in.
	CreatedAt time.Time
	// Change is passed to Seen once the shop has taken the record in.
	Change int64
}

// Offer sends a job to a company, priced by its area. An outside courier
// answers at once: the job is booked, or refused with the reason.
func (m *Manager) Offer(ctx context.Context, shopID string, in Offer) (*Record, error) {
	if in.Ref == "" || in.Job.Collect < 0 {
		return nil, errors.New("companies: a job needs a ref and an amount")
	}
	account, settings, err := m.linkCourier(ctx, shopID, in.LinkID)
	if err != nil {
		return nil, err
	}
	var id int64
	err = m.tx(ctx, func(tx *sql.Tx) error {
		var company int64
		var raw []byte
		var status, cstatus, shop string
		// locked against End, which looks for open jobs
		if err := tx.QueryRowContext(ctx, `SELECT l.company_id, l.prices, l.status, c.status, l.shop_name FROM delivery_links l
			JOIN delivery_companies c ON c.id = l.company_id WHERE l.id = $1 AND l.shop_id = $2 FOR UPDATE OF l`,
			in.LinkID, shopID).Scan(&company, &raw, &status, &cstatus, &shop); err != nil {
			return notFound(err)
		}
		if status != Linked || cstatus != Active {
			return delivery.Error("This company isn't delivering for you now.")
		}
		var p Prices
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		fee, ok := p.For(in.Job.Area)
		if in.fee != nil {
			fee, ok = *in.fee, true
		}
		if !ok {
			return delivery.Error("There is no price agreed with this company for " + firstOf(in.Job.Area, "this address") + ".")
		}
		b := in.Job
		if b.Shop == "" {
			b.Shop = shop
		}
		b.ID, b.Status, b.Carrier, b.Pay, b.ProofURL, b.Reason, b.Late, b.HandedIn = "", "", nil, 0, "", "", false, false
		b.Tracking, b.Progress, b.AnswerBy = "", "", nil
		body, err := json.Marshal(b)
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO delivery_jobs (link_id, company_id, shop_id, ref, status, collect, fee, proof, due_at, body, created_at, search_at, answer_by, platform_fee, change, seen)
			SELECT $1::bigint, $2::bigint, $3::text, $4::text, 'offered', $5::bigint, $6::bigint, $7::text, $8::timestamptz, $9::jsonb, $10::timestamptz, $11::timestamptz, $12::timestamptz, $13::bigint, n, n FROM (SELECT nextval('delivery_jobs_seq') AS n) s
			ON CONFLICT DO NOTHING RETURNING id`, in.LinkID, company, shopID, in.Ref, b.Collect, fee, string(b.Proof), b.Due, string(body), m.o.Now(), in.search, in.answer, in.platform).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return delivery.Error("A delivery company already has this order.")
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if account != nil {
		return m.book(ctx, account, settings, id, in.Parcel)
	}
	return m.record(ctx, id)
}

// step is one change of a job.
type step struct {
	from []delivery.Status
	to   delivery.Status
	// where finds the job with the first keys of args; set are other columns.
	where, set string
	args       []any
	keys       int
	// check runs with the job locked, before the change.
	check func(tx *sql.Tx, r *Record) error
	// theirs is a change the company made: the shop has to hear of it.
	theirs bool
	refuse string
}

func (m *Manager) step(ctx context.Context, s step) (*Record, error) {
	if s.keys == 0 {
		s.keys = 2
	}
	var out *Record
	err := m.tx(ctx, func(tx *sql.Tx) error {
		// locked first and read after: a read that waited for the lock would
		// show the driver's name as it was before
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT j.id FROM delivery_jobs j WHERE `+s.where+` ORDER BY j.id DESC LIMIT 1 FOR UPDATE`, s.args[:s.keys]...).Scan(&id); err != nil {
			return notFound(err)
		}
		r, err := m.read(ctx, tx, id)
		if err != nil {
			return err
		}
		ok := false
		for _, f := range s.from {
			ok = ok || r.Status == f
		}
		if !ok {
			return delivery.Error(s.refuse)
		}
		if s.check != nil {
			if err := s.check(tx, r); err != nil {
				return err
			}
		}
		n := len(s.args)
		// nobody reads what happens to a company's own customers' jobs
		args := append(append([]any{}, s.args...), id, string(s.to), s.theirs && !r.Own())
		p := func(i int) string { return "$" + strconv.Itoa(n+i) }
		set := s.set
		if set != "" {
			set = ", " + set
		}
		// a change of the shop's own is not news to it, unless it missed one
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_jobs j SET status = `+p(2)+`, change = s.n,
			seen = CASE WHEN `+p(3)+` OR j.seen < j.change THEN j.seen ELSE s.n END`+set+`
			FROM (SELECT nextval('delivery_jobs_seq') AS n) s WHERE j.id = `+p(1)+` AND `+s.where, args...); err != nil {
			return err
		}
		out, err = m.read(ctx, tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	if s.theirs && !out.Own() && m.o.OnChange != nil {
		m.o.OnChange(out.ShopID)
	}
	return out, nil
}

// HandOver says an order left the shop with the company's driver. collect
// is what the customer still owes now that it is billed. Saying it again
// changes nothing but that amount, so a shop whose own change was lost can
// repeat it.
func (m *Manager) HandOver(ctx context.Context, shopID, ref string, collect int64) (*Record, error) {
	if collect < 0 {
		return nil, errors.New("companies: negative amount")
	}
	return m.step(ctx, step{from: []delivery.Status{delivery.Ready, delivery.Assigned, delivery.Out}, to: delivery.Out,
		where: `j.shop_id = $1 AND j.ref = $2`, set: `collect = $3::bigint, out_at = COALESCE(j.out_at, $4::timestamptz)`,
		args: []any{shopID, ref, collect, m.o.Now()},
		check: func(_ *sql.Tx, r *Record) error {
			if r.Courier != "" && r.Collect != collect {
				return delivery.Error("The amount to collect changed since " + r.Company + " was booked. Take the order back and send it again.")
			}
			return nil
		},
		refuse: "The company hasn't accepted this order yet."})
}

// Cancel takes a job back from a company that hasn't collected it. An
// outside courier has to agree.
func (m *Manager) Cancel(ctx context.Context, shopID, ref string) (*Record, error) {
	if err := m.unbook(ctx, shopID, ref); err != nil {
		return nil, err
	}
	return m.step(ctx, step{from: []delivery.Status{delivery.Offered, delivery.Ready, delivery.Assigned}, to: Cancelled,
		where: `j.shop_id = $1 AND j.ref = $2`, set: `number = ''`, args: []any{shopID, ref},
		refuse: "This order isn't waiting for a company."})
}

// Finish is the shop saying how a job on the road ended, for a company that
// can't (it was suspended, or its driver's phone died): delivered, or not
// and why. It has no proof. Saying again what is already so is fine, for a
// shop whose own change was lost.
func (m *Manager) Finish(ctx context.Context, shopID, ref string, delivered bool, reason string) (*Record, error) {
	to := delivery.Delivered
	if !delivered {
		if to = delivery.Failed; strings.TrimSpace(reason) == "" {
			return nil, delivery.Error("Say why it couldn't be delivered.")
		}
	} else {
		reason = ""
	}
	set := `done_at = COALESCE(j.done_at, $3::timestamptz), reason = $4`
	if delivered {
		set += ", " + paid
	}
	r, err := m.step(ctx, step{from: []delivery.Status{delivery.Out, to}, to: to,
		where: `j.shop_id = $1 AND j.ref = $2`, set: set,
		args: []any{shopID, ref, m.o.Now(), clip(reason)}, refuse: "This job isn't on the road with a company any more."})
	if err == nil && !delivered && r.Courier != "" {
		m.returned(ctx, r)
	}
	return r, err
}

// OpenJobs are a shop's jobs that companies were offered or have now.
func (m *Manager) OpenJobs(ctx context.Context, shopID string) ([]Record, error) {
	return m.records(ctx, m.db, `j.shop_id = $1 AND j.status IN ('offered', 'ready', 'assigned', 'out')`, `j.id`, boardLimit*4, 0, shopID)
}

// AcceptJob and DeclineJob answer a shop's offer. A company may still
// decline a job it accepted, until it collects it.
func (m *Manager) AcceptJob(ctx context.Context, companyID, id int64) (*Record, error) {
	return m.step(ctx, step{from: []delivery.Status{delivery.Offered}, to: delivery.Ready, theirs: true,
		where: `j.company_id = $1 AND j.id = $2`, args: []any{companyID, id}, refuse: "This job was already answered."})
}

func (m *Manager) DeclineJob(ctx context.Context, companyID, id int64, reason string) (*Record, error) {
	return m.step(ctx, step{from: []delivery.Status{delivery.Offered, delivery.Ready, delivery.Assigned}, to: Declined, theirs: true,
		where: `j.company_id = $1 AND j.id = $2`, set: `reason = $3, driver_id = NULL`,
		args: []any{companyID, id, clip(reason)}, refuse: "This job has already left the shop."})
}

// Assign gives a job to one of the company's drivers, or moves it. It
// accepts an offer that wasn't answered yet.
func (m *Manager) Assign(ctx context.Context, companyID, id, driverID int64) (*Record, error) {
	s := step{from: []delivery.Status{delivery.Offered, delivery.Ready, delivery.Assigned}, to: delivery.Assigned, theirs: true,
		where: `j.company_id = $1 AND j.id = $2`, set: `driver_id = $3::bigint`, args: []any{companyID, id, driverID},
		refuse: "This job is finished."}
	s.check = func(tx *sql.Tx, _ *Record) error {
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM delivery_company_members WHERE id = $1 AND company_id = $2 AND active FOR SHARE`,
			driverID, companyID).Scan(new(int))
		if errors.Is(err, sql.ErrNoRows) {
			return delivery.Error("Choose a driver.")
		}
		return err
	}
	r, err := m.step(ctx, s)
	if err == nil || !errors.Is(err, delivery.Error(s.refuse)) {
		return r, err
	}
	// on the road already: another driver takes over
	s.from, s.to = []delivery.Status{delivery.Out}, delivery.Out
	return m.step(ctx, s)
}

// driverID 0 is a manager, who may do it for any driver and without proof.
func (m *Manager) finish(ctx context.Context, companyID, driverID, id int64, to delivery.Status, set string, args []any) (*Record, error) {
	return m.step(ctx, step{from: []delivery.Status{delivery.Out}, to: to, theirs: true,
		where: `j.company_id = $1 AND j.id = $2 AND ($3::bigint = 0 OR j.driver_id = $3::bigint)`,
		set:   `done_at = $4::timestamptz` + set, args: append([]any{companyID, id, driverID, m.o.Now()}, args...),
		keys: 3, refuse: "This job isn't on the road."})
}

// DeliverJob marks a job delivered, with what the driver recorded.
func (m *Manager) DeliverJob(ctx context.Context, companyID, driverID, id int64, p delivery.Proof) (*Record, error) {
	path := ""
	if driverID != 0 {
		r, err := m.record(ctx, id)
		if err != nil {
			return nil, err
		}
		if r.CompanyID != companyID || r.Carrier == nil || r.Carrier.ID != strconv.FormatInt(driverID, 10) {
			return nil, delivery.ErrNotFound
		}
		if r.Status != delivery.Out {
			return nil, delivery.Error("This job isn't on the road.")
		}
		if err := p.Check(r.Proof); err != nil {
			return nil, err
		}
		switch r.Proof {
		case delivery.CodeProof:
			if m.o.CheckCode == nil {
				return nil, errors.New("companies: no CheckCode")
			}
			if err := m.o.CheckCode(ctx, r.ShopID, r.Ref, strings.TrimSpace(p.Code)); err != nil {
				return nil, err
			}
		case delivery.PhotoProof, delivery.SignatureProof:
			if m.o.StoreProof == nil {
				return nil, errors.New("companies: no StoreProof")
			}
			if path, err = m.o.StoreProof(ctx, p.Image); err != nil {
				return nil, err
			}
		}
	}
	return m.finish(ctx, companyID, driverID, id, delivery.Delivered, `, reason = '', proof_path = $5, receiver = $6, `+paid,
		[]any{path, clip(p.Receiver)})
}

// FailJob says a job couldn't be delivered, and why. It isn't charged.
func (m *Manager) FailJob(ctx context.Context, companyID, driverID, id int64, reason string) (*Record, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, delivery.Error("Say why it couldn't be delivered.")
	}
	return m.finish(ctx, companyID, driverID, id, delivery.Failed, `, reason = $5`, []any{clip(reason)})
}

// Unseen are jobs a company changed that their shop hasn't taken in yet
// (every shop's when shopID is empty), oldest change first.
func (m *Manager) Unseen(ctx context.Context, shopID string, limit int) ([]Record, error) {
	return m.records(ctx, m.db, `j.seen < j.change AND ($1 = '' OR j.shop_id = $1)`, `j.change`, limit, 0, shopID)
}

// Seen says the shop took in the record of a job as it was at change. A
// change made since then stays unseen.
func (m *Manager) Seen(ctx context.Context, shopID, id string, change int64) error {
	_, err := m.db.ExecContext(ctx, `UPDATE delivery_jobs SET seen = GREATEST(seen, $3) WHERE id::text = $1 AND shop_id = $2`, id, shopID, change)
	return err
}

// ------------------------------------------------------------ reading

type querier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

func (m *Manager) record(ctx context.Context, id int64) (*Record, error) {
	return m.read(ctx, m.db, id)
}

func (m *Manager) read(ctx context.Context, q querier, id int64) (*Record, error) {
	list, err := m.records(ctx, q, `j.id = $1`, `j.id`, 1, 0, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, delivery.ErrNotFound
	}
	return &list[0], nil
}

func (m *Manager) records(ctx context.Context, q querier, where, order string, limit, offset int, args ...any) ([]Record, error) {
	n := len(args)
	rows, err := q.QueryContext(ctx, `SELECT j.id, j.ref, j.shop_id, j.company_id, j.link_id, c.name, j.status, j.collect, j.fee, j.proof,
		j.proof_path, j.receiver, j.reason, j.body, j.out_at, j.done_at, j.statement_id IS NOT NULL, j.change, m.id, COALESCE(m.name, ''),
		c.courier, j.number, j.progress, j.search_at, j.answer_by, j.km, j.driver_pay, j.created_at
		FROM delivery_jobs j JOIN delivery_companies c ON c.id = j.company_id
		LEFT JOIN delivery_company_members m ON m.id = j.driver_id
		WHERE `+where+` ORDER BY `+order+` LIMIT $`+strconv.Itoa(n+1)+` OFFSET $`+strconv.Itoa(n+2), append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := m.o.Now()
	out := []Record{}
	for rows.Next() {
		var (
			r                     Record
			id, collect           int64
			status, proof, reason string
			body                  []byte
			left, done            sql.NullTime
			search, answer        sql.NullTime
			handed                bool
			driver                sql.NullInt64
			name                  string
			number, progress      string
			km                    sql.NullFloat64
		)
		if err := rows.Scan(&id, &r.Ref, &r.ShopID, &r.CompanyID, &r.LinkID, &r.Company, &status, &collect, &r.Fee, &proof,
			&r.ProofPath, &r.Receiver, &reason, &body, &left, &done, &handed, &r.Change, &driver, &name,
			&r.Courier, &number, &progress, &search, &answer, &km, &r.DriverPay, &r.CreatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, &r.Job); err != nil {
			return nil, err
		}
		r.ID, r.Status, r.Collect, r.Proof = strconv.FormatInt(id, 10), delivery.Status(status), collect, delivery.ProofKind(proof)
		r.Reason, r.HandedIn = reason, handed
		r.Tracking, r.Progress = number, progress
		if search.Valid {
			r.SearchAt = &search.Time
		}
		if answer.Valid && r.Status == delivery.Offered {
			r.AnswerBy = &answer.Time
		}
		if km.Valid {
			r.KM = &km.Float64
		}
		r.MayCollect = r.Own() && r.Status == delivery.Assigned
		if left.Valid {
			r.OutAt = &left.Time
		}
		if done.Valid && r.Status == delivery.Delivered {
			r.DeliveredAt = &done.Time
		}
		if driver.Valid {
			r.Carrier = &delivery.Carrier{ID: strconv.FormatInt(driver.Int64, 10), Name: name, Kind: "driver"}
		}
		if r.ProofPath != "" && m.o.ProofURL != nil {
			r.ProofURL = m.o.ProofURL(r.ProofPath)
		}
		switch r.Status {
		case delivery.Offered, delivery.Ready, delivery.Assigned, delivery.Out:
			r.Late = r.Due != nil && r.Due.Before(now)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ------------------------------------------------------------ statements

// Statement settles the delivered jobs of a shop and a company: the company
// owes what it collected less its charges (below zero, the shop owes it).
type Statement struct {
	ID, LinkID, Jobs   int64
	Collected, Charges int64
	CreatedAt          time.Time
	SettledAt          *time.Time
	Reference          string
	// Link is whose it is (filled by StatementsOf, without prices).
	Link Link
}

// Due is what the company pays the shop.
func (s Statement) Due() int64 { return s.Collected - s.Charges }

// MakeStatement puts every delivered job that isn't on one yet on a new
// statement. The shop makes it.
func (m *Manager) MakeStatement(ctx context.Context, shopID string, linkID int64) (*Statement, error) {
	s := &Statement{LinkID: linkID, CreatedAt: m.o.Now()}
	err := m.tx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT id FROM delivery_links WHERE id = $1 AND shop_id = $2 FOR UPDATE`, linkID, shopID).Scan(new(int64)); err != nil {
			return notFound(err)
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO delivery_statements (link_id, jobs, collected, charges, created_at)
			VALUES ($1, 0, 0, 0, $2) RETURNING id`, linkID, s.CreatedAt).Scan(&s.ID); err != nil {
			return err
		}
		// adds up exactly the jobs it marked: one delivered meanwhile waits
		// for the next statement
		if err := tx.QueryRowContext(ctx, `WITH took AS (UPDATE delivery_jobs SET statement_id = $2
				WHERE link_id = $1 AND status = 'delivered' AND statement_id IS NULL RETURNING collect, fee)
			SELECT COUNT(*), COALESCE(SUM(collect), 0), COALESCE(SUM(fee), 0) FROM took`, linkID, s.ID).Scan(&s.Jobs, &s.Collected, &s.Charges); err != nil {
			return err
		}
		if s.Jobs == 0 {
			return delivery.Error("There is nothing to settle with this company.")
		}
		_, err := tx.ExecContext(ctx, `UPDATE delivery_statements SET jobs = $2, collected = $3, charges = $4 WHERE id = $1`, s.ID, s.Jobs, s.Collected, s.Charges)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Settle records that a statement was paid. The shop does it, once.
func (m *Manager) Settle(ctx context.Context, shopID string, id int64, reference string) error {
	err := m.one(ctx, `UPDATE delivery_statements s SET settled_at = $3, reference = $4 FROM delivery_links l
		WHERE s.id = $1 AND l.id = s.link_id AND l.shop_id = $2 AND s.settled_at IS NULL`, id, shopID, m.o.Now(), clip(reference))
	if errors.Is(err, delivery.ErrNotFound) {
		return delivery.Error("This statement isn't there, or is already settled.")
	}
	return err
}

// StatementsOf lists a company's or a shop's statements, newest first; the
// other one is empty.
func (m *Manager) StatementsOf(ctx context.Context, companyID int64, shopID string) ([]Statement, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT s.id, s.link_id, s.jobs, s.collected, s.charges, s.created_at, s.settled_at, s.reference,
		l.company_id, c.name, l.status, l.shop_id, l.shop_name, l.currency
		FROM delivery_statements s JOIN delivery_links l ON l.id = s.link_id JOIN delivery_companies c ON c.id = l.company_id
		WHERE l.company_id = $1 OR l.shop_id = $2 ORDER BY s.id DESC`, companyID, shopID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Statement{}
	for rows.Next() {
		var s Statement
		var paid sql.NullTime
		if err := rows.Scan(&s.ID, &s.LinkID, &s.Jobs, &s.Collected, &s.Charges, &s.CreatedAt, &paid, &s.Reference,
			&s.Link.CompanyID, &s.Link.CompanyName, &s.Link.Status, &s.Link.Shop.ID, &s.Link.Shop.Name, &s.Link.Shop.Currency); err != nil {
			return nil, err
		}
		s.Link.ID, s.Link.Own = s.LinkID, strings.HasPrefix(s.Link.Shop.ID, ownPrefix)
		if paid.Valid {
			s.SettledAt = &paid.Time
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func clip(s string) string {
	r := []rune(strings.TrimSpace(s))
	return string(r[:min(len(r), 300)])
}

func firstOf(s ...string) string {
	for _, v := range s {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
