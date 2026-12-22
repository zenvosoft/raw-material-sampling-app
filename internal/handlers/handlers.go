// Package handlers connects HTTP routes to the sampling service.
package handlers

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/raw-material-sampling-app/internal/domain"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/auth"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/fault"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/web"
)

type handler struct{ svc *domain.Service }

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	h := &handler{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, h.board)
	app.Page("GET /find", auth.Viewer, h.find)
	app.Page("GET /workload", auth.Viewer, h.workload)

	app.Page("GET /lots", auth.Viewer, h.lotList)
	app.Page("GET /lots.csv", auth.Viewer, h.lotCSV)
	app.Page("GET /lots/new", auth.Operator, h.lotNew)
	app.Page("POST /lots/new", auth.Operator, h.lotAnnounce)
	app.Page("GET /lots/{id}", auth.Viewer, h.lotShow)
	app.Page("GET /lots/{id}/receive", auth.Operator, h.receiveForm)
	app.Page("POST /lots/{id}/receive", auth.Operator, h.receive)
	app.Page("GET /lots/{id}/edit", auth.Operator, h.lotEdit)
	app.Page("POST /lots/{id}/edit", auth.Operator, h.lotSave)
	app.Page("GET /lots/{id}/label", auth.Viewer, h.lotLabel)
	app.Page("POST /lots/{id}/cancel", auth.Operator, h.lotCancel)
	app.Page("POST /lots/{id}/again", auth.Supervisor, h.sampleAgain)

	app.Page("GET /jobs", auth.Viewer, h.jobList)
	app.Page("GET /jobs/{id}", auth.Viewer, h.jobShow)
	app.Page("POST /jobs/{id}/assign", auth.Operator, h.assign)
	app.Page("POST /jobs/{id}/full", auth.Supervisor, h.testInFull)
	app.Page("GET /jobs/{id}/sample", auth.Operator, h.sampleForm)
	app.Page("POST /jobs/{id}/sample", auth.Operator, h.sample)
	app.Page("POST /draws/{id}/replace", auth.Operator, h.replaceDraw)
	app.Page("GET /jobs/{id}/labels", auth.Viewer, h.labels)
	app.Page("GET /jobs/{id}/certificate", auth.Operator, h.coaForm)
	app.Page("POST /jobs/{id}/certificate", auth.Operator, h.coaSave)
	app.Page("GET /jobs/{id}/results", auth.Operator, h.resultForm)
	app.Page("POST /jobs/{id}/results", auth.Operator, h.resultSave)
	app.Page("POST /results/{id}/void", auth.Supervisor, h.resultVoid)
	app.Page("POST /jobs/{id}/decide", auth.Supervisor, h.decide)

	app.Page("GET /retains", auth.Viewer, h.retainList)
	app.Page("POST /retains/{id}/remove", auth.Operator, h.retainRemove)

	app.Page("GET /materials", auth.Viewer, h.materialList)
	app.Page("GET /materials/new", auth.Supervisor, h.materialForm)
	app.Page("POST /materials/new", auth.Supervisor, h.materialSave)
	app.Page("GET /materials/import", auth.Supervisor, h.importForm)
	app.Page("POST /materials/import", auth.Supervisor, h.importSave)
	app.Page("GET /materials/{id}", auth.Viewer, h.materialShow)
	app.Page("GET /materials/{id}/edit", auth.Supervisor, h.materialForm)
	app.Page("POST /materials/{id}/edit", auth.Supervisor, h.materialSave)
	app.Page("GET /materials/{id}/trend", auth.Viewer, h.trend)
	app.Page("GET /materials/{id}/results.csv", auth.Viewer, h.resultCSV)
	app.Page("POST /materials/{id}/source", auth.Supervisor, h.sourceSave)
	app.Page("GET /materials/{id}/test", auth.Supervisor, h.testNew)
	app.Page("POST /materials/{id}/test", auth.Supervisor, h.testAdd)
	app.Page("GET /tests/{id}/edit", auth.Supervisor, h.testEdit)
	app.Page("POST /tests/{id}/edit", auth.Supervisor, h.testSave)
	app.Page("POST /tests/{id}/delete", auth.Supervisor, h.testDelete)

	app.Page("GET /suppliers", auth.Viewer, h.supplierList)
	app.Page("GET /suppliers/new", auth.Supervisor, h.supplierForm)
	app.Page("POST /suppliers/new", auth.Supervisor, h.supplierSave)
	app.Page("GET /suppliers/{id}/edit", auth.Supervisor, h.supplierForm)
	app.Page("POST /suppliers/{id}/edit", auth.Supervisor, h.supplierSave)

	app.Page("GET /plans", auth.Viewer, h.planList)
	app.Page("GET /plans/new", auth.Supervisor, h.planForm)
	app.Page("POST /plans/new", auth.Supervisor, h.planSave)
	app.Page("GET /plans/{id}/edit", auth.Supervisor, h.planForm)
	app.Page("POST /plans/{id}/edit", auth.Supervisor, h.planSave)

	app.Page("GET /reports", auth.Viewer, h.reports)
	app.Page("GET /settings", auth.Supervisor, h.settingsForm)
	app.Page("POST /settings", auth.Supervisor, h.settingsSave)

	h.registerAPI(app)
}

