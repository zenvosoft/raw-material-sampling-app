// Package domain holds the rules of incoming material sampling: how many
// containers are opened, which tests a lot needs, and when it may be used.
package domain

import (
	"fmt"
	"math"
	"strings"
	"time"

	"zenvosoft.com/raw-material-sampling-app/internal/platform/store"
)

// Settings are the rules of the site.
type Settings struct {
	store.Meta
	Site         string  `json:"site"`
	DueHours     int64   `json:"due_hours"`     // sampling is due this long after arrival
	SetupMinutes float64 `json:"setup_minutes"` // booth preparation and cleaning per lot
	EachMinutes  float64 `json:"each_minutes"`  // opening, sampling and closing one container
	DayMinutes   float64 `json:"day_minutes"`   // sampling time available per day
	RetainMonths int64   `json:"retain_months"` // retained sample is kept this long after expiry, or after arrival without expiry
	WarnDays     int64   `json:"warn_days"`     // retest and expiry are announced this many days before
}

func defaults() Settings {
	return Settings{DueHours: 24, SetupMinutes: 20, EachMinutes: 6, DayMinutes: 420, RetainMonths: 12, WarnDays: 30}
}

// Kinds of sampling plan.
const (
	PlanAll     = "all"
	PlanRoot    = "root"
	PlanFixed   = "fixed"
	PlanPercent = "percent"
	PlanTable   = "table"
)

// Plan says how many containers of a delivery are opened.
type Plan struct {
	store.Meta
	Code    string  `json:"code"`
	Name    string  `json:"name"`
	Kind    string  `json:"kind"`
	Factor  float64 `json:"factor"`  // root: plus + factor x square root of N
	Plus    float64 `json:"plus"`    // root
	Count   int64   `json:"count"`   // fixed
	Percent float64 `json:"percent"` // percent
	Table   string  `json:"table"`   // table: one line per lot size, "up to, open, accept"
	Active  bool    `json:"active"`
}

// Label names the plan in lists.
func (p Plan) Label() string { return p.Code + " " + p.Name }

// Text describes the plan in words.
func (p Plan) Text() string {
	switch p.Kind {
	case PlanAll:
		return "every container"
	case PlanRoot:
		return fmt.Sprintf("%s + %s x square root of N, rounded up", trim(p.Plus), trim(p.Factor))
	case PlanFixed:
		return fmt.Sprintf("%d containers", p.Count)
	case PlanPercent:
		return trim(p.Percent) + " % of the containers, rounded up"
	}
	return "from a table of lot sizes"
}

// Size returns how many of n containers are opened, and how many of the
// opened containers may fail a counted test. It never exceeds n.
func (p Plan) Size(n int64) (open, accept int64) {
	if n < 1 {
		return 0, 0
	}
	// The small number keeps 0.4 x 5 = 2.0000000000000004 from becoming 3.
	up := func(v float64) int64 { return int64(math.Ceil(v - 1e-9)) }
	switch p.Kind {
	case PlanAll:
		open = n
	case PlanRoot:
		open = up(p.Plus + p.Factor*math.Sqrt(float64(n)))
	case PlanFixed:
		open = p.Count
	case PlanPercent:
		open = up(float64(n) * p.Percent / 100)
	case PlanTable:
		rows, _ := parseTable(p.Table)
		for _, r := range rows {
			open, accept = r.open, r.accept
			if n <= r.upTo {
				break
			}
		}
	}
	open = min(max(open, 1), n)
	return open, min(accept, open-1)
}

// Material is a raw material or packaging material that is bought.
type Material struct {
	store.Meta
	Code         string  `json:"code"`
	Name         string  `json:"name"`
	Unit         string  `json:"unit"`
	PlanID       int64   `json:"plan_id"`
	Care         string  `json:"care"` // protection and handling while sampling
	Storage      string  `json:"storage"`
	RetestMonths int64   `json:"retest_months"` // 0 = no retest
	RetainAmount float64 `json:"retain_amount"` // gram
	QualifyLots  int64   `json:"qualify_lots"`  // clean lots in a row before reduced testing; 0 = never
	FullEvery    int64   `json:"full_every"`    // every k-th lot is tested in full anyway
	GapMonths    int64   `json:"gap_months"`    // a longer break ends reduced testing; 0 = no limit
	Active       bool    `json:"active"`
}

