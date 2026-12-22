package handlers

import (
	"net/http"
	"time"

	"zenvosoft.com/raw-material-sampling-app/internal/domain"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/auth"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/fault"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/web"
)

func (h *handler) registerAPI(app *web.App) {
	app.API("GET /api/v1/lots/{number}", auth.Viewer, h.apiLot)
	app.API("POST /api/v1/deliveries", auth.Operator, h.apiDelivery)
	app.API("GET /api/v1/samples", auth.Viewer, h.apiSamples)
	app.API("GET /api/v1/samples/{number}", auth.Viewer, h.apiSample)
	app.API("POST /api/v1/samples/{number}/results", auth.Operator, h.apiResults)
}

type apiLot struct {
	Lot         string  `json:"lot"`
	Material    string  `json:"material"`
	Supplier    string  `json:"supplier"`
	SupplierLot string  `json:"supplier_lot"`
	Quantity    float64 `json:"quantity"`
	Unit        string  `json:"unit"`
	State       string  `json:"state"`
	Usable      bool    `json:"usable"`
	Reason      string  `json:"reason"`
	Expiry      string  `json:"expiry,omitempty"`
	Retest      string  `json:"retest,omitempty"`
}

func lotJSON(r domain.LotRow) apiLot {
	l := r.Lot
	return apiLot{Lot: l.Number(), Material: r.Material.Code, Supplier: r.Supplier.Code, SupplierLot: l.SupplierLot, Quantity: l.Quantity, Unit: r.Material.Unit,
		State: l.Status, Usable: r.Usable(), Reason: r.UseText(), Expiry: web.FormatDate(l.Expiry), Retest: web.FormatDate(l.Retest)}
}

// apiLot tells production or a warehouse system whether a lot may be used.
func (h *handler) apiLot(c *web.Ctx) error {
	r, err := h.svc.LotByNumber(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, lotJSON(r))
}

