// Package deliveryapi serves the driver app and the dispatch board of
// flutter/delivery_kit under a panel's API.
package deliveryapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/golaravel/gofilament/pkg/filament"
	gcontext "github.com/hmmdlthf/golaravel/pkg/context"
	"github.com/hmmdlthf/golaravel/pkg/router"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

// Options say who is behind a request. A nil one leaves its routes out.
// Return a delivery.Error to refuse with a message (403).
type Options struct {
	Driver     func(ctx *filament.Context) (delivery.Driver, error)
	Dispatcher func(ctx *filament.Context) (delivery.Dispatcher, error)
	// Isolated runs fn so that its changes are saved or dropped on their
	// own. The board assigns several jobs in one request, and one that is
	// refused must not undo, or half save, the others. nil just calls fn.
	Isolated func(ctx context.Context, fn func(context.Context) error) error
	// Describe turns the app's own errors into a message for the user
	// ("" is not one of them).
	Describe func(err error) string
}

// MaxAssign is how many jobs one request may hand out.
const MaxAssign = 100

// Register adds the routes under <panel>/api/delivery. Call it after the
// panel is registered.
func Register(r *router.Router, p *filament.Panel, o Options) {
	base := p.GetPath() + "/api/delivery"
	if o.Driver != nil {
		drive := func(fn func(c *gcontext.Context, ctx context.Context, d delivery.Driver) (any, error)) gcontext.HandlerFunc {
			return func(c *gcontext.Context) error {
				fc, err := p.AuthorizeAccess(c)
				if err != nil {
					return err
				}
				d, err := o.Driver(fc)
				if err != nil {
					return o.refuse(c, err, http.StatusForbidden)
				}
				out, err := fn(c, fc.GoContext(), d)
				return o.answer(c, out, err)
			}
		}
		r.GET(base+"/driver", drive(func(_ *gcontext.Context, ctx context.Context, d delivery.Driver) (any, error) {
			return driverHome(ctx, d)
		}))
		r.GET(base+"/driver/history", drive(func(c *gcontext.Context, ctx context.Context, d delivery.Driver) (any, error) {
			page, _ := strconv.Atoi(c.Query("page"))
			jobs, more, err := d.History(ctx, max(page, 1))
			return map[string]any{"jobs": orEmpty(jobs), "more": more}, err
		}))
		r.POST(base+"/driver/duty", drive(func(c *gcontext.Context, ctx context.Context, d delivery.Driver) (any, error) {
			var in struct {
				OnDuty bool `json:"on_duty"`
			}
			if err := read(c, &in); err != nil {
				return nil, err
			}
			if err := d.SetDuty(ctx, in.OnDuty); err != nil {
				return nil, err
			}
			return driverHome(ctx, d)
		}))
		act := func(name string, fn func(ctx context.Context, d delivery.Driver, id string, in jobInput) error) {
			r.POST(base+"/driver/jobs/:id/"+name, drive(func(c *gcontext.Context, ctx context.Context, d delivery.Driver) (any, error) {
				var in jobInput
				if err := read(c, &in); err != nil {
					return nil, err
				}
				if err := fn(ctx, d, c.Param("id"), in); err != nil {
					return nil, err
				}
				return driverHome(ctx, d)
			}))
		}
		act("accept", func(ctx context.Context, d delivery.Driver, id string, _ jobInput) error { return d.Accept(ctx, id) })
		act("decline", func(ctx context.Context, d delivery.Driver, id string, in jobInput) error {
			return d.Decline(ctx, id, in.Reason)
		})
		act("collected", func(ctx context.Context, d delivery.Driver, id string, _ jobInput) error {
			return collected(ctx, d, id)
		})
		act("failed", func(ctx context.Context, d delivery.Driver, id string, in jobInput) error {
			return d.Fail(ctx, id, in.Reason)
		})
		act("delivered", func(ctx context.Context, d delivery.Driver, id string, in jobInput) error {
			img, err := delivery.DecodeImage(in.Image)
			if err != nil {
				return err
			}
			return d.Deliver(ctx, id, delivery.Proof{Image: img, Code: in.Code, Receiver: in.Receiver})
		})
	}
	if o.Dispatcher != nil {
		board := func(fn func(c *gcontext.Context, ctx context.Context, d delivery.Dispatcher) (any, error)) gcontext.HandlerFunc {
			return func(c *gcontext.Context) error {
				fc, err := p.AuthorizeAccess(c)
				if err != nil {
					return err
				}
				d, err := o.Dispatcher(fc)
				if err != nil {
					return o.refuse(c, err, http.StatusForbidden)
				}
				out, err := fn(c, fc.GoContext(), d)
				return o.answer(c, out, err)
			}
		}
		r.GET(base+"/board", board(func(c *gcontext.Context, ctx context.Context, d delivery.Dispatcher) (any, error) {
			return boardOf(ctx, d, c.Query("place"))
		}))
		r.POST(base+"/board/assign", board(func(c *gcontext.Context, ctx context.Context, d delivery.Dispatcher) (any, error) {
			var in struct {
				Jobs    []string `json:"jobs"`
				Carrier string   `json:"carrier"`
				Place   string   `json:"place"`
			}
			if err := read(c, &in); err != nil {
				return nil, err
			}
			if len(in.Jobs) == 0 || in.Carrier == "" {
				return nil, delivery.Error("Choose the orders and who takes them.")
			}
			if len(in.Jobs) > MaxAssign {
				return nil, delivery.Error("Choose at most " + strconv.Itoa(MaxAssign) + " orders at a time.")
			}
			refused := []map[string]string{}
			done := 0
			for _, id := range in.Jobs {
				err := o.isolated(ctx, func(ctx context.Context) error { return d.Assign(ctx, id, in.Carrier) })
				if err == nil {
					done++
					continue
				}
				msg := o.message(err)
				if msg == "" {
					slog.ErrorContext(ctx, "delivery: assign", "job", id, "error", err)
					msg = "Something went wrong. Try this one again."
				}
				refused = append(refused, map[string]string{"id": id, "error": msg})
			}
			b, err := boardOf(ctx, d, in.Place)
			return map[string]any{"board": b, "assigned": done, "refused": refused}, err
		}))
		for name, fn := range map[string]func(ctx context.Context, d delivery.Dispatcher, id string, in jobInput) error{
			"delivered": func(ctx context.Context, d delivery.Dispatcher, id string, _ jobInput) error {
				return d.Deliver(ctx, id)
			},
			"failed": func(ctx context.Context, d delivery.Dispatcher, id string, in jobInput) error {
				return d.Fail(ctx, id, in.Reason)
			},
			"decline": func(ctx context.Context, d delivery.Dispatcher, id string, in jobInput) error {
				if v, ok := d.(delivery.Decliner); ok {
					return v.Decline(ctx, id, in.Reason)
				}
				return delivery.ErrNotFound
			},
			"collected": func(ctx context.Context, d delivery.Dispatcher, id string, _ jobInput) error {
				return collected(ctx, d, id)
			},
			"left": func(ctx context.Context, d delivery.Dispatcher, id string, _ jobInput) error {
				if v, ok := d.(delivery.HandsOver); ok {
					return v.HandOver(ctx, id)
				}
				return delivery.ErrNotFound
			},
			"back": func(ctx context.Context, d delivery.Dispatcher, id string, _ jobInput) error {
				if v, ok := d.(delivery.HandsOver); ok {
					return v.TakeBack(ctx, id)
				}
				return delivery.ErrNotFound
			},
		} {
			r.POST(base+"/board/jobs/:id/"+name, board(func(c *gcontext.Context, ctx context.Context, d delivery.Dispatcher) (any, error) {
				var in jobInput
				if err := read(c, &in); err != nil {
					return nil, err
				}
				if err := fn(ctx, d, c.Param("id"), in); err != nil {
					return nil, err
				}
				return boardOf(ctx, d, in.Place)
			}))
		}
		o.courierRoutes(r, base+"/board", board)
	}
}

