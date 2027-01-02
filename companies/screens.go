package companies

import (
	"context"
	"strconv"
	"time"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

const (
	boardLimit  = 500
	historyPage = 30
)

func (m *Manager) today() time.Time {
	n := m.o.Now()
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, n.Location())
}

func jobs(list []Record) []delivery.Job {
	out := make([]delivery.Job, len(list))
	for i := range list {
		out[i] = list[i].Job
	}
	return out
}

func number(id string) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return 0, delivery.ErrNotFound
	}
	return n, nil
}

type driver struct {
	m *Manager
	b *Member
}

// DriverApp is the driver screen of a company's member.
func (m *Manager) DriverApp(b *Member) delivery.Driver { return &driver{m, b} }

func (d *driver) Me(ctx context.Context) (*delivery.Me, error) {
	me := &delivery.Me{Name: d.b.Name}
	// the cash is what isn't settled with the company yet, the pay today's
	err := d.m.db.QueryRowContext(ctx, `SELECT m.on_duty,
		COALESCE((SELECT SUM(collect) FROM delivery_jobs WHERE driver_id = m.id AND status = 'delivered' AND settlement_id IS NULL), 0),
		COALESCE((SELECT SUM(driver_pay) FROM delivery_jobs WHERE driver_id = m.id AND status = 'delivered' AND done_at >= $2), 0),
		COALESCE((SELECT MIN(l.currency) FROM delivery_links l WHERE l.company_id = m.company_id AND l.status = 'active'), '')
		FROM delivery_company_members m WHERE m.id = $1`, d.b.ID, d.m.today()).Scan(&me.OnDuty, &me.ToHandIn, &me.Pay, &me.Currency)
	return me, notFound(err)
}

func (d *driver) SetDuty(ctx context.Context, on bool) error {
	return d.m.one(ctx, `UPDATE delivery_company_members SET on_duty = $2 WHERE id = $1`, d.b.ID, on)
}

func (d *driver) Jobs(ctx context.Context) ([]delivery.Job, error) {
	list, err := d.m.records(ctx, d.m.db, `j.driver_id = $1 AND (j.status IN ('assigned', 'out')
		OR j.status IN ('delivered', 'failed') AND j.done_at >= $2)`,
		`j.done_at IS NOT NULL, j.status = 'out' DESC, j.due_at NULLS LAST, j.id`, boardLimit, 0, d.b.ID, d.m.today())
	return jobs(list), err
}

func (d *driver) History(ctx context.Context, page int) ([]delivery.Job, bool, error) {
	list, err := d.m.records(ctx, d.m.db, `j.driver_id = $1 AND j.status IN ('delivered', 'failed')`, `j.done_at DESC, j.id DESC`,
		historyPage+1, (max(page, 1)-1)*historyPage, d.b.ID)
	if len(list) > historyPage {
		return jobs(list[:historyPage]), true, err
	}
	return jobs(list), false, err
}

func (d *driver) Accept(context.Context, string) error {
	return delivery.Error("This delivery is already yours.")
}

func (d *driver) Decline(context.Context, string, string) error {
	return delivery.Error("Ask your company to give this delivery to someone else.")
}

func (d *driver) Deliver(ctx context.Context, id string, p delivery.Proof) error {
	n, err := number(id)
	if err != nil {
		return err
	}
	_, err = d.m.DeliverJob(ctx, d.b.CompanyID, d.b.ID, n, p)
	return err
}

func (d *driver) Fail(ctx context.Context, id, reason string) error {
	n, err := number(id)
	if err != nil {
		return err
	}
	_, err = d.m.FailJob(ctx, d.b.CompanyID, d.b.ID, n, reason)
	return err
}

type dispatcher struct {
	m *Manager
	b *Member
}

// Dispatcher is the dispatch board of a company's manager.
func (m *Manager) Dispatcher(b *Member) (delivery.Dispatcher, error) {
	if b.Role != RoleManager {
		return nil, delivery.Error("You are not allowed to give out deliveries.")
	}
	return &dispatcher{m, b}, nil
}

func (d *dispatcher) Board(ctx context.Context, _ string) (*delivery.Board, error) {
	list, err := d.m.records(ctx, d.m.db, `j.company_id = $1 AND (j.status IN ('offered', 'ready', 'assigned', 'out')
		OR j.status IN ('delivered', 'failed') AND j.done_at >= $2)`,
		`j.done_at IS NOT NULL, j.due_at NULLS LAST, j.id`, boardLimit, 0, d.b.CompanyID, d.m.today())
	if err != nil {
		return nil, err
	}
	for i, r := range list {
		list[i].Pay = r.Fee
		// who the customer is, is not for every company that is asked
		if r.SearchAt != nil && r.Status == delivery.Offered {
			list[i].Customer, list[i].Phone = "", ""
		}
	}
	out := &delivery.Board{Jobs: jobs(list), MayAssign: true}
	members, err := d.m.Members(ctx, d.b.CompanyID)
	if err != nil {
		return nil, err
	}
	load := map[string]int{}
	for _, j := range out.Jobs {
		if j.Carrier != nil && j.Status == delivery.Out {
			load[j.Carrier.ID]++
		}
	}
	for _, b := range members {
		if !b.Active || b.Role != RoleDriver {
			continue
		}
		id := strconv.FormatInt(b.ID, 10)
		out.Carriers = append(out.Carriers, delivery.Carrier{ID: id, Name: b.Name, Kind: "driver", OnDuty: b.OnDuty, Out: load[id]})
	}
	return out, nil
}

func (d *dispatcher) Assign(ctx context.Context, id, carrier string) error {
	n, err := number(id)
	if err != nil {
		return err
	}
	who, err := number(carrier)
	if err != nil {
		return delivery.Error("Choose a driver.")
	}
	_, err = d.m.Assign(ctx, d.b.CompanyID, n, who)
	return err
}

func (d *dispatcher) Deliver(ctx context.Context, id string) error {
	n, err := number(id)
	if err != nil {
		return err
	}
	_, err = d.m.DeliverJob(ctx, d.b.CompanyID, 0, n, delivery.Proof{})
	return err
}

func (d *dispatcher) Fail(ctx context.Context, id, reason string) error {
	n, err := number(id)
	if err != nil {
		return err
	}
	_, err = d.m.FailJob(ctx, d.b.CompanyID, 0, n, reason)
	return err
}

// Decline turns down a job that hasn't been collected.
func (d *dispatcher) Decline(ctx context.Context, id, reason string) error {
	n, err := number(id)
	if err != nil {
		return err
	}
	_, err = d.m.DeclineJob(ctx, d.b.CompanyID, n, reason)
	return err
}

// Collect says a job of the company's own customer left with its driver.
func (d *dispatcher) Collect(ctx context.Context, id string) error {
	n, err := number(id)
	if err != nil {
		return err
	}
	_, err = d.m.CollectJob(ctx, d.b.CompanyID, 0, n)
	return err
}

// Collect is the driver saying so.
func (d *driver) Collect(ctx context.Context, id string) error {
	n, err := number(id)
	if err != nil {
		return err
	}
	_, err = d.m.CollectJob(ctx, d.b.CompanyID, d.b.ID, n)
	return err
}
