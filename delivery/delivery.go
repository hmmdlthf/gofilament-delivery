// Package delivery is what a delivery looks like to the people who carry it
// and to the people who hand it out: jobs, drivers, proof of delivery, and
// the interfaces the driver app and the dispatch board work with.
//
// The screens (flutter/delivery_kit) and their API (package deliveryapi)
// know only these types. Whatever keeps the jobs implements Driver and
// Dispatcher: a shop serves its own orders, a delivery company its jobs from
// many shops.
package delivery

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"time"
)

// Error is a message for the person using the screen.
type Error string

func (e Error) Error() string { return string(e) }

// ErrNotFound is a job (or driver) that isn't there, or isn't theirs.
var ErrNotFound = errors.New("delivery: not found")

// Status is where a job is.
type Status string

const (
	// Offered waits for the driver to accept it.
	Offered Status = "offered"
	// Ready is made and waiting to be given to someone.
	Ready Status = "ready"
	// Assigned has a driver who has not collected it yet.
	Assigned Status = "assigned"
	// Out is on the road.
	Out Status = "out"
	// Delivered reached the customer.
	Delivered Status = "delivered"
	// Failed could not be delivered and is on its way back, or back.
	Failed Status = "failed"
)

// ProofKind is what a driver must show to mark a job delivered.
type ProofKind string

const (
	NoProof        ProofKind = ""
	PhotoProof     ProofKind = "photo"
	SignatureProof ProofKind = "signature"
	// CodeProof is a code the customer was sent and tells the driver.
	CodeProof ProofKind = "code"
)

