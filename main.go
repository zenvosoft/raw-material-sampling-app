// Command raw-material-sampling-app plans which containers of a delivery are
// sampled, records the tests and keeps the lot blocked until it is decided.
package main

import (
	"log"

	"zenvosoft.com/raw-material-sampling-app/internal/domain"
	"zenvosoft.com/raw-material-sampling-app/internal/handlers"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/auth"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/web"
	"zenvosoft.com/raw-material-sampling-app/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:    "Raw Material Sampling App",
		Tagline: "Plan and record incoming material tests",
		Accent:  "#7c2d6b",
		Port:    8055,
		RoleNames: map[string]string{
			auth.Viewer:     "Viewer",
			auth.Operator:   "Sampler",
			auth.Supervisor: "Quality manager",
		},
		Nav: []web.NavItem{
			{Label: "Today", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Lots", Path: "/lots", Role: auth.Viewer},
			{Label: "Sampling jobs", Path: "/jobs", Role: auth.Viewer},
			{Label: "Workload", Path: "/workload", Role: auth.Viewer},
			{Label: "Retained samples", Path: "/retains", Role: auth.Viewer},
			{Label: "Materials", Path: "/materials", Role: auth.Viewer},
			{Label: "Suppliers", Path: "/suppliers", Role: auth.Viewer},
			{Label: "Sampling plans", Path: "/plans", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Settings", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
