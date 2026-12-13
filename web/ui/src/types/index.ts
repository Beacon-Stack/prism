// System

export interface SystemStatus {
  app_name: string;
  version: string;
  build_time: string;
  go_version: string;
  db_type: string;
  db_path: string;
  uptime_seconds: number;
  start_time: string;
  tmdb_enabled: boolean;
}

type HealthStatus = "healthy" | "degraded" | "unhealthy";

interface HealthItem {
  name: string;
  status: HealthStatus;
  message: string;
}

export interface HealthReport {
  status: HealthStatus;
  checks: HealthItem[];
}

export interface Task {
  name: string;
  interval: string;
}

export interface PluginList {
  indexers: string[];
  downloaders: string[];
  notifications: string[];
  import_lists: string[];
}

// Movies

export interface Movie {
  id: string;
  tmdb_id: number;
  imdb_id?: string;
  title: string;
  original_title: string;
  year: number;
  overview: string;
  runtime_minutes: number;
  genres: string[];
  poster_url?: string;
  fanart_url?: string;
  status: string;
  availability?: string;        // where it stands: available, downloaded, downloading, wanted…
  download_progress?: number;   // 0..1 while downloading
  monitored: boolean;
  library_id: string;
  quality_profile_id: string;
  minimum_availability: string;
  preferred_edition?: string;
  release_date?: string;
  path?: string;
  added_at: string;
  updated_at: string;
  metadata_refreshed_at?: string;
  /**
   * Set while the movie is held: its last file was removed through a
   * removal request, and nothing automatic fetches it again until a
   * person asks.
   */
  held_since?: string;
  watch_status?: {
    watched: boolean;
    play_count: number;
    last_watched_at?: string;
  };
}

export interface MovieListResponse {
  movies: Movie[];
  total: number;
  page: number;
  per_page: number;
}

export interface TMDBResult {
  tmdb_id: number;
  title: string;
  original_title: string;
  overview: string;
  release_date: string;
  year: number;
  poster_path?: string;
  backdrop_path?: string;
  popularity: number;
}

interface ScoreDimension {
  name: string;
  score: number;
  max: number;
  matched: boolean;
  got: string;
  want: string;
}

export interface ScoreBreakdown {
  total: number;
  dimensions: ScoreDimension[];
  custom_format_score?: number;
  matched_formats?: string[];
  edition_bonus?: number;
}

export interface QualityConflict {
  dimension: string;
  severity: "warning" | "caution";
  current: string;
  candidate: string;
  summary: string;
}

// How one indexer did in a release search.
interface IndexerSearchOutcome {
  indexer_id: string;
  indexer_name: string;
  results: number;
  error?: string;
  // Its scrape is still running server-side (Cloudflare solving) and will
  // be cached; searching again shortly returns its results. Shown as
  // "still searching", never as a failure.
  pending?: boolean;
  // No answer yet: only while a search is still streaming.
  searching?: boolean;
}

export interface ReleaseSearchResponse {
  releases: Release[];
  indexers?: IndexerSearchOutcome[];
  // False on the partial results sent while indexers are still answering.
  done?: boolean;
  // True once every indexer has answered, while the best-ranked releases'
  // seed counts are being checked with trackers.
  checking_seeds?: boolean;
}

export interface Release {
  guid: string;
  title: string;
  indexer: string;
  // UUID of the indexer config that returned the release. Forwarded to
  // the grab endpoint so grab_history rows are attributed and Top
  // Indexers stats populate. Optional on the wire to stay loose, but
  // the backend always sets it on real search responses.
  indexer_id?: string;
  protocol: string;
  download_url: string;
  info_url?: string;
  size: number;
  seeds?: number;
  peers?: number;
  // True when seeds and peers are what trackers reported just now; the
  // indexer's own figure is then in advertised_seeds.
  seeds_verified?: boolean;
  // True when seeds is the indexer's figure scaled down by its record of
  // inflating seed counts; advertised_seeds holds what it listed.
  seeds_estimated?: boolean;
  advertised_seeds?: number;
  info_hash?: string;
  age_days?: number;
  quality: Quality;
  quality_score: number;
  score_breakdown?: ScoreBreakdown;
  edition?: string;
  release_group?: string;
  conflicts?: QualityConflict[];
  // Other indexers that reported this same torrent (matched by info_hash)
  // and whose seed/peer counts were folded into the median shown above.
  // Empty/undefined when only one indexer covered this release.
  other_sources?: string[];
  // Reasons this release was flagged by safety filters (min seeders,
  // blocklist, etc.). Auto-grab skips flagged rows; the manual-search
  // dialog renders them grayed-out with an override-and-grab button.
  filter_reasons?: string[];
  // already_grabbed_at, when set, means the user has previously grabbed
  // this exact release (by GUID match in grab_history). The UI badges
  // the row and asks for confirmation before re-grabbing.
  already_grabbed_at?: string;
  already_grabbed_id?: string;
  already_grabbed_status?: string;
}

