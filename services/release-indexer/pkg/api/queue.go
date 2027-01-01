package api

// QueueStats is the GET /api/releases/v1/queue/stats response.
//
// Exhausted is the operator intervention signal: those releases will not be
// re-offered without a deliberate reset.
type QueueStats struct {
	Available  int `json:"available"`
	Leased     int `json:"leased"`
	Unmatched  int `json:"unmatched"`
	Matched    int `json:"matched"`
	Suppressed int `json:"suppressed"`
	Exhausted  int `json:"exhausted"`
	Dead       int `json:"dead"`
}
