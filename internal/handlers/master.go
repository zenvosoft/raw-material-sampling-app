package handlers

import (
	"fmt"
	"math"
	"strconv"

	"zenvosoft.com/raw-material-sampling-app/internal/domain"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/store"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/web"
)

// optionalID reads {id}, which "new" pages do not have.
func optionalID(c *web.Ctx) (int64, error) {
	if c.R.PathValue("id") == "" {
		return 0, nil
	}
	return c.PathID()
}

func (h *handler) materialList(c *web.Ctx) error {
	q := c.Query("q")
	list, err := h.svc.Materials(q)
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, list, 25)
	return c.Render("materials", "Materials", struct {
		Q     string
		Rows  []domain.Material
		Pager web.Pager
	}{q, items, pager})
}

type materialPage struct {
	domain.MaterialView
	F         *web.Form
	Suppliers []web.Option
	States    []web.Option
}

var sourceStates = []web.Option{
	{Value: domain.SourceTrial, Label: "Trial: always tested in full"},
	{Value: domain.SourceApproved, Label: "Approved: reduced testing possible"},
	{Value: domain.SourceBlocked, Label: "Blocked: no deliveries"},
}

func (h *handler) materialShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.MaterialDetail(id)
	if err != nil {
		return err
	}
	lf, err := h.lotForm(nil)
	if err != nil {
		return err
	}
	return c.Render("material", v.Material.Label(), materialPage{v, web.NewForm(nil), lf.Suppliers, sourceStates})
}

type editPage struct {
	F       *web.Form
	Edit    bool
	Back    string
	Title   string
	Options []web.Option
	More    []web.Option
}

func (h *handler) planOptions() ([]web.Option, error) {
	plans, err := h.svc.Plans()
	var out []web.Option
	for _, p := range plans {
		if p.Active {
			out = append(out, web.Option{Value: web.IDString(p.ID), Label: p.Label() + ": " + p.Text()})
		}
	}
	return out, err
}

func (h *handler) renderMaterial(c *web.Ctx, id int64, f *web.Form, invalid bool) error {
	d := editPage{F: f, Edit: id != 0, Back: "/materials", Title: "Add a material"}
	if id != 0 {
		d.Back, d.Title = fmt.Sprintf("/materials/%d", id), "Edit material"
	}
	var err error
	if d.Options, err = h.planOptions(); err != nil {
		return err
	}
	if invalid {
		return c.RenderInvalid("material_form", d.Title, d)
	}
	return c.Render("material_form", d.Title, d)
}

func (h *handler) materialForm(c *web.Ctx) error {
	id, err := optionalID(c)
	if err != nil {
		return err
	}
	if id == 0 {
		return h.renderMaterial(c, 0, web.NewForm(map[string]string{"unit": "kg", "qualify_lots": "0", "full_every": "5", "gap_months": "24", "retest_months": "0"}), false)
	}
	v, err := h.svc.MaterialDetail(id)
	if err != nil {
		return err
	}
	m := v.Material
	i := func(n int64) string { return strconv.FormatInt(n, 10) }
	return h.renderMaterial(c, id, web.NewForm(map[string]string{
		"code": m.Code, "name": m.Name, "unit": m.Unit, "plan_id": web.IDString(m.PlanID), "care": m.Care, "storage": m.Storage, "retest_months": i(m.RetestMonths),
		"retain_amount": positive(m.RetainAmount), "qualify_lots": i(m.QualifyLots), "full_every": i(m.FullEvery), "gap_months": i(m.GapMonths), "active": web.Checked(m.Active),
	}), false)
}