export interface GrabHistory {
  id: string;
  movie_id: string;
  indexer_id?: string;
  release_guid: string;
  release_title: string;
  release_source?: string;
  release_resolution?: string;
  protocol: string;
  size: number;
  download_client_id?: string;
  client_item_id?: string;
  download_status: string;
  grabbed_at: string;
  score_breakdown?: ScoreBreakdown;
}

// Auto-search

interface AutoSearchGrab {
  id: string;
  movie_id: string;
  release_title: string;
  protocol: string;
  size: number;
  grabbed_at: string;
  score_breakdown?: ScoreBreakdown;
}

export interface AutoSearchResult {
  movie_id: string;
  result: "grabbed" | "no_match" | "skipped";
  reason?: string;
  grab?: AutoSearchGrab;
}

export interface BulkSearchAccepted {
  message: string;
  total: number;
}

export interface RenamePreviewItem {
  file_id: string;
  old_path: string;
  new_path: string;
}

export interface RenameMovieResult {
  dry_run: boolean;
  renamed: RenamePreviewItem[];
}

// Queue

export interface QueueItem {
  id: string;
  movie_id: string;
  release_title: string;
  protocol: string;
  size: number;
  downloaded_bytes: number;
  status: string;
  download_client_id?: string;
  client_item_id?: string;
  grabbed_at: string;
  // Set once the download has been measured, for download clients that
  // report speed and swarm (Haul).
  health?: QueueHealth;
}

export interface QueueHealth {
  // True when the download would take many hours at its current speed.
  slow: boolean;
  reason?: string;
  download_rate: number; // bytes per second
  eta_seconds?: number; // absent when it isn't moving
  // False when no tracker answered, so tracker_seeders means nothing.
  tracker_known: boolean;
  tracker_seeders: number;
  connected_seeds: number;
  checked_at: string;
}

// Libraries

export interface Library {
  id: string;
  name: string;
  root_path: string;
  default_quality_profile_id?: string;
  min_free_space_gb: number;
  naming_format?: string;
  folder_format?: string;
  tags: string[];
  created_at: string;
  updated_at: string;
}

export interface LibraryStats {
  movie_count: number;
  total_size_bytes: number;
  free_space_bytes: number;
  health_ok: boolean;
  health_message: string;
}

export interface LibraryRequest {
  name: string;
  root_path: string;
  default_quality_profile_id?: string;
  naming_format?: string;
  folder_format?: string;
  min_free_space_gb?: number;
  tags?: string[];
}

// Download Handling

export interface DownloadHandling {
  enable_completed: boolean;
  check_interval_minutes: number;
  redownload_failed: boolean;
  redownload_failed_interactive: boolean;
}

export interface RemotePathMapping {
  id: string;
  host: string;
  remote_path: string;
  local_path: string;
}

export interface CreateRemotePathMappingRequest {
  host: string;
  remote_path: string;
  local_path: string;
}

// Media Management

export interface MediaManagement {
  rename_movies: boolean;
  standard_movie_format: string;
  movie_folder_format: string;
  colon_replacement: "delete" | "dash" | "space-dash" | "smart";
  import_extra_files: boolean;
  extra_file_extensions: string;
  unmonitor_deleted_movies: boolean;
  /** Folder removed files are moved to; "" when none is set. */
  recycle_bin_path: string;
  /** Files older than this in the recycle bin are deleted; 0 = never. */
  recycle_bin_cleanup_days: number;
}