// Label names the material in lists.
func (m Material) Label() string { return m.Code + " " + m.Name }

// Kinds and scopes of a test.
const (
	KindNumber     = "number"
	KindCheck      = "check"
	ScopeEach      = "each"      // every opened container
	ScopeComposite = "composite" // one mixture of all opened containers
)

// Spec is what a test asks for. A sampling job keeps its own copy, so that a
// later change of the material does not move the limits of an old lot.
type Spec struct {
	Position int64   `json:"position"`
	Name     string  `json:"name"`
	Method   string  `json:"method"`
	Kind     string  `json:"kind"`
	Scope    string  `json:"scope"`
	Unit     string  `json:"unit"`
	HasMin   bool    `json:"has_min"`
	Min      float64 `json:"min"`
	HasMax   bool    `json:"has_max"`
	Max      float64 `json:"max"`
	Expected string  `json:"expected"` // check: what is accepted
	Amount   float64 `json:"amount"`   // gram needed for one test
	Always   bool    `json:"always"`   // also tested on reduced lots
	COA      bool    `json:"coa"`      // the supplier's certificate states a value
	COATol   float64 `json:"coa_tol"`  // largest difference between own value and certificate; 0 = not compared
	Critical bool    `json:"critical"` // failure can only be rejected
	Counted  bool    `json:"counted"`  // failures are compared with the acceptance number of the plan
}

// Number reports whether the test gives a number.
func (s Spec) Number() bool { return s.Kind == KindNumber }

// Each reports whether every opened container is tested.
func (s Spec) Each() bool { return s.Scope == ScopeEach }

// Limits describes what is accepted.
func (s Spec) Limits() string {
	unit := ""
	if s.Unit != "" {
		unit = " " + s.Unit
	}
	switch {
	case !s.Number():
		return s.Expected
	case s.HasMin && s.HasMax:
		return trim(s.Min) + " to " + trim(s.Max) + unit
	case s.HasMin:
		return "at least " + trim(s.Min) + unit
	case s.HasMax:
		return "at most " + trim(s.Max) + unit
	}
	return "report only"
}

// Within reports whether a value meets the limits, limits included.
func (s Spec) Within(v float64) bool {
	return !(s.HasMin && v < s.Min) && !(s.HasMax && v > s.Max)
}

// Test is one line of the specification of a material.
type Test struct {
	store.Meta
	MaterialID int64 `json:"material_id"`
	Spec
}

// States of a source.
const (
	SourceApproved = "approved"
	SourceTrial    = "trial"
	SourceBlocked  = "blocked"
)

