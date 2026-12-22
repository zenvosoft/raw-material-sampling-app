package handlers

import (
	"fmt"
	"html/template"
	"strings"
	"time"

	"zenvosoft.com/raw-material-sampling-app/internal/domain"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/fault"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/web"
)

func (h *handler) jobList(c *web.Ctx) error {
	q, state := c.Query("q"), c.Query("state")
	rows, err := h.svc.Jobs(q, state, c.Actor())
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 25)
	return c.Render("jobs", "Sampling jobs", struct {
		Q, State string
		States   []web.Option
		Rows     []domain.JobRow
		Pager    web.Pager
	}{q, state, []web.Option{
		{Value: domain.JobOpen, Label: "To be sampled"}, {Value: "mine", Label: "To be sampled by me"},
		{Value: domain.JobTesting, Label: "Testing"}, {Value: "ready", Label: "Waiting for a decision"}, {Value: domain.JobDone, Label: "Decided"},
	}, items, pager})
}

type jobPage struct {
	domain.JobView
	F       *web.Form
	Barred  bool
	Outcome []web.Option
}

func (h *handler) job(c *web.Ctx, f *web.Form) (jobPage, error) {
	id, err := c.PathID()
	if err != nil {
		return jobPage{}, err
	}
	v, err := h.svc.JobDetail(id)
	d := jobPage{JobView: v, F: f, Barred: v.Barred(c.Actor())}
	if v.Verdict.CanRelease {
		d.Outcome = append(d.Outcome, web.Option{Value: domain.LotReleased, Label: "Release"})
	}
	if v.Verdict.CanCondition {
		d.Outcome = append(d.Outcome, web.Option{Value: domain.LotConditional, Label: "Release with a condition"})
	}
	d.Outcome = append(d.Outcome, web.Option{Value: domain.LotRejected, Label: "Reject"})
	return d, err
}

func (h *handler) jobShow(c *web.Ctx) error {
	d, err := h.job(c, nil)
	if err != nil {
		return err
	}
	first := ""
	if d.Verdict.CanRelease {
		first = domain.LotReleased
	}
	d.F = web.NewForm(map[string]string{"assigned": d.Job.Assigned, "due": web.FormatDateTime(d.Job.Due), "outcome": first})
	return c.Render("job", d.Job.Number(), d)
}

// act runs an action that comes from a small form on the job page.
func (h *handler) act(c *web.Ctx, message string, do func(id int64, f *web.Form) error) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := do(id, c.Form()); err != nil {
		return err
	}
	return c.Redirect(jobPath(id), "ok", message)
}

func (h *handler) assign(c *web.Ctx) error {
	return h.act(c, "Assignment saved.", func(id int64, f *web.Form) error {
		who, due := f.Text("assigned", "Sampler", 60, false), f.DateTime("due", "Due", true)
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.AssignJob(c.Actor(), id, who, due)
	})
}

func (h *handler) testInFull(c *web.Ctx) error {
	return h.act(c, "All tests are now done on this lot. Mind the new amount per container.", func(id int64, f *web.Form) error {
		why := f.Text("why", "Reason", 200, true)
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.TestInFull(c.Actor(), id, why)
	})
}

func (h *handler) decide(c *web.Ctx) error {
	return h.act(c, "Decision saved. Print the new label for the containers.", func(id int64, f *web.Form) error {
		outcome := f.Choice("outcome", "Decision", []web.Option{{Value: domain.LotReleased}, {Value: domain.LotConditional}, {Value: domain.LotRejected}}, true)
		note, ref := f.Text("note", "Note", 500, false), f.Text("reference", "Deviation number", 60, false)
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.Decide(c.Actor(), id, outcome, note, ref)
	})
}

// drawRow is one container on the sampling form.
type drawRow struct {
	Draw    domain.Draw
	Amount  string
	SealBad bool
	Note    string
	Error   string
}

type samplePage struct {
	jobPage
	Rows []drawRow
}

