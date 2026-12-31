package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/beacon-stack/pulse/pkg/auth"

	"github.com/beacon-stack/pulse/pkg/healthcheck"
	beaconlog "github.com/beacon-stack/pulse/pkg/log"
	"github.com/beacon-stack/pulse/pkg/log/plugins/file"
	"github.com/beacon-stack/pulse/pkg/log/plugins/loki"
	"github.com/beacon-stack/pulse/pkg/metrics"
	"github.com/beacon-stack/pulse/pkg/notify"

	"github.com/beacon-stack/prism/internal/api"
	"github.com/beacon-stack/prism/internal/api/ws"
	"github.com/beacon-stack/prism/internal/applog"
	"github.com/beacon-stack/prism/internal/appmetrics"
	"github.com/beacon-stack/prism/internal/availability"
	"github.com/beacon-stack/prism/internal/config"
	"github.com/beacon-stack/prism/internal/core/activity"
	"github.com/beacon-stack/prism/internal/core/autosearch"
	"github.com/beacon-stack/prism/internal/core/blocklist"
	"github.com/beacon-stack/prism/internal/core/collection"
	"github.com/beacon-stack/prism/internal/core/customformat"
	"github.com/beacon-stack/prism/internal/core/downloader"
	"github.com/beacon-stack/prism/internal/core/downloadhandling"
	"github.com/beacon-stack/prism/internal/core/firstrun"
	"github.com/beacon-stack/prism/internal/core/health"
	"github.com/beacon-stack/prism/internal/core/importer"
	"github.com/beacon-stack/prism/internal/core/importlist"
	"github.com/beacon-stack/prism/internal/core/indexer"
	"github.com/beacon-stack/prism/internal/core/library"
	"github.com/beacon-stack/prism/internal/core/mediainfo"
	"github.com/beacon-stack/prism/internal/core/mediamanagement"
	"github.com/beacon-stack/prism/internal/core/mediaserver"
	"github.com/beacon-stack/prism/internal/core/movie"
	"github.com/beacon-stack/prism/internal/core/provider"
	"github.com/beacon-stack/prism/internal/core/quality"
	"github.com/beacon-stack/prism/internal/core/queue"
	"github.com/beacon-stack/prism/internal/core/recyclebin"
	"github.com/beacon-stack/prism/internal/core/removal"
	"github.com/beacon-stack/prism/internal/core/seedcheck"
	"github.com/beacon-stack/prism/internal/core/seedenforcer"
	"github.com/beacon-stack/prism/internal/core/stats"
	"github.com/beacon-stack/prism/internal/core/subtitles"
	"github.com/beacon-stack/prism/internal/core/tag"
	"github.com/beacon-stack/prism/internal/core/watchsync"
	"github.com/beacon-stack/prism/internal/db"
	dbgen "github.com/beacon-stack/prism/internal/db/generated"
	"github.com/beacon-stack/prism/internal/events"
	"github.com/beacon-stack/prism/internal/mediaservers"
	"github.com/beacon-stack/prism/internal/metadata/tmdb"
	"github.com/beacon-stack/prism/internal/notifications"
	"github.com/beacon-stack/prism/internal/plexsync"
	"github.com/beacon-stack/prism/internal/pulse"
	"github.com/beacon-stack/prism/internal/radarrimport"
	"github.com/beacon-stack/prism/internal/ratelimit"
	"github.com/beacon-stack/prism/internal/registry"
	"github.com/beacon-stack/prism/internal/scheduler"
	"github.com/beacon-stack/prism/internal/scheduler/jobs"
	"github.com/beacon-stack/prism/internal/trakt"
	"github.com/beacon-stack/prism/internal/version"

	// Blank-import built-in plugins so their init() functions register
	// them with the default registry before any service is constructed.
	_ "github.com/beacon-stack/prism/plugins/downloaders/deluge"
	_ "github.com/beacon-stack/prism/plugins/downloaders/haul"
	_ "github.com/beacon-stack/prism/plugins/downloaders/nzbget"
	_ "github.com/beacon-stack/prism/plugins/downloaders/qbittorrent"
	_ "github.com/beacon-stack/prism/plugins/downloaders/sabnzbd"
	_ "github.com/beacon-stack/prism/plugins/downloaders/transmission"
	_ "github.com/beacon-stack/prism/plugins/indexers/newznab"
	_ "github.com/beacon-stack/prism/plugins/indexers/torznab"
	_ "github.com/beacon-stack/prism/plugins/mediaservers/emby"
	_ "github.com/beacon-stack/prism/plugins/mediaservers/jellyfin"
	_ "github.com/beacon-stack/prism/plugins/mediaservers/plex"

	// Import list plugins
	_ "github.com/beacon-stack/prism/plugins/importlists/custom_list"
	_ "github.com/beacon-stack/prism/plugins/importlists/mdblist"
	_ "github.com/beacon-stack/prism/plugins/importlists/plex_watchlist"
	_ "github.com/beacon-stack/prism/plugins/importlists/stevenlu"
	_ "github.com/beacon-stack/prism/plugins/importlists/tmdb_collection"
	_ "github.com/beacon-stack/prism/plugins/importlists/tmdb_list"
	_ "github.com/beacon-stack/prism/plugins/importlists/tmdb_now_playing"
	_ "github.com/beacon-stack/prism/plugins/importlists/tmdb_person"
	_ "github.com/beacon-stack/prism/plugins/importlists/tmdb_popular"
	_ "github.com/beacon-stack/prism/plugins/importlists/tmdb_top_rated"
	_ "github.com/beacon-stack/prism/plugins/importlists/tmdb_trending"
	_ "github.com/beacon-stack/prism/plugins/importlists/tmdb_upcoming"
	_ "github.com/beacon-stack/prism/plugins/importlists/trakt_anticipated"
	_ "github.com/beacon-stack/prism/plugins/importlists/trakt_box_office"
	_ "github.com/beacon-stack/prism/plugins/importlists/trakt_list"
	_ "github.com/beacon-stack/prism/plugins/importlists/trakt_popular"
	_ "github.com/beacon-stack/prism/plugins/importlists/trakt_trending"
)

