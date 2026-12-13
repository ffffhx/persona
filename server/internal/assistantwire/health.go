package assistantwire

// healthRoutes are the private Health archive's routes: the manager keeps the profile, events, checkup reports,
// metric trends, export/import, and the Health tab switch; the hub relays them like Routes. None are opened to
// extension tokens. GET /api/v1/health remains the hub's own liveness endpoint and is never registered here.
var healthRoutes = []string{
	"GET /api/v1/health/settings",
	"PUT /api/v1/health/settings",
	"GET /api/v1/health/profile",
	"PUT /api/v1/health/profile",
	"GET /api/v1/health/events",
	"POST /api/v1/health/events",
	"PUT /api/v1/health/events/{id}",
	"DELETE /api/v1/health/events/{id}",
	"GET /api/v1/health/reports",
	"POST /api/v1/health/reports",
	"PUT /api/v1/health/reports/{id}",
	"DELETE /api/v1/health/reports/{id}",
	"GET /api/v1/health/metrics/series",
	"GET /api/v1/health/export",
	"POST /api/v1/health/import",
}

func init() { Routes = append(Routes, healthRoutes...) }