// Library disk import

export interface DiskFileTMDBMatch {
  tmdb_id: number;
  title: string;
  original_title: string;
  year: number;
}

export interface DiskFile {
  path: string;
  size_bytes: number;
  parsed_title: string;
  parsed_year: number;
  tmdb_match?: DiskFileTMDBMatch;
}

// Quality Profiles

export interface Quality {
  resolution: string;
  source: string;
  codec: string;
  hdr: string;
  audio_codec?: string;
  audio_channels?: string;
  name: string;
}

export interface QualityProfile {
  id: string;
  name: string;
  cutoff: Quality;
  qualities: Quality[];
  upgrade_allowed: boolean;
  upgrade_until?: Quality;
  managed_by_pulse?: boolean;
}

export interface QualityProfileRequest {
  name: string;
  cutoff: Quality;
  qualities: Quality[];
  upgrade_allowed: boolean;
  upgrade_until?: Quality;
}

// Quality Definitions

export interface QualityDefinition {
  id: string;
  name: string;
  resolution: string;
  source: string;
  codec: string;
  hdr: string;
  min_size: number;       // MB per minute (0 = no minimum)
  max_size: number;       // MB per minute (0 = no limit)
  preferred_size: number; // MB per minute target within [min, max] (0 = same as max)
  sort_order: number;
}

export interface QualityDefinitionUpdate {
  id: string;
  min_size: number;
  max_size: number;
  preferred_size: number;
}

// Indexers

export interface IndexerConfig {
  id: string;
  name: string;
  kind: string;
  enabled: boolean;
  priority: number;
  settings: Record<string, unknown>;
  min_seeders: number;
  created_at: string;
  updated_at: string;
  // Set once the indexer's listed seed counts have been compared with
  // what trackers report.
  seed_accuracy?: SeedAccuracy;
}

export interface SeedAccuracy {
  samples: number; // releases compared in the last 60 days
  ratio: number; // tracker-reported seeds per listed seed
  discounted: boolean; // unchecked counts are scaled down by ratio
}

export interface IndexerRequest {
  name: string;
  kind: string;
  enabled?: boolean;
  priority?: number;
  settings: Record<string, unknown>;
  min_seeders?: number;
}

// Download Clients

export interface DownloadClientConfig {
  id: string;
  name: string;
  kind: string;
  enabled: boolean;
  priority: number;
  settings: Record<string, unknown>;
  created_at: string;
  updated_at: string;
}

export interface DownloadClientRequest {
  name: string;
  kind: string;
  enabled?: boolean;
  priority?: number;
  settings: Record<string, unknown>;
}

// Notifications

// Test result

export interface TestResult {
  ok: boolean;
  message?: string;
}

// Movie files

export interface MediaInfo {
  container?: string;
  duration_secs?: number;
  video_bitrate?: number;
  codec?: string;
  width?: number;
  height?: number;
  resolution?: string;
  color_space?: string;
  hdr_format?: string;
  bit_depth?: number;
  audio_codec?: string;
  audio_channels?: number;
}

export interface MovieFile {
  id: string;
  movie_id: string;
  path: string;
  size_bytes: number;
  quality: Quality;
  edition?: string;
  imported_at: string;
  mediainfo?: MediaInfo;
  missing?: boolean; // the file is not at its recorded path
}

// Blocklist

interface BlocklistEntry {
  id: string;
  movie_id: string;
  movie_title: string;
  release_guid: string;
  release_title: string;
  indexer_id?: string;
  protocol: string;
  size: number;
  added_at: string;
  notes?: string;
}

export interface BlocklistPage {
  items: BlocklistEntry[];
  total: number;
  page: number;
  per_page: number;
}

// Filesystem browser

interface FsDirEntry {
  name: string;
  path: string;
}

export interface FsBrowseResult {
  path: string;
  parent: string | null;
  dirs: FsDirEntry[];
}

// Radarr import

export interface RadarrPreviewResult {
  version: string;
  movie_count: number;
  quality_profiles: { id: number; name: string }[];
  root_folders: { path: string; free_space_gb: number }[];
  indexers: { id: number; name: string; kind: string }[];
  download_clients: { id: number; name: string; kind: string }[];
}