// courierRoutes are the board's requests about outside couriers, for a
// Dispatcher that is a delivery.Sender.
func (o Options) courierRoutes(r *router.Router, base string, board func(func(*gcontext.Context, context.Context, delivery.Dispatcher) (any, error)) gcontext.HandlerFunc) {
	type input struct {
		Jobs     []string `json:"jobs"`
		Carrier  string   `json:"carrier"`
		Place    string   `json:"place"` // the branch
		To       string   `json:"to"`    // the courier's place
		Contents string   `json:"contents"`
		delivery.Pickup
	}
	post := func(path string, fn func(ctx context.Context, d delivery.Dispatcher, s delivery.Sender, id string, in input) (any, error)) {
		r.POST(base+path, board(func(c *gcontext.Context, ctx context.Context, d delivery.Dispatcher) (any, error) {
			s, ok := d.(delivery.Sender)
			if !ok {
				return nil, delivery.ErrNotFound
			}
			var in input
			if err := read(c, &in); err != nil {
				return nil, err
			}
			if len(in.Jobs) > MaxAssign {
				return nil, delivery.Error("Choose at most " + strconv.Itoa(MaxAssign) + " orders at a time.")
			}
			return fn(ctx, d, s, c.Param("id"), in)
		}))
	}
	r.GET(base+"/courier-places", board(func(c *gcontext.Context, ctx context.Context, d delivery.Dispatcher) (any, error) {
		s, ok := d.(delivery.Sender)
		if !ok {
			return nil, delivery.ErrNotFound
		}
		list, err := s.CourierPlaces(ctx, c.Query("carrier"), c.Query("q"))
		return map[string]any{"places": list}, err
	}))
	post("/suggest", func(ctx context.Context, _ delivery.Dispatcher, s delivery.Sender, _ string, in input) (any, error) {
		list, err := s.Suggest(ctx, in.Carrier, in.Jobs)
		return map[string]any{"suggestions": list}, err
	})
	// one job a request: each waits for the courier
	post("/jobs/:id/send", func(ctx context.Context, d delivery.Dispatcher, s delivery.Sender, id string, in input) (any, error) {
		if err := s.Send(ctx, id, in.Carrier, in.To, in.Contents); err != nil {
			return nil, err
		}
		return boardOf(ctx, d, in.Place)
	})
	post("/labels", func(ctx context.Context, _ delivery.Dispatcher, s delivery.Sender, _ string, in input) (any, error) {
		pdf, err := s.Labels(ctx, in.Jobs)
		return map[string]any{"pdf": pdf}, err
	})
	post("/pickup", func(ctx context.Context, _ delivery.Dispatcher, s delivery.Sender, _ string, in input) (any, error) {
		msg, err := s.RequestPickup(ctx, in.Carrier, in.Place, in.Pickup)
		return map[string]any{"answer": msg}, err
	})
}