// Supplier sells materials.
type Supplier struct {
	store.Meta
	Code   string `json:"code"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// Label names the supplier in lists.
func (s Supplier) Label() string { return s.Code + " " + s.Name }

// Source is the approval of one supplier for one material.
type Source struct {
	store.Meta
	MaterialID int64  `json:"material_id"`
	SupplierID int64  `json:"supplier_id"`
	State      string `json:"state"`
	Note       string `json:"note"`
}

// States of a lot.
const (
	LotExpected    = "expected"
	LotQuarantine  = "quarantine"
	LotReleased    = "released"
	LotConditional = "conditional"
	LotRejected    = "rejected"
	LotCancelled   = "cancelled"
)

// LotStates lists the states in the order of a lot's life.
var LotStates = []string{LotExpected, LotQuarantine, LotReleased, LotConditional, LotRejected, LotCancelled}

// LotStateText names a state.
func LotStateText(s string) string {
	switch s {
	case LotExpected:
		return "Expected"
	case LotQuarantine:
		return "Quarantine"
	case LotReleased:
		return "Released"
	case LotConditional:
		return "Released with condition"
	case LotRejected:
		return "Rejected"
	case LotCancelled:
		return "Cancelled"
	}
	return s
}

// Lot is one delivery of one supplier lot.
type Lot struct {
	store.Meta
	MaterialID  int64     `json:"material_id"`
	SupplierID  int64     `json:"supplier_id"`
	SupplierLot string    `json:"supplier_lot"`
	Order       string    `json:"order"`
	Quantity    float64   `json:"quantity"`
	Containers  int64     `json:"containers"`
	Damaged     []int64   `json:"damaged"` // numbers of damaged containers, set aside and never sampled
	Expected    time.Time `json:"expected"`
	Arrived     time.Time `json:"arrived"`
	ReceivedBy  string    `json:"received_by"`
	Expiry      time.Time `json:"expiry"`
	Retest      time.Time `json:"retest"`
	Place       string    `json:"place"`
	COARef      string    `json:"coa_ref"`
	Status      string    `json:"status"`
	Clean       bool      `json:"clean"` // released, and own values agreed with the certificate
	DecidedBy   string    `json:"decided_by"`
	DecidedAt   time.Time `json:"decided_at"`
	Decision    string    `json:"decision"`
	Reference   string    `json:"reference"` // deviation number of a release with condition
}

// Number is the lot number used on labels and in the API.
func (l Lot) Number() string { return fmt.Sprintf("RM-%06d", l.ID) }

// StatusText names the state.
func (l Lot) StatusText() string { return LotStateText(l.Status) }

// Decided reports whether quality has decided.
func (l Lot) Decided() bool {
	return l.Status == LotReleased || l.Status == LotConditional || l.Status == LotRejected
}

// DamagedText lists the damaged containers.
func (l Lot) DamagedText() string { return numbers(l.Damaged) }

// Usable reports whether the lot may be used on the day of now, and why not.
// A lot is good through its expiry day and up to the day before its retest day.
func (l Lot) Usable(now time.Time) (bool, string) {
	today := Day(now)
	switch {
	case l.Status != LotReleased && l.Status != LotConditional:
		return false, "The lot is not released: " + strings.ToLower(l.StatusText()) + "."
	case !l.Expiry.IsZero() && Day(l.Expiry).Before(today):
		return false, "The lot expired on " + l.Expiry.Local().Format("2006-01-02") + "."
	case !l.Retest.IsZero() && !today.Before(Day(l.Retest)):
		return false, "The lot must be retested since " + l.Retest.Local().Format("2006-01-02") + "."
	case l.Status == LotConditional:
		return true, "Released with a condition: " + l.Decision
	}
	return true, "Released."
}

// States and reasons of a sampling job.
const (
	JobOpen    = "open"
	JobTesting = "testing"
	JobDone    = "done"

	ReasonArrival = "arrival"
	ReasonRetest  = "retest"
	ReasonRepeat  = "repeat"

	LevelFull    = "full"
	LevelReduced = "reduced"
)

// Job is one sampling of a lot, with the tests that belong to it.
type Job struct {
	store.Meta
	LotID        int64     `json:"lot_id"`
	Round        int64     `json:"round"`
	Reason       string    `json:"reason"`
	ReasonNote   string    `json:"reason_note"`
	Level        string    `json:"level"`
	LevelWhy     string    `json:"level_why"`
	PlanText     string    `json:"plan_text"`
	Eligible     int64     `json:"eligible"` // containers the draw was made from
	Open         int64     `json:"open"`     // containers to open
	Accept       int64     `json:"accept"`
	Excluded     []int64   `json:"excluded"` // damaged or already empty
	NeedEach     float64   `json:"need_each"`
	RetainAmount float64   `json:"retain_amount"`
	Due          time.Time `json:"due"`
	Assigned     string    `json:"assigned"`
	Status       string    `json:"status"`
	Outcome      string    `json:"outcome"`
	DecidedBy    string    `json:"decided_by"`
	DecidedAt    time.Time `json:"decided_at"`
	Decision     string    `json:"decision"`
	Booth        string    `json:"booth"`
	SampledBy    string    `json:"sampled_by"`
	SampledAt    time.Time `json:"sampled_at"`
	RetainPlace  string    `json:"retain_place"`
	RetainUntil  time.Time `json:"retain_until"`
	RetainGone   time.Time `json:"retain_gone"`
	RetainGoneBy string    `json:"retain_gone_by"`
	RetainNote   string    `json:"retain_note"`
}

// Number is the sample number used on labels and in the API.
func (j Job) Number() string { return fmt.Sprintf("SP-%06d", j.ID) }

// Late reports whether sampling is overdue.
func (j Job) Late() bool { return j.Status == JobOpen && time.Now().After(j.Due) }

// Reduced reports whether some tests are accepted from the certificate.
func (j Job) Reduced() bool { return j.Level == LevelReduced }

// Kept reports whether a retained sample is in storage.
func (j Job) Kept() bool {
	return j.RetainAmount > 0 && !j.SampledAt.IsZero() && j.RetainGone.IsZero()
}

// StatusText names the state of the job.
func (j Job) StatusText() string {
	switch j.Status {
	case JobOpen:
		return "To be sampled"
	case JobTesting:
		return "Testing"
	}
	return "Decided: " + strings.ToLower(LotStateText(j.Outcome))
}

// ReasonText names why the lot is sampled.
func (j Job) ReasonText() string {
	switch j.Reason {
	case ReasonRetest:
		return "Retest"
	case ReasonRepeat:
		return "Sampled again"
	}
	return "Arrival"
}

// JobTest is the frozen copy of a test, with the value of the certificate.
type JobTest struct {
	store.Meta
	JobID int64 `json:"job_id"`
	Spec
	Own      bool    `json:"own"` // tested here; false = accepted from the certificate
	COASet   bool    `json:"coa_set"`
	COAValue float64 `json:"coa_value"`
	COAPass  bool    `json:"coa_pass"`
	COABy    string  `json:"coa_by"`
}

// COAOK reports whether the certificate meets our limits.
func (t JobTest) COAOK() bool {
	if t.Number() {
		return t.Within(t.COAValue)
	}
	return t.COAPass
}

// COAText shows the certificate value.
func (t JobTest) COAText() string {
	switch {
	case !t.COASet:
		return ""
	case t.Number():
		return trim(t.COAValue)
	case t.COAPass:
		return "conforms"
	}
	return "does not conform"
}

// Draw is one container chosen for sampling.
type Draw struct {
	store.Meta
	JobID     int64     `json:"job_id"`
	Container int64     `json:"container"`
	State     string    `json:"state"`
	Amount    float64   `json:"amount"`
	SealBad   bool      `json:"seal_bad"`
	Note      string    `json:"note"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`
}

// States of a chosen container.
const (
	DrawTodo     = "todo"
	DrawTaken    = "taken"
	DrawReplaced = "replaced"
)

// Result is one value measured on a sample. Container 0 is the composite.
type Result struct {
	store.Meta
	JobID      int64   `json:"job_id"`
	TestID     int64   `json:"test_id"`
	Container  int64   `json:"container"`
	Value      float64 `json:"value"`
	OK         bool    `json:"ok"`
	Instrument string  `json:"instrument"`
	Note       string  `json:"note"`
	By         string  `json:"by"`
	VoidBy     string  `json:"void_by"`
	VoidWhy    string  `json:"void_why"`
}

// ContainerText names the sample of the result.
func (r Result) ContainerText() string { return containerText(r.Container) }

func containerText(n int64) string {
	if n == 0 {
		return "Composite"
	}
	return fmt.Sprintf("Container %d", n)
}