// apiDelivery announces a delivery, usually from the purchasing system.
func (h *handler) apiDelivery(c *web.Ctx) error {
	var in struct {
		Material    string  `json:"material"`
		Supplier    string  `json:"supplier"`
		SupplierLot string  `json:"supplier_lot"`
		Order       string  `json:"order"`
		Quantity    float64 `json:"quantity"`
		Containers  int64   `json:"containers"`
		Expected    string  `json:"expected"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	day, err := time.ParseInLocation("2006-01-02", in.Expected, time.Local)
	if err != nil {
		return fault.Invalid("expected", "Write expected as a date: 2026-01-31.")
	}
	if in.Containers < 1 || in.Containers > 5000 || in.Quantity <= 0 || in.Quantity > 1e9 {
		return fault.Invalid("containers", "Send containers from 1 to 5000 and a quantity above zero.")
	}
	if len(in.SupplierLot) > 60 || len(in.Order) > 60 {
		return fault.Invalid("order", "Supplier lot and order must be at most 60 characters.")
	}
	m, s, err := h.svc.FindIDs(in.Material, in.Supplier)
	if err != nil {
		return err
	}
	l, err := h.svc.Announce(c.Actor(), domain.Lot{MaterialID: m, SupplierID: s, SupplierLot: in.SupplierLot, Order: in.Order, Quantity: in.Quantity, Containers: in.Containers, Expected: day})
	if err != nil {
		return err
	}
	r, err := h.svc.LotByNumber(l.Number())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, lotJSON(r))
}

type apiTest struct {
	Test      string   `json:"test"`
	Method    string   `json:"method,omitempty"`
	Limits    string   `json:"limits"`
	State     string   `json:"state"`
	Missing   []int64  `json:"missing"` // containers without a result; 0 is the composite
	Mean      *float64 `json:"mean,omitempty"`
	OnReduced bool     `json:"accepted_from_certificate"`
}

type apiSample struct {
	Sample     string    `json:"sample"`
	Lot        string    `json:"lot"`
	Material   string    `json:"material"`
	State      string    `json:"state"`
	Level      string    `json:"level"`
	Due        string    `json:"due"`
	Containers []int64   `json:"containers"`
	Verdict    string    `json:"verdict,omitempty"`
	Tests      []apiTest `json:"tests"`
}

func (h *handler) sampleJSON(c *web.Ctx, status int, id int64) error {
	v, err := h.svc.JobDetail(id)
	if err != nil {
		return err
	}
	out := apiSample{Sample: v.Job.Number(), Lot: v.Lot.Number(), Material: v.Material.Code, State: v.Job.Status, Level: v.Job.Level, Due: stamp(v.Job.Due), Verdict: v.Verdict.Text,
		Containers: []int64{}, Tests: []apiTest{}}
	for _, d := range v.Draws {
		if d.State != domain.DrawReplaced {
			out.Containers = append(out.Containers, d.Container)
		}
	}
	for _, l := range v.Verdict.Lines {
		t := apiTest{Test: l.Test.Name, Method: l.Test.Method, Limits: l.Test.Limits(), State: l.State, Missing: l.Missing, OnReduced: !l.Test.Own}
		if t.Missing == nil {
			t.Missing = []int64{}
		}
		if l.Test.Number() && len(l.Results) > 0 {
			t.Mean = &l.Mean
		}
		out.Tests = append(out.Tests, t)
	}
	return c.JSON(status, out)
}

// apiSamples is the worklist: every job that is not decided.
func (h *handler) apiSamples(c *web.Ctx) error {
	rows, err := h.svc.Jobs("", "", "")
	if err != nil {
		return err
	}
	type item struct {
		Sample   string `json:"sample"`
		Lot      string `json:"lot"`
		Material string `json:"material"`
		State    string `json:"state"`
		Due      string `json:"due"`
		Late     bool   `json:"late"`
		Left     int    `json:"containers_left"`
		Waiting  int    `json:"tests_open"`
	}
	out := []item{}
	for _, r := range rows {
		if r.Job.Status != domain.JobDone {
			out = append(out, item{r.Job.Number(), r.Lot.Number(), r.Material.Code, r.Job.Status, stamp(r.Job.Due), r.Job.Late(), r.Left, r.Verdict.Waiting})
		}
	}
	return c.JSON(http.StatusOK, out)
}

func (h *handler) apiSample(c *web.Ctx) error {
	j, err := h.svc.JobByNumber(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	return h.sampleJSON(c, http.StatusOK, j.ID)
}

// apiResults records results from an instrument or a laboratory system.
// Either all results of a call are saved or none.
func (h *handler) apiResults(c *web.Ctx) error {
	j, err := h.svc.JobByNumber(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	var in struct {
		Instrument string `json:"instrument"`
		Note       string `json:"note"`
		Results    []struct {
			Test      string   `json:"test"`
			Container int64    `json:"container"`
			Value     *float64 `json:"value"`
			Pass      *bool    `json:"pass"`
		} `json:"results"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	if len([]rune(in.Instrument)) > 80 || len([]rune(in.Note)) > 200 {
		return fault.Invalid("instrument", "Instrument may have 80 and note 200 characters.")
	}
	v, err := h.svc.JobDetail(j.ID)
	if err != nil {
		return err
	}
	var list []domain.Reading
	for _, r := range in.Results {
		reading := domain.Reading{Container: r.Container}
		for _, l := range v.Verdict.Lines {
			if l.Test.Name != r.Test {
				continue
			}
			reading.TestID = l.Test.ID
			if l.Test.Number() != (r.Value != nil) || l.Test.Number() == (r.Pass != nil) {
				return fault.Invalid("results", "%s needs %s.", r.Test, map[bool]string{true: `a number in "value"`, false: `true or false in "pass"`}[l.Test.Number()])
			}
		}
		if reading.TestID == 0 {
			return fault.Invalid("results", "This sample has no test named %q.", r.Test)
		}
		if r.Value != nil {
			reading.Value = *r.Value
		} else {
			reading.Pass = *r.Pass
		}
		list = append(list, reading)
	}
	if _, err := h.svc.Record(c.Actor(), j.ID, in.Instrument, in.Note, list); err != nil {
		return err
	}
	return h.sampleJSON(c, http.StatusCreated, j.ID)
}