func (h *handler) materialSave(c *web.Ctx) error {
	id, err := optionalID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	m := domain.Material{
		Meta:         store.Meta{ID: id},
		Code:         f.Text("code", "Code", 30, true),
		Name:         f.Text("name", "Name", 120, true),
		Unit:         f.Text("unit", "Unit", 12, true),
		PlanID:       f.ID("plan_id", "Sampling plan", true),
		Care:         f.Text("care", "Protection while sampling", 300, false),
		Storage:      f.Text("storage", "Storage", 120, false),
		RetestMonths: f.Int("retest_months", "Retest after", 0, 240, false),
		RetainAmount: f.Float("retain_amount", "Retained sample", 0, 1e6, false),
		QualifyLots:  f.Int("qualify_lots", "Clean lots", 0, 100, false),
		FullEvery:    f.Int("full_every", "Full test every", 0, 100, false),
		GapMonths:    f.Int("gap_months", "Longest break", 0, 240, false),
		Active:       f.Bool("active"),
	}
	if f.OK() {
		saved, err := h.svc.SaveMaterial(c.Actor(), m)
		if err == nil {
			return c.Redirect(fmt.Sprintf("/materials/%d", saved), "ok", "Material saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return h.renderMaterial(c, id, f, true)
}

func (h *handler) importForm(c *web.Ctx) error {
	return c.Render("material_import", "Import materials", web.NewForm(nil))
}

func (h *handler) importSave(c *web.Ctx) error {
	f := c.Form()
	text := f.Text("text", "Text", 500_000, false)
	if text == "" {
		raw, err := c.Upload("file")
		if err != nil && !f.Absorb(err) {
			return err
		}
		text = string(raw)
	}
	if f.OK() {
		n, err := h.svc.ImportMaterials(c.Actor(), text)
		if err == nil {
			return c.Redirect("/materials", "ok", fmt.Sprintf("%d materials added. Enter their tests next.", n))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("material_import", "Import materials", f)
}

func (h *handler) sourceSave(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	v := domain.Source{MaterialID: id, SupplierID: f.ID("supplier_id", "Supplier", true), State: f.Choice("state", "State", sourceStates, true), Note: f.Text("note", "Note", 200, false)}
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.SaveSource(c.Actor(), v); err != nil {
		return err
	}
	return c.Redirect(fmt.Sprintf("/materials/%d", id), "ok", "Supplier saved for this material.")
}

var (
	kindOptions  = []web.Option{{Value: domain.KindNumber, Label: "A number with limits"}, {Value: domain.KindCheck, Label: "Pass or fail"}}
	scopeOptions = []web.Option{{Value: domain.ScopeEach, Label: "Every opened container"}, {Value: domain.ScopeComposite, Label: "One composite of all opened containers"}}
)

func (h *handler) renderTest(c *web.Ctx, m domain.Material, edit bool, f *web.Form, invalid bool) error {
	d := editPage{F: f, Edit: edit, Back: fmt.Sprintf("/materials/%d", m.ID), Title: "Test for " + m.Label(), Options: kindOptions, More: scopeOptions}
	if invalid {
		return c.RenderInvalid("test_form", d.Title, d)
	}
	return c.Render("test_form", d.Title, d)
}

func readTest(f *web.Form) domain.Test {
	var t domain.Test
	t.Position = f.Int("position", "Order", 0, 999, false)
	t.Name = f.Text("name", "Name", 80, true)
	t.Method = f.Text("method", "Method", 80, false)
	t.Kind = f.Choice("kind", "Kind", kindOptions, true)
	t.Scope = f.Choice("scope", "Tested on", scopeOptions, true)
	t.Unit = f.Text("unit", "Unit", 20, false)
	t.Min, t.HasMin = optional(f, "min", "Lower limit")
	t.Max, t.HasMax = optional(f, "max", "Upper limit")
	t.Expected = f.Text("expected", "Accepted", 200, false)
	t.Amount = f.Float("amount", "Amount", 0, 1e6, false)
	t.Always, t.COA, t.Critical, t.Counted = f.Bool("always"), f.Bool("coa"), f.Bool("critical"), f.Bool("counted")
	t.COATol = f.Float("coa_tol", "Allowed difference", 0, 1e9, false)
	return t
}

func (h *handler) testNew(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.MaterialDetail(id)
	if err != nil {
		return err
	}
	next := int64(10)
	if n := len(v.Tests); n > 0 {
		next = v.Tests[n-1].Position + 10
	}
	return h.renderTest(c, v.Material, false, web.NewForm(map[string]string{"position": web.IDString(next), "kind": domain.KindNumber, "scope": domain.ScopeComposite, "always": "on"}), false)
}

func (h *handler) testAdd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.MaterialDetail(id)
	if err != nil {
		return err
	}
	f := c.Form()
	t := readTest(f)
	t.MaterialID = id
	return h.storeTest(c, v.Material, f, t)
}

func (h *handler) storeTest(c *web.Ctx, m domain.Material, f *web.Form, t domain.Test) error {
	if f.OK() {
		err := h.svc.SaveTest(c.Actor(), t)
		if err == nil {
			return c.Redirect(fmt.Sprintf("/materials/%d", m.ID), "ok", "Test saved. Jobs that already exist keep their limits.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return h.renderTest(c, m, t.ID != 0, f, true)
}

func (h *handler) testEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	t, m, err := h.svc.Test(id)
	if err != nil {
		return err
	}
	return h.renderTest(c, m, true, web.NewForm(map[string]string{
		"position": web.IDString(t.Position), "name": t.Name, "method": t.Method, "kind": t.Kind, "scope": t.Scope, "unit": t.Unit, "min": shown(t.Min, t.HasMin), "max": shown(t.Max, t.HasMax),
		"expected": t.Expected, "amount": positive(t.Amount), "always": web.Checked(t.Always), "coa": web.Checked(t.COA), "coa_tol": positive(t.COATol),
		"critical": web.Checked(t.Critical), "counted": web.Checked(t.Counted),
	}), false)
}

func (h *handler) testSave(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	_, m, err := h.svc.Test(id)
	if err != nil {
		return err
	}
	f := c.Form()
	t := readTest(f)
	t.ID = id
	return h.storeTest(c, m, f, t)
}

func (h *handler) testDelete(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, err := h.svc.DeleteTest(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(fmt.Sprintf("/materials/%d", m), "ok", "Test removed.")
}

func (h *handler) supplierList(c *web.Ctx) error {
	list, err := h.svc.Suppliers()
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, list, 25)
	return c.Render("suppliers", "Suppliers", struct {
		Rows  []domain.Supplier
		Pager web.Pager
	}{items, pager})
}

func (h *handler) supplierForm(c *web.Ctx) error {
	id, err := optionalID(c)
	if err != nil {
		return err
	}
	d := editPage{F: web.NewForm(nil), Back: "/suppliers", Title: "Add a supplier"}
	if id != 0 {
		v, err := h.svc.Supplier(id)
		if err != nil {
			return err
		}
		d.Edit, d.Title = true, "Edit supplier"
		d.F = web.NewForm(map[string]string{"code": v.Code, "name": v.Name, "active": web.Checked(v.Active)})
	}
	return c.Render("supplier_form", d.Title, d)
}

func (h *handler) supplierSave(c *web.Ctx) error {
	id, err := optionalID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	v := domain.Supplier{Meta: store.Meta{ID: id}, Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 120, true), Active: f.Bool("active")}
	if f.OK() {
		err := h.svc.SaveSupplier(c.Actor(), v)
		if err == nil {
			return c.Redirect("/suppliers", "ok", "Supplier saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("supplier_form", "Supplier", editPage{F: f, Edit: id != 0, Back: "/suppliers", Title: "Supplier"})
}

// planSizes are the lot sizes shown as examples for every plan.
var planSizes = []int64{1, 5, 10, 25, 50, 100, 200, 500}

type planRow struct {
	Plan  domain.Plan
	Sizes []string
}

func (h *handler) planList(c *web.Ctx) error {
	plans, err := h.svc.Plans()
	if err != nil {
		return err
	}
	rows := make([]planRow, 0, len(plans))
	for _, p := range plans {
		r := planRow{Plan: p}
		for _, n := range planSizes {
			open, accept := p.Size(n)
			text := strconv.FormatInt(open, 10)
			if accept > 0 {
				text += fmt.Sprintf(" (%d)", accept)
			}
			r.Sizes = append(r.Sizes, text)
		}
		rows = append(rows, r)
	}
	return c.Render("plans", "Sampling plans", struct {
		Rows  []planRow
		Sizes []int64
	}{rows, planSizes})
}

var planKinds = []web.Option{
	{Value: domain.PlanAll, Label: "Every container"}, {Value: domain.PlanRoot, Label: "Square root of the number of containers"},
	{Value: domain.PlanFixed, Label: "A fixed number"}, {Value: domain.PlanPercent, Label: "A percentage"}, {Value: domain.PlanTable, Label: "A table of lot sizes"},
}

func (h *handler) planForm(c *web.Ctx) error {
	id, err := optionalID(c)
	if err != nil {
		return err
	}
	d := editPage{F: web.NewForm(map[string]string{"kind": domain.PlanRoot, "plus": "1", "factor": "1"}), Back: "/plans", Title: "Add a sampling plan", Options: planKinds}
	if id != 0 {
		p, err := h.svc.Plan(id)
		if err != nil {
			return err
		}
		d.Edit, d.Title = true, "Edit sampling plan"
		d.F = web.NewForm(map[string]string{"code": p.Code, "name": p.Name, "kind": p.Kind, "plus": web.FormatFloat(p.Plus), "factor": positive(p.Factor), "count": web.IDString(p.Count),
			"percent": positive(p.Percent), "table": p.Table, "active": web.Checked(p.Active)})
	}
	return c.Render("plan_form", d.Title, d)
}

func (h *handler) planSave(c *web.Ctx) error {
	id, err := optionalID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	p := domain.Plan{Meta: store.Meta{ID: id}, Code: f.Text("code", "Code", 20, true), Name: f.Text("name", "Name", 80, true), Kind: f.Choice("kind", "Rule", planKinds, true), Active: f.Bool("active")}
	// Only the fields of the chosen rule are kept.
	switch p.Kind {
	case domain.PlanRoot:
		p.Plus, p.Factor = f.Float("plus", "Fixed part", 0, 100, false), f.Float("factor", "Factor", 0, 100, true)
	case domain.PlanFixed:
		p.Count = f.Int("count", "Containers", 1, 5000, true)
	case domain.PlanPercent:
		p.Percent = f.Float("percent", "Percent", 0, 100, true)
	case domain.PlanTable:
		p.Table = f.Text("table", "Table", 4000, true)
	}
	if f.OK() {
		_, err := h.svc.SavePlan(c.Actor(), p)
		if err == nil {
			return c.Redirect("/plans", "ok", "Sampling plan saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("plan_form", "Sampling plan", editPage{F: f, Edit: id != 0, Back: "/plans", Title: "Sampling plan", Options: planKinds})
}

// chart is a line of lots with limit lines, drawn as SVG by the template.
type chart struct {
	W, H  int
	Lines []chartLine
	Dots  []chartDot
	Path  string
}

type chartLine struct {
	Y     float64
	Class string
	Text  string
}

type chartDot struct {
	X, Y  float64
	Class string
	Text  string
}

func newChart(t domain.Trend) chart {
	const left, right, top, bottom = 20.0, 120.0, 20.0, 20.0
	g := chart{W: 900, H: 300}
	low, high := math.Inf(1), math.Inf(-1)
	see := func(v float64) { low, high = min(low, v), max(high, v) }
	for _, p := range t.Points {
		if p.Own {
			see(p.Low)
			see(p.High)
		}
		if p.COASet {
			see(p.COA)
		}
	}
	if t.Spec.HasMin {
		see(t.Spec.Min)
	}
	if t.Spec.HasMax {
		see(t.Spec.Max)
	}
	if high <= low {
		low, high = low-1, high+1
	}
	y := func(v float64) float64 { return top + (high-v)/(high-low)*(float64(g.H)-top-bottom) }
	step := 0.0
	if n := len(t.Points); n > 1 {
		step = (float64(g.W) - left - right) / float64(n-1)
	}
	if t.Spec.HasMin {
		g.Lines = append(g.Lines, chartLine{y(t.Spec.Min), "limit", "min " + web.FormatFloat(t.Spec.Min)})
	}
	if t.Spec.HasMax {
		g.Lines = append(g.Lines, chartLine{y(t.Spec.Max), "limit", "max " + web.FormatFloat(t.Spec.Max)})
	}
	if t.N > 0 {
		g.Lines = append(g.Lines, chartLine{y(t.Mean), "middle", "mean " + web.FormatFloat(math.Round(t.Mean*1000)/1000)})
	}
	for i, p := range t.Points {
		x := left + step*float64(i)
		if p.COASet {
			g.Dots = append(g.Dots, chartDot{x, y(p.COA), "coa", p.Row.Lot.Number() + " certificate " + web.FormatFloat(p.COA)})
		}
		if p.Own {
			class := "own"
			if !t.Spec.Within(p.Low) || !t.Spec.Within(p.High) {
				class = "out"
			}
			g.Dots = append(g.Dots, chartDot{x, y(p.Mean), class, p.Row.Lot.Number() + " own mean " + web.FormatFloat(math.Round(p.Mean*1000)/1000)})
			g.Path += fmt.Sprintf("%.1f,%.1f ", x, y(p.Mean))
		}
	}
	return g
}

func (h *handler) trend(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	t, err := h.svc.Trend(id, c.Query("test"))
	if err != nil {
		return err
	}
	if len(t.Points) > 50 {
		t.Points = t.Points[len(t.Points)-50:]
	}
	return c.Render("trend", "Trend of "+t.Material.Label(), struct {
		domain.Trend
		Chart chart
	}{t, newChart(t)})
}

func (h *handler) resultCSV(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	list, err := h.svc.ResultRows(id)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, x := range list {
		r := x.Result
		value, ok := "", "fail"
		if x.Test.Number() {
			value = web.FormatFloat(r.Value)
		}
		if r.OK {
			ok = "pass"
		}
		if r.VoidBy != "" {
			ok = "void: " + r.VoidWhy
		}
		rows = append(rows, []string{x.Row.Lot.Number(), x.Row.Supplier.Code, x.Row.Lot.SupplierLot, x.Job.Number(), x.Test.Name, x.Test.Method, x.Test.Limits(), r.ContainerText(), value, x.Test.Unit, ok,
			x.Test.COAText(), r.Instrument, r.By, web.FormatDateTime(r.CreatedAt), r.Note})
	}
	return c.CSV("results.csv", []string{"Lot", "Supplier", "Supplier lot", "Sample", "Test", "Method", "Limits", "Tested on", "Value", "Unit", "Result", "Certificate", "Instrument", "By", "At", "Note"}, rows)
}