// formFault turns the errors of a small form into one message.
func formFault(f *web.Form) error {
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

// optional reads a number that may be left empty and reports whether it was
// given, so that a limit of zero differs from no limit.
func optional(f *web.Form, name, label string) (float64, bool) {
	return f.Float(name, label, -1e9, 1e9, false), f.Get(name) != ""
}

func shown(v float64, set bool) string {
	if !set {
		return ""
	}
	return web.FormatFloat(v)
}

func positive(v float64) string { return shown(v, v != 0) }

func jobPath(id int64) string { return fmt.Sprintf("/jobs/%d", id) }
func lotPath(id int64) string { return fmt.Sprintf("/lots/%d", id) }

func (h *handler) board(c *web.Ctx) error {
	b, err := h.svc.Board()
	if err != nil {
		return err
	}
	return c.Render("board", "Today", b)
}

// find opens the lot or job whose number was scanned or typed.
func (h *handler) find(c *web.Ctx) error {
	q := strings.ToUpper(c.Query("q"))
	if strings.HasPrefix(q, "SP-") {
		// The labels add the container or R for the retained sample: SP-000012-7.
		number, _, _ := strings.Cut(q[3:], "-")
		if j, err := h.svc.JobByNumber("SP-" + number); err == nil {
			return c.Redirect(jobPath(j.ID), "", "")
		}
	}
	if r, err := h.svc.LotByNumber(q); err == nil {
		return c.Redirect(lotPath(r.Lot.ID), "", "")
	}
	rows, err := h.svc.Lots(q, "")
	if err != nil {
		return err
	}
	if q != "" && len(rows) == 1 {
		return c.Redirect(lotPath(rows[0].Lot.ID), "", "")
	}
	return h.showLots(c, q, "", rows)
}

func (h *handler) workload(c *web.Ctx) error {
	days, set, err := h.svc.Workload(10)
	if err != nil {
		return err
	}
	return c.Render("workload", "Workload", struct {
		Days []domain.DayLoad
		Set  domain.Settings
	}{days, set})
}

func (h *handler) retainList(c *web.Ctx) error {
	q, state := c.Query("q"), c.Query("state")
	rows, err := h.svc.Retains(q, state)
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 25)
	return c.Render("retains", "Retained samples", struct {
		Q, State string
		Rows     []domain.JobRow
		Pager    web.Pager
		Now      time.Time
	}{q, state, items, pager, time.Now()})
}

func (h *handler) retainRemove(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	note := f.Text("note", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.DisposeRetain(c.Actor(), id, note, c.User.Can(auth.Supervisor)); err != nil {
		return err
	}
	return c.Redirect("/retains", "ok", "Retained sample removed from storage.")
}

type reportData struct {
	F        *web.Form
	R        domain.Report
	Failures []web.Point
}

// reports covers the last 90 days unless dates are given. The end date is
// included.
func (h *handler) reports(c *web.Ctx) error {
	today := time.Now()
	f := web.NewForm(map[string]string{"from": c.Query("from"), "to": c.Query("to")})
	if f.Get("from") == "" {
		f.Values.Set("from", web.FormatDate(today.AddDate(0, 0, -89)))
	}
	if f.Get("to") == "" {
		f.Values.Set("to", web.FormatDate(today))
	}
	from, to := f.Date("from", "From", true), f.Date("to", "To", true)
	if f.OK() && to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
	}
	d := reportData{F: f}
	if !f.OK() {
		return c.RenderInvalid("reports", "Reports", d)
	}
	var err error
	if d.R, err = h.svc.Report(from, to.AddDate(0, 0, 1)); err != nil {
		return err
	}
	if c.Query("format") == "csv" {
		rows := make([][]string, 0, len(d.R.Suppliers))
		for _, s := range d.R.Suppliers {
			rows = append(rows, []string{s.Supplier.Code, s.Supplier.Name, strconv.Itoa(s.Lots), strconv.Itoa(s.Released), strconv.Itoa(s.Conditional),
				strconv.Itoa(s.Rejected), strconv.FormatFloat(s.Accepted(), 'f', 1, 64), strconv.Itoa(s.Unconfirmed), strconv.Itoa(s.Damaged)})
		}
		return c.CSV("supplier-record.csv", []string{"Supplier", "Name", "Lots", "Released", "With condition", "Rejected", "Accepted %", "Certificate not confirmed", "Lots with damage"}, rows)
	}
	for _, x := range d.R.Failures {
		d.Failures = append(d.Failures, web.Point{Label: x.Label, Value: float64(x.N)})
	}
	return c.Render("reports", "Reports", d)
}

func (h *handler) settingsForm(c *web.Ctx) error {
	v, err := h.svc.Settings()
	if err != nil {
		return err
	}
	return c.Render("settings", "Settings", web.NewForm(map[string]string{
		"site": v.Site, "due_hours": web.IDString(v.DueHours), "setup_minutes": web.FormatFloat(v.SetupMinutes), "each_minutes": web.FormatFloat(v.EachMinutes),
		"day_minutes": web.FormatFloat(v.DayMinutes), "retain_months": strconv.FormatInt(v.RetainMonths, 10), "warn_days": strconv.FormatInt(v.WarnDays, 10),
	}))
}

func (h *handler) settingsSave(c *web.Ctx) error {
	f := c.Form()
	v := domain.Settings{
		Site:         f.Text("site", "Site", 80, false),
		DueHours:     f.Int("due_hours", "Hours until sampling is due", 1, 720, true),
		SetupMinutes: f.Float("setup_minutes", "Minutes per lot", 0, 600, true),
		EachMinutes:  f.Float("each_minutes", "Minutes per container", 0, 240, true),
		DayMinutes:   f.Float("day_minutes", "Minutes per day", 1, 100000, true),
		RetainMonths: f.Int("retain_months", "Months to keep retained samples", 0, 600, true),
		WarnDays:     f.Int("warn_days", "Days of warning", 0, 365, true),
	}
	if f.OK() {
		err := h.svc.SaveSettings(c.Actor(), v)
		if err == nil {
			return c.Redirect("/settings", "ok", "Settings saved. They apply to lots received from now on.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("settings", "Settings", f)
}