func (h *handler) samplePage(c *web.Ctx, f *web.Form) (samplePage, error) {
	j, err := h.job(c, f)
	d := samplePage{jobPage: j}
	for _, x := range j.Todo() {
		id := web.IDString(x.ID)
		d.Rows = append(d.Rows, drawRow{Draw: x, Amount: f.Get("amount_" + id), SealBad: f.Bool("seal_" + id), Note: f.Get("note_" + id)})
	}
	return d, err
}

func (h *handler) sampleForm(c *web.Ctx) error {
	d, err := h.samplePage(c, web.NewForm(nil))
	if err != nil {
		return err
	}
	if d.Job.Status != domain.JobOpen {
		return c.Redirect(jobPath(d.Job.ID), "", "")
	}
	d.F.Values.Set("booth", d.Job.Booth)
	d.F.Values.Set("retain_place", d.Job.RetainPlace)
	return c.Render("job_sample", "Sample "+d.Job.Number(), d)
}

func (h *handler) sample(c *web.Ctx) error {
	d, err := h.samplePage(c, c.Form())
	if err != nil {
		return err
	}
	f := d.F
	booth := f.Text("booth", "Booth", 60, true)
	place := f.Text("retain_place", "Storage of the retained sample", 60, false)
	if !f.Bool("clean") {
		f.Fail("clean", "Confirm that the booth and the tools are clean.")
	}
	var list []domain.Taken
	for _, r := range d.Rows {
		if r.Amount == "" {
			continue // not sampled yet
		}
		id := web.IDString(r.Draw.ID)
		label := fmt.Sprintf("Container %d", r.Draw.Container)
		list = append(list, domain.Taken{DrawID: r.Draw.ID, Amount: f.Float("amount_"+id, label, 0.001, 1e6, true), SealBad: r.SealBad, Note: f.Text("note_"+id, label+" note", 200, false)})
	}
	if f.OK() {
		left, err := h.svc.Sample(c.Actor(), d.Job.ID, booth, place, list)
		if err == nil {
			if left > 0 {
				return c.Redirect(jobPath(d.Job.ID)+"/sample", "ok", fmt.Sprintf("Saved. %d containers are left.", left))
			}
			return c.Redirect(jobPath(d.Job.ID), "ok", "All chosen containers are sampled. The composite can be mixed and tested.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	for i := range d.Rows {
		id := web.IDString(d.Rows[i].Draw.ID)
		d.Rows[i].Error = f.Errors["amount_"+id] + f.Errors["note_"+id]
	}
	return c.RenderInvalid("job_sample", "Sample "+d.Job.Number(), d)
}

func (h *handler) replaceDraw(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	why := f.Text("why", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	job, err := h.svc.ReplaceDraw(c.Actor(), id, why)
	if err != nil {
		return err
	}
	return c.Redirect(jobPath(job)+"/sample", "ok", "Another container was drawn.")
}

// labels prints one label per sampled container, one for the composite and
// one for the retained sample.
func (h *handler) labels(c *web.Ctx) error {
	d, err := h.job(c, nil)
	if err != nil {
		return err
	}
	each, composite := false, false
	for _, l := range d.Verdict.Lines {
		if l.Test.Own {
			each, composite = each || l.Test.Each(), composite || !l.Test.Each()
		}
	}
	p := labelPage{Back: jobPath(d.Job.ID)}
	common := []string{d.Material.Label(), d.Lot.Number() + ", supplier lot " + d.Lot.SupplierLot}
	add := func(title, code string, lines ...string) error {
		bars, err := code39(code)
		if err != nil {
			return err
		}
		p.Labels = append(p.Labels, labelData{Title: title, Code: code, Bars: bars, Lines: append(append([]string{}, common...), lines...)})
		return nil
	}
	if each {
		for _, x := range d.Draws {
			if x.State == domain.DrawReplaced {
				continue
			}
			line := "Date: ____________  Sampler: ____________"
			if x.State == domain.DrawTaken {
				line = fmt.Sprintf("%s g, %s, %s", web.FormatFloat(x.Amount), x.By, x.At.Local().Format("2006-01-02 15:04"))
			}
			if err := add(fmt.Sprintf("Container %d", x.Container), fmt.Sprintf("%s-%d", d.Job.Number(), x.Container), line); err != nil {
				return err
			}
		}
	}
	if composite {
		if err := add("Composite", d.Job.Number(), fmt.Sprintf("Mixed from %d containers", d.Job.Open)); err != nil {
			return err
		}
	}
	if d.Job.RetainAmount > 0 {
		until := "Keep until: ____________"
		if !d.Job.RetainUntil.IsZero() {
			until = "Keep until " + web.FormatDate(d.Job.RetainUntil)
		}
		if err := add("Retained sample", d.Job.Number()+"-R", web.FormatFloat(d.Job.RetainAmount)+" g", until, d.Job.RetainPlace); err != nil {
			return err
		}
	}
	return c.Render("labels", "Labels "+d.Job.Number(), p)
}

type coaRow struct {
	Test  domain.JobTest
	Value string
	Error string
}

type coaPage struct {
	jobPage
	Rows []coaRow
}

func (h *handler) coaPage(c *web.Ctx, f *web.Form) (coaPage, error) {
	j, err := h.job(c, f)
	d := coaPage{jobPage: j}
	for _, l := range j.Verdict.Lines {
		if !l.Test.COA {
			continue
		}
		key := "coa_" + web.IDString(l.Test.ID)
		value := f.Get(key)
		if _, sent := f.Values[key]; !sent && l.Test.COASet {
			switch {
			case l.Test.Number():
				value = web.FormatFloat(l.Test.COAValue)
			case l.Test.COAPass:
				value = "pass"
			default:
				value = "fail"
			}
		}
		d.Rows = append(d.Rows, coaRow{Test: l.Test, Value: value})
	}
	return d, err
}

func (h *handler) coaForm(c *web.Ctx) error {
	d, err := h.coaPage(c, web.NewForm(nil))
	if err != nil {
		return err
	}
	d.F.Values.Set("reference", d.Lot.COARef)
	return c.Render("job_coa", "Certificate for "+d.Job.Number(), d)
}

var passFail = []web.Option{{Value: "pass", Label: "Pass"}, {Value: "fail", Label: "Fail"}}

func (h *handler) coaSave(c *web.Ctx) error {
	d, err := h.coaPage(c, c.Form())
	if err != nil {
		return err
	}
	f := d.F
	ref := f.Text("reference", "Certificate number", 80, true)
	var list []domain.COAEntry
	for _, r := range d.Rows {
		if r.Value == "" {
			continue
		}
		e, key := domain.COAEntry{TestID: r.Test.ID}, "coa_"+web.IDString(r.Test.ID)
		if r.Test.Number() {
			e.Value = f.Float(key, r.Test.Name, -1e9, 1e9, true)
		} else {
			e.Pass = f.Choice(key, r.Test.Name, passFail, true) == "pass"
		}
		list = append(list, e)
	}
	if f.OK() {
		err := h.svc.SaveCOA(c.Actor(), d.Job.ID, ref, list)
		if err == nil {
			return c.Redirect(jobPath(d.Job.ID), "ok", "Certificate saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	for i := range d.Rows {
		d.Rows[i].Error = f.Errors["coa_"+web.IDString(d.Rows[i].Test.ID)]
	}
	return c.RenderInvalid("job_coa", "Certificate for "+d.Job.Number(), d)
}

// cell is one field of the result form.
type cell struct {
	Name      string
	Label     string
	Container int64
	Value     string
	Error     string
}

type resultRow struct {
	Test  domain.JobTest
	Cells []cell
}

type resultPage struct {
	jobPage
	Rows []resultRow
}

// resultPage lists the fields that can be filled now: containers that are
// sampled, and the composite once all of them are.
func (h *handler) resultPage(c *web.Ctx, f *web.Form) (resultPage, error) {
	j, err := h.job(c, f)
	d := resultPage{jobPage: j}
	taken := map[int64]bool{0: j.Job.Status == domain.JobTesting}
	for _, x := range j.Draws {
		if x.State == domain.DrawTaken {
			taken[x.Container] = true
		}
	}
	for _, l := range j.Verdict.Lines {
		row := resultRow{Test: l.Test}
		for _, n := range l.Missing {
			if !taken[n] {
				continue
			}
			label := "Composite"
			if n > 0 {
				label = fmt.Sprintf("Container %d", n)
			}
			name := domain.ReadingField(l.Test.ID, n)
			row.Cells = append(row.Cells, cell{Name: name, Label: label, Container: n, Value: f.Get(name)})
		}
		if len(row.Cells) > 0 {
			d.Rows = append(d.Rows, row)
		}
	}
	return d, err
}

func (h *handler) resultForm(c *web.Ctx) error {
	d, err := h.resultPage(c, web.NewForm(nil))
	if err != nil {
		return err
	}
	return c.Render("job_results", "Results for "+d.Job.Number(), d)
}

func (h *handler) resultSave(c *web.Ctx) error {
	d, err := h.resultPage(c, c.Form())
	if err != nil {
		return err
	}
	f := d.F
	instrument, note := f.Text("instrument", "Instrument or logbook", 80, false), f.Text("note", "Note", 200, false)
	var list []domain.Reading
	for _, r := range d.Rows {
		for _, x := range r.Cells {
			if x.Value == "" {
				continue
			}
			in := domain.Reading{TestID: r.Test.ID, Container: x.Container}
			if r.Test.Number() {
				in.Value = f.Float(x.Name, r.Test.Name+", "+strings.ToLower(x.Label), -1e9, 1e9, true)
			} else {
				in.Pass = f.Choice(x.Name, r.Test.Name, passFail, true) == "pass"
			}
			list = append(list, in)
		}
	}
	if f.OK() {
		bad, err := h.svc.Record(c.Actor(), d.Job.ID, instrument, note, list)
		if err == nil {
			if bad > 0 {
				return c.Redirect(jobPath(d.Job.ID), "ok", fmt.Sprintf("%d results saved, %d outside the limits.", len(list), bad))
			}
			return c.Redirect(jobPath(d.Job.ID), "ok", fmt.Sprintf("%d results saved, all inside the limits.", len(list)))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	for i := range d.Rows {
		for k := range d.Rows[i].Cells {
			d.Rows[i].Cells[k].Error = f.Errors[d.Rows[i].Cells[k].Name]
		}
	}
	return c.RenderInvalid("job_results", "Results for "+d.Job.Number(), d)
}

func (h *handler) resultVoid(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	why := f.Text("why", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	job, err := h.svc.VoidResult(c.Actor(), id, why)
	if err != nil {
		return err
	}
	return c.Redirect(jobPath(job), "ok", "Result voided. Enter the correct one.")
}

// code39Bars lists nine elements per character, bar and space in turn; 1 is
// a wide element. Only the characters of lot and sample numbers are needed.
var code39Bars = map[rune]string{
	'0': "000110100", '1': "100100001", '2': "001100001", '3': "101100000", '4': "000110001",
	'5': "100110000", '6': "001110000", '7': "000100101", '8': "100100100", '9': "001100100",
	'M': "101000010", 'P': "001010010", 'R': "100000110", 'S': "001000110", '-': "010000101", '*': "010010100",
}

// code39 draws a number as a Code 39 barcode. Wide elements are three times
// as wide as narrow ones, with a quiet zone of ten on both sides.
func code39(text string) (template.HTML, error) {
	const narrow, wide, quiet, height = 1, 3, 10, 40
	var bars strings.Builder
	x := quiet
	for _, r := range "*" + text + "*" {
		pattern, ok := code39Bars[r]
		if !ok {
			return "", fault.Invalid("", "The character %q cannot be printed as a barcode.", r)
		}
		for i, e := range pattern {
			w := narrow
			if e == '1' {
				w = wide
			}
			if i%2 == 0 {
				fmt.Fprintf(&bars, `<rect x="%d" y="0" width="%d" height="%d"/>`, x, w, height)
			}
			x += w
		}
		x += narrow // gap between characters
	}
	x += quiet - narrow
	return template.HTML(fmt.Sprintf(`<svg viewBox="0 0 %d %d" preserveAspectRatio="none" shape-rendering="crispEdges" role="img" aria-label="Barcode %s">%s</svg>`,
		x, height, template.HTMLEscapeString(text), bars.String())), nil
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
