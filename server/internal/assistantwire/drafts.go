package assistantwire

// outgoingDraftRoutes are the standalone outgoing draft send and staged media routes;
// registered via init() to keep bus.go's frozen central list intact.
var outgoingDraftRoutes = []string{
	"POST /api/v1/assistant/feed/{id}/send",
	"GET /api/v1/assistant/feed/{id}/media/{index}",
	"POST /api/v1/assistant/draft-media",
}

func init() { Routes = append(Routes, outgoingDraftRoutes...) }