// Job is one delivery as the screens show it. Amounts are in hundredths.
type Job struct {
	ID     string `json:"id"`
	Number string `json:"number"`
	Status Status `json:"status"`
	// Shop, and where to collect from, when the driver serves several.
	Shop          string `json:"shop,omitempty"`
	PickupAddress string `json:"pickup_address,omitempty"`
	PickupPhone   string `json:"pickup_phone,omitempty"`

	Customer string   `json:"customer"`
	Phone    string   `json:"phone,omitempty"`
	Address  string   `json:"address,omitempty"`
	Area     string   `json:"area,omitempty"`
	Items    []string `json:"items,omitempty"`
	Note     string   `json:"note,omitempty"`
	// Collect is what the customer pays the driver; 0 is paid already.
	Collect  int64  `json:"collect"`
	Currency string `json:"currency,omitempty"`

	// Due is when it should arrive; Late, that it is past that.
	Due         *time.Time `json:"due,omitempty"`
	Window      string     `json:"window,omitempty"` // the time window the customer chose
	Late        bool       `json:"late,omitempty"`
	OutAt       *time.Time `json:"out_at,omitempty"`
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`

	Carrier *Carrier `json:"carrier,omitempty"`
	// Reason is why it couldn't be delivered.
	Reason string `json:"reason,omitempty"`
	// Proof is what the driver must show.
	Proof ProofKind `json:"proof,omitempty"`
	// ProofURL shows the photo or signature taken.
	ProofURL string `json:"proof_url,omitempty"`
	// HandedIn is that the money collected was handed over.
	HandedIn bool `json:"handed_in,omitempty"`
	// Pay is what the driver earns for it.
	Pay int64 `json:"pay,omitempty"`
	// Tracking is an outside courier's number of the parcel, and Progress
	// what the courier last said about it.
	Tracking string `json:"tracking,omitempty"`
	Progress string `json:"progress,omitempty"`
	// MayCollect is that the driver or staff say when it was collected
	// (Collector), as no shop does.
	MayCollect bool `json:"may_collect,omitempty"`
	// AnswerBy is until when an offer can be accepted; then it goes to
	// someone else.
	AnswerBy *time.Time `json:"answer_by,omitempty"`
}

// Carrier is who a job can go out with: a driver, or a delivery company.
type Carrier struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Kind is "driver", "company", or "courier" for an outside courier: a
	// Sender sends jobs with those.
	Kind string `json:"kind"`
	// Out is how many jobs they have on the road.
	Out int `json:"out"`
	// OnDuty is that they take jobs now.
	OnDuty bool `json:"on_duty"`
	// Vehicles an outside courier can be asked to come with (none: it can't
	// be asked for a pickup).
	Vehicles []string `json:"vehicles,omitempty"`
}

// Me is the signed-in driver.
type Me struct {
	Name     string `json:"name"`
	OnDuty   bool   `json:"on_duty"`
	Currency string `json:"currency,omitempty"`
	// ToHandIn is the money of delivered jobs not handed over yet.
	ToHandIn int64 `json:"to_hand_in"`
	// Pay is what they earned today, when the business pays per delivery.
	Pay int64 `json:"pay"`
}

// Proof is what the driver recorded at the door.
type Proof struct {
	// Image is the photo or the drawn signature (PNG, JPEG or WebP).
	Image []byte
	Code  string
	// Receiver is who took it, when not the customer.
	Receiver string
}

// Check refuses a proof that isn't what kind asks for. Whoever keeps the
// jobs checks the code itself.
func (p Proof) Check(kind ProofKind) error {
	switch kind {
	case PhotoProof:
		if len(p.Image) == 0 {
			return Error("Take a photo of the delivery first.")
		}
	case SignatureProof:
		if len(p.Image) == 0 {
			return Error("Ask the customer to sign first.")
		}
	case CodeProof:
		if strings.TrimSpace(p.Code) == "" {
			return Error("Ask the customer for their delivery code.")
		}
	}
	return nil
}

// MaxImage is the largest proof image, in bytes.
const MaxImage = 8 << 20

// DecodeImage reads the base64 image a screen sends ("" is none).
func DecodeImage(s string) ([]byte, error) {
	if s = strings.TrimSpace(s); s == "" {
		return nil, nil
	}
	if i := strings.Index(s, ";base64,"); i >= 0 && strings.HasPrefix(s, "data:") {
		s = s[i+len(";base64,"):]
	}
	if base64.StdEncoding.DecodedLen(len(s)) > MaxImage+3 {
		return nil, Error("The photo is too large.")
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, Error("The photo could not be read. Take it again.")
	}
	return b, nil
}

// Driver is the driver app of one signed-in driver. Every method sees only
// that driver's jobs.
type Driver interface {
	Me(ctx context.Context) (*Me, error)
	SetDuty(ctx context.Context, on bool) error
	// Jobs are the ones offered, assigned and out, then today's.
	Jobs(ctx context.Context) ([]Job, error)
	Accept(ctx context.Context, id string) error
	Decline(ctx context.Context, id, reason string) error
	Deliver(ctx context.Context, id string, p Proof) error
	Fail(ctx context.Context, id, reason string) error
	// History pages through finished jobs, newest first; more says there
	// are others after this page (pages start at 1).
	History(ctx context.Context, page int) (jobs []Job, more bool, err error)
}

// Board is a dispatch board.
type Board struct {
	Jobs     []Job     `json:"jobs"`
	Carriers []Carrier `json:"carriers"`
	// Places are the branches to choose from (none: only one).
	Places []Place `json:"places,omitempty"`
	Place  string  `json:"place,omitempty"`
	// MayAssign is that the user may hand jobs out, not only look.
	MayAssign bool `json:"may_assign"`
	// MayDecline and MayHandOver are set for a Dispatcher that is also a
	// Decliner, or a HandsOver.
	MayDecline  bool `json:"may_decline,omitempty"`
	MayHandOver bool `json:"may_hand_over,omitempty"`
}

// Place is a branch the board can show, or where an outside courier
// delivers.
type Place struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Dispatcher is a dispatch board for one signed-in user.
type Dispatcher interface {
	Board(ctx context.Context, place string) (*Board, error)
	// Assign gives one job to a carrier, or moves it to another.
	Assign(ctx context.Context, id string, carrier string) error
	// Deliver and Fail mark a job for a driver who can't.
	Deliver(ctx context.Context, id string) error
	Fail(ctx context.Context, id, reason string) error
}

// Decliner is a Dispatcher whose jobs are offered by others, such as a
// delivery company's: it can turn one down until it is collected.
type Decliner interface {
	Decline(ctx context.Context, id, reason string) error
}

// HandsOver is a Dispatcher that gives jobs to carriers who collect them
// later, such as a shop that uses a delivery company: it says when a job
// left, or takes it back before that.
type HandsOver interface {
	HandOver(ctx context.Context, id string) error
	TakeBack(ctx context.Context, id string) error
}

// Collector is a Driver or a Dispatcher that hears when a job with
// MayCollect was collected.
type Collector interface {
	Collect(ctx context.Context, id string) error
}

// Suggestion is what a job would be sent with, for staff to check. Place is
// nil when the address doesn't say it clearly.
type Suggestion struct {
	ID       string `json:"id"`
	Place    *Place `json:"place"`
	Contents string `json:"contents"`
}

// Sender is a Dispatcher that sends jobs with outside couriers, which need
// to know the city as they call it.
type Sender interface {
	// Suggest looks at the jobs' addresses.
	Suggest(ctx context.Context, carrier string, ids []string) ([]Suggestion, error)
	// CourierPlaces finds where the courier delivers.
	CourierPlaces(ctx context.Context, carrier, search string) ([]Place, error)
	Send(ctx context.Context, id, carrier, place, contents string) error
	// Labels are the parcels' labels as one PDF.
	Labels(ctx context.Context, ids []string) ([]byte, error)
	// RequestPickup asks the courier to collect at a branch (Board.Place),
	// and returns its answer.
	RequestPickup(ctx context.Context, carrier, branch string, p Pickup) (string, error)
}

// Pickup is what a courier is told about parcels to collect.
type Pickup struct {
	Vehicle string `json:"vehicle"`
	Parcels int    `json:"parcels"`
	Note    string `json:"note"`
}
