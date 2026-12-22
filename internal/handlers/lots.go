package handlers

import (
	"fmt"
	"html/template"
	"net/url"
	"strconv"

	"zenvosoft.com/raw-material-sampling-app/internal/domain"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/web"
)

func (h *handler) lotList(c *web.Ctx) error {
	q, state := c.Query("q"), c.Query("state")
	rows, err := h.svc.Lots(q, state)
	if err != nil {
		return err
	}
	return h.showLots(c, q, state, rows)
}

func (h *handler) showLots(c *web.Ctx, q, state string, rows []domain.LotRow) error {
	var states []web.Option
	for _, s := range domain.LotStates {
		states = append(states, web.Option{Value: s, Label: domain.LotStateText(s)})
	}
	states = append(states, web.Option{Value: "unusable", Label: "Released, but expired or due for retest"})
	items, pager := web.Paginate(c, rows, 25)
	return c.Render("lots", "Lots", struct {
		Q, State string
		States   []web.Option
		Rows     []domain.LotRow
		Pager    web.Pager
		Export   string
	}{q, state, states, items, pager, "/lots.csv?" + url.Values{"q": {q}, "state": {state}}.Encode()})
}

func (h *handler) lotCSV(c *web.Ctx) error {
	list, err := h.svc.Lots(c.Query("q"), c.Query("state"))
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		l := r.Lot
		usable := "no"
		if r.Usable() {
			usable = "yes"
		}
		rows = append(rows, []string{l.Number(), r.Material.Code, r.Material.Name, r.Supplier.Code, l.SupplierLot, l.Order, web.FormatFloat(l.Quantity), r.Material.Unit,
			strconv.FormatInt(l.Containers, 10), l.DamagedText(), web.FormatDateTime(l.Arrived), web.FormatDate(l.Expiry), web.FormatDate(l.Retest), l.StatusText(), usable,
			l.DecidedBy, web.FormatDateTime(l.DecidedAt), l.Decision, l.Reference, l.Place})
	}
	return c.CSV("lots.csv", []string{"Lot", "Material", "Name", "Supplier", "Supplier lot", "Order", "Quantity", "Unit", "Containers", "Damaged", "Arrived", "Expiry", "Retest",
		"State", "Usable today", "Decided by", "Decided at", "Decision note", "Reference", "Place"}, rows)
}

type lotForm struct {
	F         *web.Form
	Materials []web.Option
	Suppliers []web.Option
}

func (h *handler) lotForm(f *web.Form) (lotForm, error) {
	d := lotForm{F: f}
	materials, err := h.svc.Materials("")
	if err != nil {
		return d, err
	}
	for _, m := range materials {
		if m.Active {
			d.Materials = append(d.Materials, web.Option{Value: web.IDString(m.ID), Label: m.Label()})
		}
	}
	suppliers, err := h.svc.Suppliers()
	for _, s := range suppliers {
		if s.Active {
			d.Suppliers = append(d.Suppliers, web.Option{Value: web.IDString(s.ID), Label: s.Label()})
		}
	}
	return d, err
}

func (h *handler) lotNew(c *web.Ctx) error {
	d, err := h.lotForm(web.NewForm(map[string]string{"material_id": c.Query("material"), "expected": web.FormatDate(domain.Today())}))
	if err != nil {
		return err
	}
	return c.Render("lot_new", "Add a delivery", d)
}

