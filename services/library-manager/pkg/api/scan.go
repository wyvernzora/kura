package api

// Skip code constants. Exported so renderers and MCP schemas can
// reference them by name.
const (
	SkipCodeSpecialNumberNotInferred = "special_number_not_inferred"
	SkipCodeEpisodeNumberNotInferred = "episode_number_not_inferred"
	SkipCodeSeasonMismatch           = "season_mismatch"
	SkipCodeIgnoredDirectory         = "ignored_directory"
	SkipCodeDuplicateSlot            = "duplicate_slot"
	SkipCodeMetadataSlotMissing      = "metadata_slot_missing"
)