func main() {
	// "prism healthcheck" (and the wget link) answer the container health
	// check and exit; the image has no shell or wget of its own.
	healthcheck.Run(os.Args, "http://127.0.0.1:"+envOr("PRISM_SERVER_PORT", "8282")+"/health")
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var cfgFile string
	flag.StringVar(&cfgFile, "config", "", "path to config file (default: ~/.config/prism/config.yaml)")
	flag.Parse()

	// Config
	cfg, err := config.Load(cfgFile)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	// Logger
	// Shared module from pulse/pkg/log — stdout JSON, ring buffer
	// behind /api/v1/system/logs, pluggable sinks via env vars.
	logger, logSystem := beaconlog.New(beaconlog.Config{
		Service: "prism",
		Level:   cfg.Log.Level,
		Format:  cfg.Log.Format,
	})
	// What /metrics serves. The logger is wrapped first, so every line
	// written from here on is counted by level. Each service that calls
	// something outside Prism is instrumented where it is created below,
	// before anything can use it.
	appMetrics := metrics.New(metrics.Options{App: "prism", Version: version.Version, BuildTime: version.BuildTime})
	logger = appMetrics.WrapLogger(logger)
	// Outermost, so no line reaches any sink with a key or a full URL in it.
	logger = slog.New(applog.Redact(logger.Handler()))
	slog.SetDefault(logger)
	// Each part of the app names itself in its lines (CLAUDE.md lists the names).
	part := func(name string) *slog.Logger { return beaconlog.Component(logger, name) }
	defer logSystem.Close(context.Background())

	if url := os.Getenv("BEACON_LOG_LOKI_URL"); url != "" {
		p, err := loki.New(loki.Config{
			Service:   "prism",
			URL:       url,
			TenantID:  os.Getenv("BEACON_LOG_LOKI_TENANT"),
			BasicUser: os.Getenv("BEACON_LOG_LOKI_USER"),
			BasicPass: os.Getenv("BEACON_LOG_LOKI_PASS"),
		})
		if err != nil {
			logger.Warn("loki plugin disabled", "error", err)
		} else {
			logSystem.Add(p)
			logger.Info("log sink: loki", "url", url)
		}
	}
	if path := os.Getenv("BEACON_LOG_FILE_PATH"); path != "" {
		p, err := file.New(file.Config{Path: path})
		if err != nil {
			logger.Warn("file log plugin disabled", "error", err)
		} else {
			logSystem.Add(p)
			logger.Info("log sink: file", "path", path)
		}
	}
	dockerLogs := beaconlog.NewDockerLogsReader()

	// Advisory config file permission check — use the resolved path so the
	// warning fires whether the file was specified explicitly or found at the
	// default location (~/.config/prism/config.yaml).
	checkPath := cfg.ConfigFile
	if checkPath == "" {
		checkPath = cfgFile // may also be "" if no file was found at all
	}
	if checkPath != "" {
		if info, statErr := os.Stat(checkPath); statErr == nil {
			if info.Mode()&0o044 != 0 {
				if chmodErr := os.Chmod(checkPath, 0o600); chmodErr != nil {
					logger.Warn("config file is group- or world-readable and chmod failed — please run: chmod 600 "+checkPath,
						"path", checkPath,
						"error", chmodErr,
					)
				} else {
					logger.Info("fixed config file permissions to 0600",
						"path", checkPath,
					)
				}
			}
		}
	}

	// API Key
	generated, err := config.EnsureAPIKey(cfg)
	if err != nil {
		return fmt.Errorf("ensuring API key: %w", err)
	}
	if generated {
		// Try to persist the key so it survives restarts. This works when
		// the config directory is writable (local installs, Docker with a
		// volume at /config). If it fails we log a warning and continue —
		// the key still works for this session but will change on restart.
		if _, persistErr := config.WriteConfigKey(cfg.ConfigFile, "auth.api_key", cfg.Auth.APIKey.Value()); persistErr != nil {
			// Print the key to stderr directly — it must be visible to the operator
			// so they can configure clients, but we do NOT put it in structured logs
			// (which are often shipped to log aggregators and retained long-term).
			fmt.Fprintf(os.Stderr, "\n  !! API key generated but could not be saved to disk.\n"+
				"  !! It will change on next restart. Set it now in your client:\n"+
				"  !!\n"+
				"  !!   API key: %s\n"+
				"  !!\n"+
				"  !! Hint: mount a writable volume at /config (Docker) or ensure\n"+
				"  !!        ~/.config/prism/ is writable.\n\n",
				cfg.Auth.APIKey.Value())
			logger.Warn("API key generated but could not be persisted — it will change on next restart",
				"hint", "mount a writable volume at /config (Docker) or ensure ~/.config/prism/ is writable",
				"error", persistErr,
			)
		} else {
			logger.Info("API key generated and saved to config — stable across restarts")
		}
	} else {
		logger.Debug("API key loaded", "source", "config/env")
	}

	// Startup banner
	configFile := cfg.ConfigFile
	if configFile == "" {
		configFile = "(none — using defaults/env)"
	}
	logger.Info("Prism starting",
		"version", version.Version,
		"build_time", version.BuildTime,
		"go", version.GoVersion(),
		"db_path", cfg.Database.Path,
		"config_file", configFile,
	)

	// Log registered plugins so operators can confirm which plugins are active.
	for _, kind := range registry.Default.IndexerKinds() {
		logger.Debug("registered indexer plugin", "plugin", kind)
	}
	for _, kind := range registry.Default.DownloaderKinds() {
		logger.Debug("registered downloader plugin", "plugin", kind)
	}
	for _, kind := range registry.Default.MediaServerKinds() {
		logger.Debug("registered media server plugin", "plugin", kind)
	}
	for _, kind := range registry.Default.ImportListKinds() {
		logger.Debug("registered import list plugin", "plugin", kind)
	}

	// Feature warnings
	if cfg.TMDB.APIKey.IsEmpty() {
		logger.Warn("TMDB API key not configured — movie metadata and search features are disabled",
			"hint", "set tmdb.api_key in config.yaml or PRISM_TMDB_API_KEY env var",
		)
	}

	// Database
	database, err := db.Open(cfg.Database)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	logger.Debug("database connected", "path", cfg.Database.Path)

	if err := db.Migrate(database.SQL); err != nil {
		return fmt.Errorf("running migrations: %w", err)
	}

	logger.Debug("database migrations up to date")

	// Event bus
	bus := events.New(part("events"))

	// WebSocket hub
	wsHub := ws.NewHub(part("websocket"))
	bus.Subscribe(wsHub.HandleEvent)

	// Services
	queries := dbgen.New(database.SQL)

	qualitySvc := quality.NewService(queries, bus)
	qualitySvc.SetLogger(part("quality"))
	qualityDefSvc := quality.NewDefinitionService(queries)
	qualityDefSvc.SetLogger(part("quality"))

	// Resolve the effective TMDB key: Settings-UI override wins over the
	// baked default. Changes made in the UI take effect at next Prism
	// restart (the tmdb client caches the key at construction).
	providerResolver := provider.NewResolver(queries)
	providerResolver.SetLogger(part("settings"))
	effectiveTMDBKey, tmdbSource, err := providerResolver.EffectiveKey(context.Background(), provider.TMDB)
	if err != nil {
		return fmt.Errorf("resolving TMDB key: %w", err)
	}
	effectiveTraktID, traktSource, err := providerResolver.EffectiveKey(context.Background(), provider.Trakt)
	if err != nil {
		return fmt.Errorf("resolving Trakt client ID: %w", err)
	}
	if effectiveTraktID != "" {
		cfg.Trakt.ClientID = config.Secret(effectiveTraktID)
		logger.Debug("Trakt client ID configured", "source", traktSource)
	}

	tmdbMetrics := tmdb.NewMetrics(appMetrics.Registerer())
	var rawTMDB *tmdb.Client
	if effectiveTMDBKey != "" {
		rawTMDB = tmdb.New(effectiveTMDBKey, part("metadata"))
		rawTMDB.CountIn(tmdbMetrics)
		logger.Debug("TMDB metadata client configured", "source", tmdbSource)
	} else {
		logger.Warn("TMDB metadata client disabled — no baked default and no Settings override",
			"hint", "set one in Settings \u2192 Providers or rebuild the image with TMDB_API_KEY",
		)
	}
	// tmdbClient is the interface used by movie and library services.
	// Declared separately to keep the nil-interface semantics correct.
	var tmdbClient movie.MetadataProvider
	if rawTMDB != nil {
		tmdbClient = rawTMDB
	}

	librarySvc := library.NewService(queries, bus, tmdbClient)
	librarySvc.SetLogger(part("library"))
	if err := firstrun.Run(context.Background(), qualitySvc, librarySvc, firstrun.Options{}, logger); err != nil {
		logger.Warn("first-run defaults failed", "error", err)
	}
	movieSvc := movie.NewService(queries, tmdbClient, bus, part("movies"), movie.WithDB(database.SQL))
	librarySvc.SetFileAttacher(movieSvc.AttachFile)
	librarySvc.SetFileForgetter(func(ctx context.Context, fileID string) error {
		return movieSvc.DeleteFile(ctx, fileID, false)
	})
	blocklistSvc := blocklist.NewService(queries)
	blocklistSvc.SetLogger(part("blocklist"))
	indexerRL := ratelimit.New()
	indexerSvc := indexer.NewService(queries, registry.Default, bus, indexerRL)
	indexerSvc.SetLogger(part("indexer"))
	indexerSvc.Instrument(appMetrics.Registerer())
	// Remember which indexers keep missing across restarts, so the first
	// searches after a deploy don't give them the full wait again.
	if err := indexerSvc.LoadHealth(context.Background()); err != nil {
		logger.Warn("could not restore indexer health; starting fresh", "error", err)
	}
	downloaderSvc := downloader.NewService(queries, registry.Default, bus)
	downloaderSvc.SetLogger(part("downloader"))
	downloaderSvc.Instrument(appMetrics.Registerer())
	queueSvc := queue.NewService(queries, downloaderSvc, bus, part("queue"))
	queueSvc.Instrument(appMetrics.Registerer())
	queueSvc.SetSeedRecorder(indexerSvc)

	tagSvc := tag.NewService(queries)
	tagSvc.SetLogger(part("tags"))
	cfSvc := customformat.NewService(queries)
	cfSvc.SetLogger(part("quality"))

	mmSvc := mediamanagement.NewService(queries)
	mmSvc.SetLogger(part("settings"))
	recycleSvc := recyclebin.New(mmSvc, part("recyclebin"))
	// Files another app (Atlas) marks for removal wait here for a person.
	// Only tracked files inside a library folder are ever accepted, and an
	// approved one goes to the recycle bin.
	removalSvc := removal.NewService(removal.Config{
		Queries: queries,
		Roots: func(ctx context.Context) ([]string, error) {
			libs, err := librarySvc.List(ctx)
			if err != nil {
				return nil, err
			}
			roots := make([]string, 0, len(libs))
			for _, l := range libs {
				roots = append(roots, l.RootPath)
			}
			return roots, nil
		},
		Bin:    recycleSvc,
		Files:  movieSvc,
		Logger: part("removal"),
	})
	if err := removalSvc.ClearInterrupted(context.Background()); err != nil {
		logger.Warn("could not reset removals interrupted by a restart", "error", err)
	}
	dhSvc := downloadhandling.NewService(queries)
	dhSvc.SetLogger(part("settings"))

	// MediaInfo scanner
	// Resolve scan_timeout; fall back to 30s if unparseable.
	scanTimeout := 30 * time.Second
	if cfg.MediaInfo.ScanTimeout != "" {
		if d, err := time.ParseDuration(cfg.MediaInfo.ScanTimeout); err == nil {
			scanTimeout = d
		}
	}
	mediainfoScanner := mediainfo.New(cfg.MediaInfo.FFprobePath, scanTimeout)
	if mediainfoScanner.Available() {
		logger.Debug("mediainfo scanner available", "ffprobe", mediainfoScanner.FFprobePath())
	} else {
		logger.Warn("mediainfo scanner unavailable — ffprobe not found; set mediainfo.ffprobe_path in config or install ffprobe")
	}
	mediainfoSvc := mediainfo.NewService(mediainfoScanner, queries, part("mediainfo"))
	mediainfoSvc.Instrument(appMetrics.Registerer())

	activitySvc := activity.NewService(queries, part("activity"))
	activitySvc.Subscribe(bus)

	importerSvc := importer.NewService(queries, bus, part("importer"), mmSvc, dhSvc, mediainfoSvc, database.SQL)
	importerSvc.Instrument(appMetrics.Registerer())
	importerSvc.Subscribe()

	seedEnforcerSvc := seedenforcer.NewService(queries, indexerSvc, downloaderSvc, bus, part("seeding"))
	seedEnforcerSvc.Subscribe()

	mediaServerSvc := mediaserver.NewService(queries, registry.Default)
	mediaServerSvc.SetLogger(part("mediaserver"))
	msDispatcher := mediaservers.NewDispatcher(queries, registry.Default, bus, part("mediaserver"))
	msDispatcher.Instrument(appMetrics.Registerer())
	msDispatcher.Subscribe()

	plexSyncSvc := plexsync.NewService(mediaServerSvc, movieSvc, queries)
	plexSyncSvc.SetLogger(part("mediaserver"))
	availabilitySvc := availability.NewService(mediaServerSvc, queueSvc, part("availability"))
	go func() {
		// Read the media servers once at start so the first page load is right.
		if err := availabilitySvc.Refresh(context.Background()); err != nil {
			logger.Warn("availability: first refresh failed", "error", err)
		}
	}()
	watchSyncSvc := watchsync.NewService(queries, mediaServerSvc, movieSvc, registry.Default, part("watchsync"))
	watchSyncSvc.Instrument(appMetrics.Registerer())

	healthSvc := health.NewService(librarySvc, downloaderSvc, indexerSvc, part("health"))

	radarrImportSvc := radarrimport.NewService(movieSvc, qualitySvc, librarySvc, indexerSvc, downloaderSvc)
	radarrImportSvc.SetLogger(part("radarr_import"))
	statsSvc := stats.NewService(queries, movieSvc)

	var collectionSvc *collection.Service
	if rawTMDB != nil {
		collectionSvc = collection.NewService(queries, rawTMDB, movieSvc, part("collections"))
	}

	// AutoSearch service (used by release routes and import lists)
	var autoSvc *autosearch.Service
	if indexerSvc != nil && movieSvc != nil && downloaderSvc != nil && qualitySvc != nil {
		autoSvc = autosearch.NewService(
			indexerSvc, movieSvc, downloaderSvc,
			blocklistSvc, qualitySvc, cfSvc, tagSvc, bus, part("autosearch"),
		)
		autoSvc.Instrument(appMetrics.Registerer())
		autoSvc.SetSeedChecker(seedcheck.NewService(downloaderSvc))
	}

	// Trakt client (optional — only created if a client ID is configured)
	var traktClient *trakt.Client
	if !cfg.Trakt.ClientID.IsEmpty() {
		traktClient = trakt.New(cfg.Trakt.ClientID.Value(), part("metadata"))
		traktClient.Instrument(appMetrics.Registerer())
	}

	// Import list service
	importListSvc := importlist.NewService(queries, registry.Default, movieSvc, autoSvc, rawTMDB, traktClient, part("importlist"))
	importListSvc.Instrument(appMetrics.Registerer())

	// Scheduler
	// Load queue poll interval from download handling settings. Default to 60s
	// on error so the scheduler always starts.
	queuePollInterval, err := dhSvc.CheckInterval(context.Background())
	if err != nil {
		logger.Warn("failed to load download handling interval, using 60s default", "error", err)
		queuePollInterval = 60 * time.Second
	}

	sched := scheduler.New(part("scheduler"))
	jobLog := part("scheduler")
	sched.Add(jobs.QueuePoll(queueSvc, queuePollInterval, jobLog))
	sched.Add(jobs.LibraryScan(librarySvc, jobLog))
	sched.Add(jobs.RSSSync(indexerSvc, downloaderSvc, qualitySvc, queries, jobLog))
	sched.Add(jobs.RefreshMetadata(movieSvc, queries, jobLog))
	sched.Add(jobs.StatsSnapshot(statsSvc, jobLog))
	sched.Add(jobs.ImportListSync(importListSvc, jobLog))
	sched.Add(jobs.ActivityPrune(activitySvc, jobLog))
	sched.Add(jobs.WatchSync(watchSyncSvc, jobLog))
	sched.Add(jobs.AvailabilityRefresh(availabilitySvc, jobLog))
	sched.Add(jobs.RecycleBinCleanup(recycleSvc, jobLog))
	sched.Instrument(appMetrics.Registerer())

	// Pulse integration (optional)
	cfgrrIntegration, err := pulse.New(cfg.Pulse, cfg.Server.Host, cfg.Server.Port, cfg.Auth.APIKey.Value(), part("pulse"))
	if err != nil {
		logger.Warn("pulse integration failed — continuing without it", "error", err)
	}
	if cfgrrIntegration != nil {
		defer cfgrrIntegration.Close()
		cfgrrIntegration.Instrument(appMetrics.Registerer())
	}

	// Subtitles: Morse, when the Pulse this app is connected to has one.
	if cfgrrIntegration != nil && cfgrrIntegration.Client != nil {
		subs := subtitles.New("prism", func(ctx context.Context) (subtitles.Endpoint, bool, error) {
			found, err := cfgrrIntegration.Client.DiscoverByCapability(ctx, subtitles.Capability)
			if err != nil {
				return subtitles.Endpoint{}, false, err
			}
			for _, svc := range found {
				if svc.Status == "online" && svc.APIURL != "" {
					return subtitles.Endpoint{URL: svc.APIURL, APIKey: svc.APIKey}, true, nil
				}
			}
			return subtitles.Endpoint{}, false, nil
		}, nil, part("subtitles"))
		subs.Instrument(appMetrics.Registerer())
		importerSvc.SetSubtitles(subs)
		movieSvc.SetSubtitles(subs)
		librarySvc.SetSubtitles(subs)
	}

	// Notifications
	// Through Pulse when connected to one that has channels, otherwise from
	// Prism's own channels (pulse/pkg/notify).
	notifyStore, notifyOutbox, err := notifications.Setup(context.Background(), notifications.Deps{
		DB: database.SQL, Q: queries, Bus: bus, Log: part("notifications"),
		Hub: func() notify.Hub {
			if cfgrrIntegration == nil || cfgrrIntegration.Client == nil {
				return nil
			}
			return cfgrrIntegration.Client.NotifyHub()
		},
	})
	if err != nil {
		logger.Error("notifications unavailable", "error", err)
		os.Exit(1)
	}
	notifyOutbox.Instrument(appMetrics.Registerer())

	// Who may use the app. Settings live in auth.json beside the database.
	gate, err := auth.Open(auth.Options{
		App:           "Prism",
		APIKey:        cfg.Auth.APIKey.Value(),
		AllowedHosts:  auth.ListFromEnv("PRISM_SERVER_ALLOWED_HOSTS"),
		LocalNetworks: auth.ListFromEnv("PRISM_AUTH_LOCAL_NETWORKS"),
	}, filepath.Dir(cfg.Database.Path), auth.Settings{})
	if err != nil {
		return fmt.Errorf("loading login settings: %w", err)
	}
	switch gate.Settings().Mode() {
	case auth.RequiredEverywhere:
		logger.Debug("a login is required from every address")
	case auth.RequiredOutside:
		logger.Debug("the local network needs no login; other addresses log in")
	default:
		logger.Debug("no login: the local network gets in, other addresses are refused")
	}

	appMetrics.DB(database.SQL, "main")
	appmetrics.Register(appMetrics, appmetrics.Deps{
		Q:               queries,
		Bus:             bus,
		Movies:          movieSvc,
		Stats:           statsSvc,
		Availability:    availabilitySvc,
		Queue:           queueSvc,
		Indexers:        indexerSvc,
		Health:          healthSvc,
		MediaInfo:       mediainfoSvc,
		WSClients:       wsHub.Clients,
		TraktConfigured: traktClient != nil,
	})

	// HTTP router
	startTime := time.Now()
	router := api.NewRouter(api.RouterConfig{
		Auth:                     cfg.Auth.APIKey,
		Gate:                     gate,
		Logger:                   part("api"),
		StartTime:                startTime,
		DB:                       database.SQL,
		NotifyStore:              notifyStore,
		NotifyOutbox:             notifyOutbox,
		DBType:                   "sqlite",
		DBPath:                   cfg.Database.Path,
		ConfigFile:               cfg.ConfigFile,
		TMDBKeyIsDefault:         cfg.TMDBKeyIsDefault,
		QualityService:           qualitySvc,
		QualityDefinitionService: qualityDefSvc,
		LibraryService:           librarySvc,
		MovieService:             movieSvc,
		TMDBClient:               rawTMDB,
		IndexerService:           indexerSvc,
		DownloaderService:        downloaderSvc,
		BlocklistService:         blocklistSvc,
		RemovalService:           removalSvc,
		QueueService:             queueSvc,
		Scheduler:                sched,
		HealthService:            healthSvc,
		MediaManagementService:   mmSvc,
		RecycleBinService:        recycleSvc,
		DownloadHandlingService:  dhSvc,
		RadarrImportService:      radarrImportSvc,
		StatsService:             statsSvc,
		MediaInfoService:         mediainfoSvc,
		CollectionService:        collectionSvc,
		MediaServerService:       mediaServerSvc,
		PlexSyncService:          plexSyncSvc,
		TagService:               tagSvc,
		CustomFormatService:      cfSvc,
		AutoSearchService:        autoSvc,
		ActivityService:          activitySvc,
		WatchSyncService:         watchSyncSvc,
		Availability:             availabilitySvc,
		ImportListService:        importListSvc,
		ImporterService:          importerSvc,
		ProviderResolver:         providerResolver,
		LogSystem:                logSystem,
		DockerLogs:               dockerLogs,
		WSHub:                    wsHub,
		Bus:                      bus,
		PulseSyncHandler:         pulseSyncHandler(cfgrrIntegration, indexerSvc, downloaderSvc),
		TMDBMetrics:              tmdbMetrics,
		Metrics:                  appMetrics,
	})

	// HTTP server
	addr := fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port)
	srv := &http.Server{
		Addr:         addr,
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	logStartup(logger, cfg, startup{
		q: queries, auth: gate.Settings().Mode(), ffprobe: mediainfoScanner.Available(),
		pulse: cfgrrIntegration != nil, tmdb: rawTMDB != nil, trakt: traktClient != nil,
	})

	// Start background services
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Pulse sync — pull assigned indexers, download clients, quality profiles, and shared settings.
	if cfgrrIntegration != nil {
		go cfgrrIntegration.StartSyncLoop(ctx, indexerSvc, downloaderSvc, qualitySvc, mmSvc, 30*time.Second)
	}

	go sched.Start(ctx)
	go notifyOutbox.Run(ctx)
	go (&notify.HealthWatcher{Outbox: notifyOutbox, Every: 15 * time.Minute, Check: notifications.HealthCheck(healthSvc.Check)}).Run(ctx)

	serverErr := make(chan error, 1)
	go func() {
		logger.Info("HTTP server listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	// Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-serverErr:
		return fmt.Errorf("server error: %w", err)
	case sig := <-quit:
		logger.Info("shutdown signal received", "signal", sig)
	}

	// Cancel scheduler and in-flight background jobs.
	cancel()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutCancel()

	if err := srv.Shutdown(shutCtx); err != nil {
		return fmt.Errorf("graceful shutdown failed: %w", err)
	}

	logger.Info("server stopped cleanly")
	return nil
}

// pulseSyncHandler returns the Pulse sync webhook handler,
// or nil if integration is disabled.
func pulseSyncHandler(integration *pulse.Integration, indexerSvc *indexer.Service, dlSvc *downloader.Service) http.HandlerFunc {
	if integration == nil {
		return nil
	}
	return integration.SyncHandler(indexerSvc, dlSvc)
}

// envOr returns the environment variable, or def when it's unset.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// startup is what the start-up line reports besides the configuration.
type startup struct {
	q                           dbgen.Querier
	auth                        string
	ffprobe, pulse, tmdb, trakt bool
}

// logStartup says in one line what Prism is running with: the first
// thing to look at when a setting doesn't seem to apply.
func logStartup(logger *slog.Logger, cfg *config.Config, s startup) {
	ctx := context.Background()
	// A count that can't be read shows as -1: the database has its own errors.
	libs, clients, servers, indexers := -1, -1, -1, -1
	if l, err := s.q.ListLibraries(ctx); err == nil {
		libs = len(l)
	}
	if l, err := s.q.ListIndexerConfigs(ctx); err == nil {
		indexers = len(l)
	}
	if l, err := s.q.ListDownloadClientConfigs(ctx); err == nil {
		clients = len(l)
	}
	if l, err := s.q.ListMediaServerConfigs(ctx); err == nil {
		servers = len(l)
	}
	logger.Info("Prism ready",
		"version", version.Version,
		"log_level", cfg.Log.Level,
		"auth", s.auth,
		"libraries", libs,
		"indexers", indexers,
		"download_clients", clients,
		"media_servers", servers,
		"ffprobe", s.ffprobe,
		"pulse_connected", s.pulse,
		"tmdb", s.tmdb,
		"trakt", s.trakt,
	)
}