type jobInput struct {
	Reason   string `json:"reason"`
	Image    string `json:"image"`
	Code     string `json:"code"`
	Receiver string `json:"receiver"`
	Place    string `json:"place"`
}

func collected(ctx context.Context, d any, id string) error {
	if v, ok := d.(delivery.Collector); ok {
		return v.Collect(ctx, id)
	}
	return delivery.ErrNotFound
}

func driverHome(ctx context.Context, d delivery.Driver) (any, error) {
	me, err := d.Me(ctx)
	if err != nil {
		return nil, err
	}
	jobs, err := d.Jobs(ctx)
	return map[string]any{"me": me, "jobs": orEmpty(jobs)}, err
}

func boardOf(ctx context.Context, d delivery.Dispatcher, place string) (*delivery.Board, error) {
	b, err := d.Board(ctx, place)
	if err != nil {
		return nil, err
	}
	b.Jobs = orEmpty(b.Jobs)
	_, decliner := d.(delivery.Decliner)
	_, handsOver := d.(delivery.HandsOver)
	b.MayDecline, b.MayHandOver = decliner && b.MayAssign, handsOver && b.MayAssign
	if b.Carriers == nil {
		b.Carriers = []delivery.Carrier{}
	}
	return b, nil
}

func orEmpty(j []delivery.Job) []delivery.Job {
	if j == nil {
		return []delivery.Job{}
	}
	return j
}

// read decodes a small JSON body; none at all is fine.
func read(c *gcontext.Context, v any) error {
	err := json.NewDecoder(io.LimitReader(c.Request.Body, delivery.MaxImage*3/2)).Decode(v)
	if err != nil && !errors.Is(err, io.EOF) {
		return delivery.Error("The request could not be read.")
	}
	return nil
}

func (o Options) isolated(ctx context.Context, fn func(context.Context) error) error {
	if o.Isolated == nil {
		return fn(ctx)
	}
	return o.Isolated(ctx, fn)
}

// message is what the user is told about err; "" when it isn't theirs.
func (o Options) message(err error) string {
	var e delivery.Error
	if errors.As(err, &e) {
		return string(e)
	}
	if errors.Is(err, delivery.ErrNotFound) {
		return "This delivery isn't there any more."
	}
	if o.Describe != nil {
		return o.Describe(err)
	}
	return ""
}

func (o Options) answer(c *gcontext.Context, out any, err error) error {
	if err != nil {
		status := http.StatusUnprocessableEntity
		if errors.Is(err, delivery.ErrNotFound) {
			status = http.StatusNotFound
		}
		return o.refuse(c, err, status)
	}
	return c.JSON(http.StatusOK, out)
}

func (o Options) refuse(c *gcontext.Context, err error, status int) error {
	msg := o.message(err)
	if msg == "" {
		slog.ErrorContext(c.Request.Context(), "delivery: request failed", "path", c.Request.URL.Path, "error", err)
		status, msg = http.StatusInternalServerError, "Something went wrong. Try again."
	}
	return c.JSON(status, map[string]string{"error": msg})
}
