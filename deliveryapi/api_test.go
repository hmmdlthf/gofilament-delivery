package deliveryapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/hmmdlthf/golaravel/pkg/auth"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"

	"github.com/hmmdlthf/gofilament-delivery/delivery"
)

type user struct{}

func (user) GetAuthIdentifier() string { return "1" }

// shop is a driver's jobs and a board, in memory.
type shop struct {
	jobs  map[string]delivery.Status
	proof delivery.Proof
	duty  bool
}

func (s *shop) Me(context.Context) (*delivery.Me, error) {
	return &delivery.Me{Name: "Kamal", OnDuty: s.duty}, nil
}
func (s *shop) SetDuty(_ context.Context, on bool) error { s.duty = on; return nil }
func (s *shop) Jobs(context.Context) ([]delivery.Job, error) {
	return nil, nil
}
func (s *shop) set(id string, st delivery.Status) error {
	if _, ok := s.jobs[id]; !ok {
		return delivery.ErrNotFound
	}
	s.jobs[id] = st
	return nil
}
func (s *shop) Accept(_ context.Context, id string) error     { return s.set(id, delivery.Assigned) }
func (s *shop) Decline(_ context.Context, id, _ string) error { return s.set(id, delivery.Ready) }
func (s *shop) History(context.Context, int) ([]delivery.Job, bool, error) {
	return nil, true, nil
}

type driver struct{ *shop }

func (d driver) Deliver(_ context.Context, id string, p delivery.Proof) error {
	if err := p.Check(delivery.PhotoProof); err != nil {
		return err
	}
	d.proof = p
	return d.set(id, delivery.Delivered)
}
func (d driver) Fail(_ context.Context, id, reason string) error {
	if reason == "" {
		return errors.New("a bug the user must not read")
	}
	return d.set(id, delivery.Failed)
}

type board struct{ *shop }

func (b board) Board(context.Context, string) (*delivery.Board, error) {
	return &delivery.Board{MayAssign: true}, nil
}
func (b board) Assign(_ context.Context, id, _ string) error { return b.set(id, delivery.Out) }
func (b board) Deliver(_ context.Context, id string) error   { return b.set(id, delivery.Delivered) }
func (b board) Fail(_ context.Context, id, _ string) error   { return b.set(id, delivery.Failed) }

func serve(t *testing.T, s *shop, isolated func(context.Context, func(context.Context) error) error) func(method, path, body string) (int, map[string]any) {
	t.Helper()
	app := golaravel.New()
	p := filament.NewPanel("shop").Path("/shop").
		TokenValidator(func(_ *filament.Context, token string) (auth.Authenticatable, error) {
			if token != "good" {
				return nil, auth.ErrTokenInvalid
			}
			return user{}, nil
		})
	if err := p.Register(app); err != nil {
		t.Fatal(err)
	}
	Register(app.Router, p, Options{
		Driver:     func(*filament.Context) (delivery.Driver, error) { return driver{s}, nil },
		Dispatcher: func(*filament.Context) (delivery.Dispatcher, error) { return board{s}, nil },
		Isolated:   isolated,
	})
	return func(method, path, body string) (int, map[string]any) {
		r := httptest.NewRequest(method, "/shop/api/delivery"+path, strings.NewReader(body))
		if !strings.HasPrefix(body, "nobody") {
			r.Header.Set("Authorization", "Bearer good")
		}
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
}

func TestDriver(t *testing.T) {
	s := &shop{jobs: map[string]delivery.Status{"7": delivery.Out}}
	do := serve(t, s, nil)
	if code, _ := do("GET", "/driver", "nobody"); code != http.StatusUnauthorized {
		t.Fatalf("not signed in: %d", code)
	}
	if code, out := do("GET", "/driver", ""); code != 200 || out["jobs"] == nil {
		t.Fatalf("no jobs must be an empty list: %d %v", code, out)
	}
	if code, out := do("POST", "/driver/duty", `{"on_duty":true}`); code != 200 || !s.duty || out["me"].(map[string]any)["on_duty"] != true {
		t.Fatalf("duty: %d %v", code, out)
	}
	if code, out := do("POST", "/driver/jobs/7/delivered", ""); code != 422 || !strings.Contains(out["error"].(string), "photo") {
		t.Fatalf("no photo: %d %v", code, out)
	}
	if code, _ := do("POST", "/driver/jobs/7/delivered", `{"image":"%%%"}`); code != 422 {
		t.Fatalf("a broken photo: %d", code)
	}
	if code, out := do("POST", "/driver/jobs/7/delivered", `{"image":"data:image/png;base64,AQID","receiver":"Nimal"}`); code != 200 ||
		s.jobs["7"] != delivery.Delivered || len(s.proof.Image) != 3 || s.proof.Receiver != "Nimal" {
		t.Fatalf("delivered: %d %v %v", code, out, s)
	}
	if code, _ := do("POST", "/driver/jobs/8/accept", ""); code != 404 {
		t.Fatalf("a job that isn't there: %d", code)
	}
	if code, out := do("POST", "/driver/jobs/7/failed", ""); code != 500 || strings.Contains(out["error"].(string), "bug") {
		t.Fatalf("an unexpected error: %d %v", code, out)
	}
}

// One refused job doesn't stop the others, and each is saved on its own.
func TestAssignSeveral(t *testing.T) {
	s := &shop{jobs: map[string]delivery.Status{"1": delivery.Ready, "3": delivery.Ready}}
	saved, dropped := 0, 0
	do := serve(t, s, func(ctx context.Context, fn func(context.Context) error) error {
		err := fn(ctx)
		if err != nil {
			dropped++
		} else {
			saved++
		}
		return err
	})
	code, out := do("POST", "/board/assign", `{"jobs":["1","2","3"],"carrier":"5"}`)
	if code != 200 || out["assigned"] != 2.0 || len(out["refused"].([]any)) != 1 || saved != 2 || dropped != 1 {
		t.Fatalf("assign: %d %v (saved %d, dropped %d)", code, out, saved, dropped)
	}
	if s.jobs["1"] != delivery.Out || s.jobs["3"] != delivery.Out {
		t.Fatalf("jobs: %v", s.jobs)
	}
	if code, _ := do("POST", "/board/assign", `{"jobs":[],"carrier":"5"}`); code != 422 {
		t.Fatalf("nothing chosen: %d", code)
	}
}
