package api

// Stop reasons reported on CrawlResult.StopReason.
const (
	CrawlStopPageBudget       = "page_budget"
	CrawlStopLookbackBoundary = "lookback_boundary"
	CrawlStopArchiveFloor     = "archive_floor"
)