func (h *handler) lotAnnounce(c *web.Ctx) error {
	f := c.Form()
	in := domain.Lot{
		MaterialID:  f.ID("material_id", "Material", true),
		SupplierID:  f.ID("supplier_id", "Supplier", true),
		SupplierLot: f.Text("supplier_lot", "Supplier lot", 60, false),
		Order:       f.Text("order", "Order number", 60, false),
		Quantity:    f.Float("quantity", "Quantity", 0.000001, 1e9, true),
		Containers:  f.Int("containers", "Containers", 1, 5000, true),
		Expected:    f.Date("expected", "Expected on", true),
	}
	if f.OK() {
		l, err := h.svc.Announce(c.Actor(), in)
		if err == nil {
			if f.Get("next") == "receive" {
				return c.Redirect(lotPath(l.ID)+"/receive", "", "")
			}
			return c.Redirect(lotPath(l.ID), "ok", "Delivery announced. The sampling work is now in the workload.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := h.lotForm(f)
	if err != nil {
		return err
	}
	return c.RenderInvalid("lot_new", "Add a delivery", d)
}

type lotPage struct {
	domain.LotView
	F       *web.Form
	Reasons []web.Option
}

func (h *handler) lot(c *web.Ctx, f *web.Form) (lotPage, error) {
	id, err := c.PathID()
	if err != nil {
		return lotPage{}, err
	}
	v, err := h.svc.LotDetail(id)
	return lotPage{v, f, []web.Option{
		{Value: domain.ReasonRetest, Label: "Retest of stored material"},
		{Value: domain.ReasonRepeat, Label: "Sampling again, with a cause"},
	}}, err
}

func (h *handler) lotShow(c *web.Ctx) error {
	d, err := h.lot(c, web.NewForm(nil))
	if err != nil {
		return err
	}
	return c.Render("lot", d.Lot.Number(), d)
}

func (h *handler) receiveForm(c *web.Ctx) error {
	d, err := h.lot(c, nil)
	if err != nil {
		return err
	}
	d.F = web.NewForm(map[string]string{"supplier_lot": d.Lot.SupplierLot, "quantity": web.FormatFloat(d.Lot.Quantity), "containers": web.IDString(d.Lot.Containers)})
	return c.Render("lot_receive", "Receive "+d.Lot.Number(), d)
}

func (h *handler) receive(c *web.Ctx) error {
	f := c.Form()
	d, err := h.lot(c, f)
	if err != nil {
		return err
	}
	in := domain.Arrival{
		LotID:       d.Lot.ID,
		SupplierLot: f.Text("supplier_lot", "Supplier lot", 60, true),
		Quantity:    f.Float("quantity", "Quantity", 0.000001, 1e9, true),
		Containers:  f.Int("containers", "Containers", 1, 5000, true),
		Damaged:     f.Text("damaged", "Damaged containers", 400, false),
		Expiry:      f.Date("expiry", "Expiry", false),
		Place:       f.Text("place", "Quarantine place", 60, true),
		COARef:      f.Text("coa_ref", "Certificate number", 80, false),
		Again:       f.Bool("again"),
	}
	if !f.Bool("label_ok") {
		f.Fail("label_ok", "Compare the labels of the containers with the delivery note first, then tick the box.")
	}
	if f.OK() {
		job, err := h.svc.Receive(c.Actor(), in)
		if err == nil {
			return c.Redirect(jobPath(job), "ok", "Lot received and in quarantine. These containers were drawn for sampling.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("lot_receive", "Receive "+d.Lot.Number(), d)
}

func (h *handler) lotEdit(c *web.Ctx) error {
	d, err := h.lot(c, nil)
	if err != nil {
		return err
	}
	l := d.Lot
	d.F = web.NewForm(map[string]string{"supplier_lot": l.SupplierLot, "order": l.Order, "quantity": web.FormatFloat(l.Quantity), "expiry": web.FormatDate(l.Expiry), "place": l.Place})
	return c.Render("lot_edit", "Edit "+l.Number(), d)
}

func (h *handler) lotSave(c *web.Ctx) error {
	f := c.Form()
	d, err := h.lot(c, f)
	if err != nil {
		return err
	}
	in := domain.Lot{
		SupplierLot: f.Text("supplier_lot", "Supplier lot", 60, false),
		Order:       f.Text("order", "Order number", 60, false),
		Quantity:    f.Float("quantity", "Quantity", 0.000001, 1e9, true),
		Expiry:      f.Date("expiry", "Expiry", false),
		Place:       f.Text("place", "Place", 60, false),
	}
	if f.OK() {
		err := h.svc.EditLot(c.Actor(), d.Lot.ID, in)
		if err == nil {
			return c.Redirect(lotPath(d.Lot.ID), "ok", "Lot changed.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("lot_edit", "Edit "+d.Lot.Number(), d)
}

func (h *handler) lotCancel(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	why := f.Text("why", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.CancelLot(c.Actor(), id, why); err != nil {
		return err
	}
	return c.Redirect(lotPath(id), "ok", "Delivery cancelled.")
}

func (h *handler) sampleAgain(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	reason := f.Choice("reason", "Reason", []web.Option{{Value: domain.ReasonRetest}, {Value: domain.ReasonRepeat}}, true)
	note := f.Text("note", "Cause", 300, false)
	empty := f.Text("empty", "Empty containers", 400, false)
	if !f.OK() {
		return formFault(f)
	}
	job, err := h.svc.SampleAgain(c.Actor(), id, reason, note, empty)
	if err != nil {
		return err
	}
	return c.Redirect(jobPath(job), "ok", "The lot is back in quarantine. New containers were drawn.")
}

// labelData is one label on the print page.
type labelData struct {
	Title string
	Kind  string // good, bad or empty: the look of the title
	Code  string
	Bars  template.HTML
	Lines []string
}

type labelPage struct {
	Back   string
	Labels []labelData
}

func (h *handler) lotLabel(c *web.Ctx) error {
	d, err := h.lot(c, nil)
	if err != nil {
		return err
	}
	l := d.Lot
	bars, err := code39(l.Number())
	if err != nil {
		return err
	}
	x := labelData{Title: "QUARANTINE", Kind: "warn", Code: l.Number(), Bars: bars, Lines: []string{d.Material.Label(), "Supplier lot " + l.SupplierLot}}
	switch l.Status {
	case domain.LotReleased, domain.LotConditional:
		x.Title, x.Kind = "RELEASED", "good"
		if l.Status == domain.LotConditional {
			x.Title = "RELEASED WITH CONDITION"
			x.Lines = append(x.Lines, l.Reference+": "+l.Decision)
		}
		if !d.Usable() {
			x.Title, x.Kind = "BLOCKED", "bad"
			x.Lines = append(x.Lines, d.UseText())
		}
	case domain.LotRejected:
		x.Title, x.Kind = "REJECTED", "bad"
	case domain.LotExpected, domain.LotCancelled:
		x.Title = "NOT RECEIVED"
	}
	if !l.Expiry.IsZero() {
		x.Lines = append(x.Lines, "Expiry "+web.FormatDate(l.Expiry))
	}
	if !l.Retest.IsZero() {
		x.Lines = append(x.Lines, "Retest on "+web.FormatDate(l.Retest))
	}
	x.Lines = append(x.Lines, fmt.Sprintf("%d containers", l.Containers))
	return c.Render("labels", "Label "+l.Number(), labelPage{Back: lotPath(l.ID), Labels: []labelData{x}})
}
