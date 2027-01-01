/**
 * The wire types the web uses. They are generated from the OpenAPI contracts;
 * to change one, edit the contract and run `make gen-types`.
 */

export type {
  AddRequest,
  AddResult,
  ArtworkShow,
  Candidate,
  CompanionShow,
  EpisodeShow,
  EpisodeStatus,
  Evidence,
  JobError,
  JobStatus,
  LibraryResponse,
  ListResult,
  ListRow,
  ListStatus,
  MediaShow,
  PosterShow,
  Resolution,
  ResolveRequest,
  ScanResult,
  ScanSkip,
  SeasonShow,
  SeasonSummary,
  SeriesTags,
  Show,
  StagedExtra as ExtraItemShow,
  StagedTrash as TrashItemShow,
  TagUpdate,
  TrashCompanion,
  TrashEmpty,
  TrashEntry,
  TrashList,
  TrashSeriesEntry,
} from './gen/library/types.gen';
export type {
  // The library's envelope has the same properties and a category.
  Error as ApiErrorEnvelope,
  MatchEvent,
  MatchStatus,
  QueueStats,
  RawItem,
  ReleaseDetail,
  ReleaseItem,
  ReleaseList,
  SetStatusRequest,
  SubmitResponse as SetStatusResult,
} from './gen/releases/types.gen';

/**
 * Stable kind values the UI dispatches on. Add entries as the error
 * UX needs them.
 */
export const ApiErrorKinds = {
  Internal: 'internal',
  Validation: 'validation',
  Busy: 'busy',
} as const;

/**
 * `GET /api/v1/health` — returned for liveness probes. The boot probe
 * deliberately hits `/api/library/v1` instead, so that a proxy
 * interstitial is distinguishable from a real response.
 *
 * Hand-written: the route is not in the contract.
 */
export interface HealthResponse {
  ok: boolean;
  version: string;
  libraryRoot: string;
  uptimeMs: number;
  startedAt: string;
}