export interface RadarrImportOptions {
  quality_profiles: boolean;
  libraries: boolean;
  indexers: boolean;
  download_clients: boolean;
  movies: boolean;
}

export interface CategoryResult {
  imported: number;
  skipped: number;
  failed: number;
}

export interface RadarrImportResult {
  quality_profiles: CategoryResult;
  libraries: CategoryResult;
  indexers: CategoryResult;
  download_clients: CategoryResult;
  movies: CategoryResult;
  errors: string[];
}

// Collections

export interface PersonSearchResult {
  person_id: number;
  name: string;
  profile_path: string;
  known_for_department: string;
}

export interface EntitySearchResult {
  id: number;
  name: string;
  image_path: string;
  subtitle: string;
  result_type: "person" | "franchise";
}

export interface CollectionItem {
  tmdb_id: number;
  title: string;
  year: number;
  poster_path: string;
  in_library: boolean;
  has_file?: boolean;
  movie_id: string;
  monitored: boolean;
}

export interface Collection {
  id: string;
  name: string;
  person_id: number;
  person_type: string;
  created_at: string;
  items?: CollectionItem[];
  total: number;
  in_library: number;
  missing: number;
}

// Media Servers

export interface MediaServerConfig {
  id: string;
  name: string;
  kind: string;
  enabled: boolean;
  settings: Record<string, unknown>;
  created_at: string;
  updated_at: string;
}

export interface MediaServerRequest {
  name: string;
  kind: string;
  enabled: boolean;
  settings: Record<string, unknown>;
}

// Plex Sync

export interface PlexSection {
  key: string;
  title: string;
  type: string;
}

export interface PlexSyncMovie {
  title: string;
  year: number;
  tmdb_id: number;
}

export interface PrismSyncMovie {
  id: string;
  title: string;
  year: number;
  tmdb_id: number;
  status: string;
}

export interface PlexSyncPreviewResult {
  plex_total: number;
  in_plex_only: PlexSyncMovie[];
  in_prism_only: PrismSyncMovie[];
  already_synced: number;
  unmatched: number;
}

export interface PlexSyncImportOptions {
  tmdb_ids: number[];
  library_id: string;
  quality_profile_id: string;
  monitored: boolean;
}

export interface PlexSyncImportResult {
  imported: number;
  skipped: number;
  failed: number;
  errors: string[];
}

// Import Lists

export interface ImportListConfig {
  id: string;
  name: string;
  kind: string;
  enabled: boolean;
  settings: Record<string, unknown>;
  search_on_add: boolean;
  monitor: boolean;
  min_availability: string;
  quality_profile_id: string;
  library_id: string;
  tag_ids: string[];
  created_at: string;
  updated_at: string;
}

export interface ImportListRequest {
  name: string;
  kind: string;
  enabled: boolean;
  settings: Record<string, unknown>;
  search_on_add: boolean;
  monitor: boolean;
  min_availability: string;
  quality_profile_id: string;
  library_id: string;
  tag_ids?: string[];
}

export interface ImportExclusion {
  id: string;
  tmdb_id: number;
  title: string;
  year: number;
  created_at: string;
}

export interface ImportExclusionRequest {
  tmdb_id: number;
  title: string;
  year: number;
}

export interface ImportListSyncResult {
  lists_processed: number;
  movies_added: number;
  movies_skipped: number;
  errors: string[];
}

// Release Explain

// Upgrade Recommendations

export interface UpgradeTier {
  label: string;
  from_quality: string;
  to_quality: string;
  count: number;
  movie_ids: string[];
}

export interface UpgradeRecommendations {
  total: number;
  tiers: UpgradeTier[];
}

// Custom Format Presets

interface CustomFormatSpecification {
  name: string;
  implementation: string;
  negate: boolean;
  required: boolean;
  fields: Record<string, string>;
}

export interface CustomFormat {
  id: string;
  name: string;
  include_when_renaming: boolean;
  specifications: CustomFormatSpecification[];
  created_at: string;
  updated_at: string;
}

export interface CustomFormatPreset {
  id: string;
  name: string;
  category: string;
  description: string;
  default_score: number;
}
