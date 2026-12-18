package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/gofiber/contrib/websocket"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/cors"
	"github.com/gofiber/fiber/v2/middleware/logger"
	"github.com/gofiber/fiber/v2/middleware/recover"
	fiberSwagger "github.com/gofiber/swagger"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"

	"github.com/makeasinger/api/docs"
	"github.com/makeasinger/api/internal/appstore"
	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/config"
	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/dbrename"
	"github.com/makeasinger/api/internal/deletionmark"
	"github.com/makeasinger/api/internal/googleplay"
	"github.com/makeasinger/api/internal/handler"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/internal/identity"
	"github.com/makeasinger/api/internal/jobs"
	"github.com/makeasinger/api/internal/lyricsprovider"
	"github.com/makeasinger/api/internal/middleware"
	"github.com/makeasinger/api/internal/model"
	"github.com/makeasinger/api/internal/push"
	"github.com/makeasinger/api/internal/service"
	"github.com/makeasinger/api/internal/social"
	ws "github.com/makeasinger/api/internal/websocket"
	"github.com/makeasinger/api/internal/worker"
	"github.com/makeasinger/api/pkg/response"
)

// @title          Make-Singer API
// @version        1.0
// @description    Backend API for Make-Singer — AI-powered music creation platform.
// @host           localhost:8000
// @BasePath       /
// @schemes        http https
// @securityDefinitions.apikey BearerAuth
// @in             header
// @name           Authorization
// @description    Enter your bearer token in the format **Bearer &lt;token&gt;**
func main() {
	// Load configuration
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	// Configure Swagger host/scheme based on environment
	if cfg.Server.APIDomain != "" {
		docs.SwaggerInfo.Host = cfg.Server.APIDomain
		docs.SwaggerInfo.Schemes = []string{"https"}
	} else {
		docs.SwaggerInfo.Host = "localhost:" + cfg.Server.Port
		docs.SwaggerInfo.Schemes = []string{"http"}
	}

	// Initialize Redis client
	redisClient := redis.NewClient(&redis.Options{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})

	// Test Redis connection
	ctx := context.Background()
	if err := redisClient.Ping(ctx).Err(); err != nil {
		log.Printf("Warning: Redis not available: %v", err)
	}

	// Our own OpenID Provider: the ONLY authentication path for /api/*.
	// The issuer is mandatory; the old legacy HMAC / Zitadel / gateway paths
	// were removed because each one was an OP-less "fallback" mode that, on a
	// misconfiguration, opened /api to weak or non-expiring tokens.
	//
	// A startup failure is FATAL. A pod that answers every request with 401
	// but looks healthy on /health is a silent outage; CrashLoopBackOff is
	// the correct, visible signal, and a restart is the correct recovery
	// from a transient outage (e.g. Postgres).
	if cfg.Auth.Issuer == "" {
		log.Fatalf("AUTH_ISSUER is required: /api cannot be protected without an identity provider")
	}
	// Existing databases are converted from Turkish to English names before
	// ANY migrator runs (identity.Start migrates, then social/credit/jobs).
	// FATAL: a half-renamed schema must never reach a migrator.
	renamePool, err := identity.Connect(ctx, cfg.Auth.DBURL)
	if err != nil {
		log.Fatalf("Could not connect to the database for the rename step: %v", err)
	}
	if err := dbrename.Run(ctx, renamePool, cfg.Auth.ClientID); err != nil {
		log.Fatalf("Database rename step failed: %v", err)
	}
	renamePool.Close()

	identityServer, err := identity.Start(ctx, &cfg.Auth, redisClient, cfg.Server.Env)
	if err != nil {
		log.Fatalf("Could not start the identity provider, the service is not starting: %v", err)
	}
	log.Printf("Identity provider at %s, issuer %s", cfg.Auth.Port, cfg.Auth.Issuer)
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = identityServer.Shutdown(shutdownCtx)
	}()

	// Discover (social): same database as identity, but its own pool, its own
	// schema (social) and its own migration table. FATAL like identity:
	// a pod without the social tables answers every /api/social request with 500.
	socialPool, err := identity.Connect(ctx, cfg.Auth.DBURL)
	if err != nil {
		log.Fatalf("Could not connect to the social database: %v", err)
	}
	defer socialPool.Close()
	if err := social.Migrate(ctx, socialPool); err != nil {
		log.Fatalf("Social migration failed: %v", err)
	}
	socialStore := social.NewPostgresStore(socialPool)

	// Credits (Kredi): same database, own pool, own schema (credit) and own
	// migration table. FATAL like social: a pod without the credit tables
	// would fail every spend and purchase.
	creditPool, err := identity.Connect(ctx, cfg.Auth.DBURL)
	if err != nil {
		log.Fatalf("Could not connect to the credit database: %v", err)
	}
	defer creditPool.Close()
	if err := credit.Migrate(ctx, creditPool); err != nil {
		log.Fatalf("Credit migration failed: %v", err)
	}
	creditStore := credit.NewPostgresStore(creditPool)
	creditService := credit.NewService(creditStore, creditSettings(cfg))
	if !cfg.Credits.Enforce {
		log.Println("Credits: shadow mode (CREDITS_ENFORCE=false), spends are metered but never refused")
	}

	// Jobs (schema jobs): same database, own pool, own schema and migration table.
	// FATAL like social/credit: render and master jobs live here. The bus
	// bus publishes committed events to every pod.
	jobsPool, err := identity.Connect(ctx, cfg.Auth.DBURL)
	if err != nil {
		log.Fatalf("Could not connect to the jobs database: %v", err)
	}
	defer jobsPool.Close()
	if err := jobs.Migrate(ctx, jobsPool); err != nil {
		log.Fatalf("Jobs migration failed: %v", err)
	}
	jobBus := jobs.NewRedisBus(redisClient)
	jobStore := jobs.NewPostgresStore(jobsPool, jobBus)
	// Records the previous release left in Redis (24 h TTL) move into the store.
	if copied, refreshed, err := jobs.ImportRedisJobs(ctx, redisClient, jobStore); err != nil {
		log.Printf("Warning: Redis job import failed after %d copied, %d refreshed: %v", copied, refreshed, err)
	} else {
		log.Printf("Redis job import: %d copied, %d refreshed", copied, refreshed)
	}

	// Initialize Asynq client
	asynqClient := asynq.NewClient(asynq.RedisClientOpt{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})
	defer asynqClient.Close()
	asynqInspector := asynq.NewInspector(asynq.RedisClientOpt{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	})
	defer asynqInspector.Close()

	// A second import catches records that an old pod wrote after the first
	// one, during a rolling deploy.
	if _, err := asynqClient.Enqueue(asynq.NewTask(jobs.TaskTypeRedisImport, nil),
		asynq.Queue(worker.QueueMaintenance),
		asynq.ProcessIn(20*time.Minute),
		asynq.Unique(19*time.Minute),
		asynq.MaxRetry(0),
	); err != nil && !errors.Is(err, asynq.ErrDuplicateTask) {
		log.Printf("Warning: could not queue the delayed Redis job import: %v", err)
	}

	// A finished job queues its push; the send happens on the worker (never
	// inline: the hook runs on the goroutine that finished the job).
	if cfg.Push.Enabled {
		jobStore.OnFinished(func(_ context.Context, job model.Job) {
			if err := worker.EnqueuePush(asynqClient, job.ID); err != nil {
				log.Printf("push: could not queue the notification of job %s: %v", job.ID, err)
			}
		})
	}

	// Initialize validator
	validate := validator.New()

	// Initialize WebSocket hub
	hub := ws.NewHub(jobBus).WithSnapshot(jobStore.Get)
	go hub.Run(ctx)
	userStreams := ws.NewUserStreams(jobStore)
	go func() { _ = jobBus.Run(ctx, userStreams.Deliver) }()

	// Initialize external clients
	groqClient := client.NewGroqClient(&cfg.Groq)
	openaiClient := client.NewOpenAIClient(&cfg.OpenAI)
	anthropicClient := client.NewAnthropicClient(&cfg.Anthropic)
	chatClients := map[lyricsprovider.Name]client.ChatClient{
		lyricsprovider.Groq:      groqClient,
		lyricsprovider.OpenAI:    openaiClient,
		lyricsprovider.Anthropic: anthropicClient,
	}
	lyricsSelector, err := newLyricsSelector(cfg, chatClients, lyricsprovider.NewPostgresStore(creditPool))
	if err != nil {
		log.Fatalf("FATAL: %v", err)
	}
	// The draft may run on its own (faster) provider (DRAFT_PROVIDER).
	var draftSource service.ClientSource = lyricsSelector
	if cfg.Draft.Provider != "" {
		name, perr := lyricsprovider.ParseName(cfg.Draft.Provider)
		if perr != nil {
			log.Fatalf("FATAL: DRAFT_PROVIDER: %v", perr)
		}
		draftSource = service.PinnedSource{Name: name, Client: chatClients[name], Fallback: lyricsSelector}
	}
	sunoClient := client.NewSunoClient(&cfg.Suno)
	if cfg.Suno.CallbackToken != "" {
		sunoClient.WithWaker(client.NewRedisWaker(redisClient))
		if !strings.Contains(cfg.Suno.CallbackURL, cfg.Suno.CallbackToken) {
			log.Println("WARNING: SUNO_CALLBACK_TOKEN is set but Suno.CallbackURL does not contain it; Suno callbacks will 404 and polling falls back to the interval")
		}
	}
	audioClient := client.NewAudioClient(&cfg.Audio)

	// Initialize R2 client (optional - continues if not configured)
	var r2Client *client.R2Client
	if cfg.R2.AccessKeyID != "" && cfg.R2.SecretAccessKey != "" {
		var err error
		r2Client, err = client.NewR2Client(&cfg.R2)
		if err != nil {
			log.Printf("Warning: R2 client not initialized: %v", err)
		}
	} else {
		log.Println("Info: R2 storage not configured, using mock storage")
	}

	// storage: interface variable. Assigning r2Client directly to the
	// interface while it is nil sets the "typed nil pointer" trap (the
	// interface is not nil but the pointer inside it is), so we split the
	// assignment explicitly.
	var storage client.StorageClient
	if r2Client != nil {
		storage = r2Client
	}

	// Store verifiers. Each is an interface variable that stays an untyped nil
	// while its store is unconfigured: assigning a nil pointer would set the
	// typed-nil trap (see storage) and defeat the handlers' nil checks.
	var (
		appleVerifier *appstore.Verifier // concrete: the replay worker takes it as is
		appleAPI      credit.AppleStatusAPI
		googlePub     credit.GooglePublisher
		googlePush    handler.PushAuth
	)
	if cfg.AppStore.BundleID != "" {
		appleVerifier = appstore.NewVerifier(appstore.AppleRoots(), cfg.AppStore.BundleID, time.Now)
		if cfg.AppStore.IssuerID != "" && cfg.AppStore.KeyID != "" && cfg.AppStore.PrivateKey != "" {
			appleAPI = appstore.NewAPI(cfg.AppStore, nil)
		} else {
			log.Println("Info: App Store Server API key not configured, Apple subscription resync is off")
		}
	} else {
		log.Println("Info: App Store not configured, Apple purchases answer 503")
	}
	if cfg.GooglePlay.PackageName != "" && cfg.GooglePlay.ServiceAccountJSON != "" {
		// ctx is the process context: the token source keeps using it.
		pub, err := googleplay.NewPublisher(ctx, cfg.GooglePlay, "")
		if err != nil {
			log.Printf("Warning: Google Play publisher not initialized: %v", err)
		} else {
			googlePub = pub
		}
	} else {
		log.Println("Info: Google Play not configured, Google purchases answer 503")
	}
	if googlePub != nil && cfg.GooglePlay.PubSubAudience != "" {
		pv, err := googleplay.NewPushVerifier(ctx, googlePushJWKSURL, cfg.GooglePlay.PubSubAudience, cfg.GooglePlay.PubSubEmail)
		if err != nil {
			log.Printf("Warning: Google Play push verifier not initialized: %v", err)
		} else {
			googlePush = pv
		}
	}
	var appleNotifications handler.NotificationVerifier
	var appleReplay credit.AppleVerifier
	if appleVerifier != nil {
		appleNotifications = appleVerifier
		appleReplay = appleVerifier
	}
	purchases := credit.NewPurchases(creditStore, creditService, appleReplay, appleAPI, googlePub,
		credit.PurchasesConfig{
			PlanCredits:        map[credit.Tier]int{credit.TierPlus: cfg.Credits.PlanPlus, credit.TierPro: cfg.Credits.PlanPro},
			AppleProductPrefix: cfg.AppStore.ProductPrefix,
			PackageName:        cfg.GooglePlay.PackageName,
		}, time.Now)
	campaigns := credit.NewCampaigns(creditStore, time.Now)
	identityServer.OnSignup(campaigns.GrantSignupGift)
	creditWorker := worker.NewCreditWorker(purchases, appleVerifier).WithExpiry(creditStore, campaigns)

	// Initialize services
	lyricsService := service.NewLyricsService(lyricsSelector)
	draftService := service.NewDraftService(draftSource, cfg.Draft.Timeout).
		WithChatOptions(client.ChatOptions{ReasoningEffort: cfg.Draft.ReasoningEffort, MaxTokens: cfg.Draft.MaxTokens})
	renderService := service.NewRenderService(jobStore, asynqClient, storage, &cfg.R2).WithCredits(creditService).WithVocalRanges(jobStore).
		WithAlternate(cfg.Render.AlternateEnabled, cfg.Render.AlternateWindow,
			service.AlternateCosts{Mix: cfg.Credits.Costs.RenderMix, Alternate: cfg.Credits.Costs.RenderAlternate})
	masterService := service.NewMasterService(jobStore, asynqClient, storage, &cfg.R2).WithCredits(creditService)
	exportService := service.NewExportService(storage, audioClient, &cfg.R2)
	uploadService := service.NewUploadService(storage, &cfg.R2)
	var humPreparer client.HumPreparer // stays a nil interface when audio-service is not configured
	if audioClient.IsConfigured() {
		humPreparer = audioClient
	}
	humService := service.NewHumService(storage, &cfg.R2, humPreparer, client.NewOpenAITranscriber(&cfg.OpenAI, &cfg.Hum), cfg.Hum.TranscribeTimeout)
	var importAudio client.ImportAudio // stays a nil interface when audio-service is not configured
	if audioClient.IsConfigured() {
		importAudio = audioClient
	}
	importService := service.NewImportService(service.ImportDeps{
		Cfg: cfg.Import, Repo: jobStore, Storage: storage, Audio: importAudio, Queue: asynqClient, Credits: creditService,
	})
	fileService := service.NewFileService(storage, &cfg.R2)
	wsTicketService := service.NewWSTicketService(redisClient, jobStore)

	// prefixDeleter: interface variable; assigning r2Client directly while
	// it is nil sets the typed-nil trap (see storage).
	var prefixDeleter client.PrefixDeleter
	if r2Client != nil {
		prefixDeleter = r2Client
	}

	// Account deletion: the user record is kept in our own OP.
	accountService := service.NewAccountService(identityServer, prefixDeleter, redisClient, asynqClient, socialStore).
		WithCreditCleaner(creditStore).
		WithJobsCleaner(jobStore)
	accountHandler := handler.NewAccountHandler(accountService)

	// copier: interface variable; assigning r2Client directly while it is
	// nil sets the typed-nil trap (see storage).
	var copier client.Copier
	if r2Client != nil {
		copier = r2Client
	}
	socialHandler := handler.NewSocialHandler(
		social.NewService(socialStore, asynqClient, storage, &cfg.R2).WithCopier(copier))
	socialWorker := worker.NewSocialWorker(socialStore, copier, audioClient, prefixDeleter, deletionmark.NewRedisChecker(redisClient)).
		WithStaleSweep(socialStore, cfg.Social.StalePreparationAfter).
		WithModerationSweep(socialStore)

	// Initialize handlers
	lyricsHandler := handler.NewLyricsHandler(lyricsService, validate).WithCredits(creditService)
	renderHandler := handler.NewRenderHandler(renderService, validate)
	masterHandler := handler.NewMasterHandler(masterService, validate)
	lyricsJobService := service.NewLyricsJobService(jobStore, asynqClient, asynqInspector, lyricsService, validate).WithCredits(creditService)
	lyricsHandler.WithJobs(lyricsJobService)
	jobsHandler := handler.NewJobsHandler(
		service.NewJobCenter(jobStore, renderService, masterService).WithLyrics(lyricsJobService, lyricsJobService).WithImport(importService).WithImportStorage(storage), validate)
	exportHandler := handler.NewExportHandler(exportService, validate)
	uploadHandler := handler.NewUploadHandler(uploadService, validate)
	humHandler := handler.NewHumHandler(humService)
	draftHandler := handler.NewDraftHandler(draftService, validate)
	importHandler := handler.NewImportHandler(importService, cfg.Import.MaxBytes, cfg.Import.MinMs, cfg.Import.MaxMs)
	fileHandler := handler.NewFileHandler(fileService, validate)
	wsTicketHandler := handler.NewWSTicketHandler(wsTicketService, validate)
	creditRoutes := creditRouteHandlers{
		Credits:   handler.NewCreditsHandler(creditService),
		Purchases: handler.NewPurchasesHandler(purchases, validate),
		Webhooks:  handler.NewWebhooksHandler(purchases, appleNotifications, googlePush, asynqClient),
	}
	if cfg.Suno.CallbackToken != "" {
		creditRoutes.Suno = handler.NewSunoWebhookHandler(redisClient, cfg.Suno.CallbackToken)
	}

	// The only path for /api/*: our own OP's RS256 access token. The public
	// key is read in-process; the JWKS endpoint is not fetched over the network.
	apiAuthMiddleware := middleware.NewOPAuthMiddleware(
		cfg.Auth.Issuer, cfg.Auth.ClientID, identityServer.APIPublicKey()).Authenticate()
	rateLimiter := middleware.NewRateLimiter(redisClient, cfg.RateLimit.Cloudflare)

	// Initialize Fiber app
	app := fiber.New(fiber.Config{
		ErrorHandler: customErrorHandler,
		// 60 MB: an import upload may be IMPORT_MAX_BYTES (50 MiB) plus multipart framing.
		BodyLimit: 60 * 1024 * 1024,
	})

	// Global middleware
	app.Use(recover.New())
	isDebug := strings.EqualFold(cfg.Server.LogLevel, "debug")
	logFormat := "[${time}] ${status} - ${latency} ${method} ${path}\n"
	if isDebug {
		// ${reqHeaders} and ${body} are deliberately absent: the first would
		// persist the Authorization header in the log, the second the plain
		// text password of login/registration forms.
		logFormat = "[${time}] ${status} - ${latency} ${method} ${path} ${queryParams}\n"
		log.Println("Debug logging enabled (request headers and bodies are not logged)")
	}
	logFormat = strings.ReplaceAll(logFormat, "${path}", "${maskedPath}")
	app.Use(logger.New(logger.Config{
		Format: logFormat,
		CustomTags: map[string]logger.LogFunc{
			"maskedPath": func(output logger.Buffer, c *fiber.Ctx, _ *logger.Data, _ string) (int, error) {
				return output.WriteString(maskSecretPath(c.Path()))
			},
		},
	}))
	app.Use(cors.New(cors.Config{
		AllowOrigins: "*",
		AllowMethods: "GET,POST,PUT,PATCH,DELETE,OPTIONS",
		AllowHeaders: "Origin,Content-Type,Accept,Authorization",
	}))

	// Base URL - timestamp
	app.Get("/", func(c *fiber.Ctx) error {
		return c.JSON(fiber.Map{
			"timestamp": time.Now().Unix(),
		})
	})

	// Health check
	app.Get("/health", func(c *fiber.Ctx) error {
		// REAL readiness: "identityServer != nil" (i.e. Start returned
		// successfully) is NOT ENOUGH; if the listener crashed later the pod
		// still looked "healthy". Ready() reports whether the listener is
		// serving right now and is also safe for a nil receiver.
		identityReady := identityServer.Ready()

		// Without the OP the service is non-functional: every /api/* request
		// gets 401. Such a pod must stop saying "ok"; otherwise a false
		// health signal hides a silent outage.
		status := "ok"
		if !identityReady {
			status = "degraded"
			c.Status(fiber.StatusServiceUnavailable)
		}

		return c.JSON(fiber.Map{
			"status": status,
			"services": fiber.Map{
				"groq":      groqClient.IsConfigured(),
				"openai":    openaiClient.IsConfigured(),
				"anthropic": anthropicClient.IsConfigured(),
				"suno":      sunoClient.IsConfigured(),
				"r2":        r2Client != nil,
				"audio":     audioClient.IsConfigured(),
				"auth":      identityReady,
			},
		})
	})

	// Swagger UI
	app.Get("/swagger/*", fiberSwagger.HandlerDefault)

	// Discover public preview (no session, spec §4.8). Registered BEFORE the
	// /api auth group: Fiber matches routes in registration order and this
	// endpoint does not continue the chain, so the auth and deleted-user
	// gate never run. The limit is per client IP (X-Real-Ip); the web
	// server shares one, higher limit via X-Web-Key.
	socialHandler.PublicRoutes(app.Group("/api/public"),
		rateLimiter.LimitIP("public", cfg.RateLimit.PublicPerMin, time.Minute,
			cfg.Social.WebKey, cfg.RateLimit.PublicWebPerMin, cfg.RateLimit.PublicWebVisitorPerMin))

	// Admin panel: its own auth chain (admin audience, then the e-mail gate).
	// Registered BEFORE the mobile /api group, whose middleware would
	// otherwise answer these paths first.
	adminRoutes := registerAdminRoutes(app, rateLimiter, cfg.Auth.AdminClientSecret != "",
		middleware.NewAdminAuth(cfg.Auth.Issuer, cfg.Auth.AdminClientID, identityServer.APIPublicKey()),
		middleware.AdminGate(identityServer, cfg.Admin.Emails))
	if adminRoutes != nil {
		admin := credit.NewAdmin(creditStore, creditStore, identity.NewDirectory(creditPool), time.Now)
		handler.NewAdminHandler(campaigns, admin).WithLyricsProvider(lyricsSelector).
			WithModeration(social.NewModeration(socialStore, storage, &cfg.R2)).Routes(adminRoutes)
	}

	// API routes
	api := newAPIRouter(app, creditRoutes, rateLimiter, cfg,
		apiAuthMiddleware, middleware.DeletedUserGate(deletionmark.NewRedisChecker(redisClient)))

	// Lyrics routes
	lyrics := api.Group("/lyrics", rateLimiter.LyricsLimit(cfg.RateLimit.LyricsPerMin))
	lyrics.Post("/generate", lyricsHandler.Generate)
	lyrics.Post("/rewrite", lyricsHandler.Rewrite)
	lyrics.Post("/generate/stream", lyricsHandler.GenerateStream)
	lyrics.Post("/rewrite/stream", lyricsHandler.RewriteStream)
	lyrics.Post("/jobs", lyricsHandler.StartJob)

	// Quick-flow song draft (spec 19 section 5.1): free, no credits.
	api.Post("/songs/draft", rateLimiter.Limit("draft", cfg.RateLimit.DraftPerMin, time.Minute), draftHandler.Create)

	// Jobs of every type (spec 11): catch-up, detail, replay, cancel, retry.
	jobsRead := rateLimiter.Limit("job-read", jobsReadPerMin, time.Minute)
	jobsAct := rateLimiter.Limit("job-action", jobsActPerMin, time.Minute)
	api.Get("/jobs", jobsRead, jobsHandler.List)
	api.Get("/jobs/:id", jobsRead, jobsHandler.Detail)
	api.Get("/jobs/:id/events", jobsRead, jobsHandler.Events)
	api.Post("/jobs/:id/cancel", jobsAct, jobsHandler.Cancel)
	api.Post("/jobs/:id/retry", jobsAct, jobsHandler.Retry)

	// Push token registry (R-JOB-05); one bucket for both routes.
	devicesLimit := rateLimiter.Limit("device", devicesPerMin, time.Minute)
	devicesHandler := handler.NewDevicesHandler(jobStore, validate)
	api.Put("/devices", devicesLimit, devicesHandler.Put)
	api.Delete("/devices/:token", devicesLimit, devicesHandler.Delete)
	vocalRangeLimit := rateLimiter.Limit("vocal-range", 30, time.Minute)
	vocalRangeHandler := handler.NewVocalRangeHandler(jobStore, validate)
	api.Get("/profile/vocal-range", vocalRangeLimit, vocalRangeHandler.Get)
	api.Put("/profile/vocal-range", vocalRangeLimit, vocalRangeHandler.Put)

	// Render routes
	render := api.Group("/render")
	render.Post("/start", rateLimiter.RenderLimit(cfg.RateLimit.RenderPerHour), renderHandler.Start)
	render.Get("/status/:jobId", renderHandler.Status)
	render.Get("/result/:jobId", renderHandler.Result)
	render.Post("/cancel/:jobId", renderHandler.Cancel)
	// First extra version (native 19c): the start shares the render bucket; a refused 409 start gives its slot back.
	render.Get("/alternate/:jobId", jobsRead, renderHandler.QuoteAlternate)
	render.Post("/alternate/:jobId", rateLimiter.RenderAlternateLimit(cfg.RateLimit.RenderPerHour), renderHandler.StartAlternate)

	// Master routes
	master := api.Group("/master", rateLimiter.MasterLimit(cfg.RateLimit.MasterPerHour))
	master.Post("/preview", masterHandler.Preview)
	master.Post("/final", masterHandler.Final)
	master.Get("/status/:jobId", masterHandler.Status)
	master.Get("/result/:jobId", masterHandler.Result)

	// Export routes
	export := api.Group("/export", rateLimiter.ExportLimit(cfg.RateLimit.ExportPerHour))
	export.Post("/mp3", exportHandler.MP3)
	export.Post("/wav", exportHandler.WAV)
	export.Post("/stems", exportHandler.Stems)

	// Upload routes
	upload := api.Group("/upload", rateLimiter.UploadLimit(cfg.RateLimit.UploadPerHour))
	upload.Post("/vocal", uploadHandler.Vocal)
	upload.Delete("/vocal/:takeId", uploadHandler.DeleteVocal)

	// Hum routes (own rate bucket, shared by upload and delete)
	humLimit := rateLimiter.Limit("hum", cfg.RateLimit.HumPerMin, time.Minute)
	api.Post("/hum", humLimit, humHandler.Upload)
	api.Delete("/hum/:humId", humLimit, humHandler.Delete)

	// Bring your own track (own hourly bucket; the retry route shares it)
	importLimit := rateLimiter.Limit("import", cfg.RateLimit.ImportPerHour, time.Hour)
	api.Post("/imports", importLimit, importHandler.Upload)
	api.Post("/imports/:jobId/retry", importLimit, importHandler.Retry)

	// WebSocket ticket: obtained with an authenticated request.
	api.Post("/ws/ticket", rateLimiter.WSTicketLimit(cfg.RateLimit.WSTicketPerMin), wsTicketHandler.Issue)

	api.Post("/ws/ticket/me", rateLimiter.WSTicketLimit(cfg.RateLimit.WSTicketPerMin), wsTicketHandler.IssueUser)

	// Refreshes saved file URLs (the signature expires in 1 hour).
	api.Post("/files/sign", rateLimiter.SignLimit(cfg.RateLimit.SignPerMin), fileHandler.Sign)

	api.Delete("/account", accountHandler.Delete)

	// Discover (social) endpoints. Limits apply only to the relevant
	// endpoints; by contract the comment limit returns 429 RATE_LIMITED.
	socialHandler.Routes(api.Group("/social"), handler.SocialLimits{
		Publication: rateLimiter.Limit("social-publish", cfg.RateLimit.SocialPublicationPerHour, time.Hour),
		Comment: rateLimiter.LimitWithCode("social-comment", cfg.RateLimit.SocialCommentPerMin, time.Minute,
			response.CodeRateLimited, i18n.KeySlowDown),
		Cover: rateLimiter.Limit("social-cover", cfg.RateLimit.SocialCoverPerHour, time.Hour),
		Block: rateLimiter.LimitWithCode("social-block", cfg.RateLimit.SocialBlockPerMin, time.Minute,
			response.CodeRateLimited, i18n.KeySlowDown),
	})

	registerCreditRoutes(api, creditRoutes, rateLimiter, cfg)

	// WebSocket routes
	app.Use("/ws", func(c *fiber.Ctx) error {
		if websocket.IsWebSocketUpgrade(c) {
			return c.Next()
		}
		return fiber.ErrUpgradeRequired
	})

	// The ticket is consumed before the upgrade; 401 if there is no ticket or it belongs to another job.
	app.Get("/ws/jobs/:jobId", wsTicketHandler.Gate, websocket.New(func(c *websocket.Conn) {
		jobID := c.Params("jobId")
		hub.HandleConnection(c, jobID)
	}))

	app.Get("/ws/me", wsTicketHandler.GateUser, websocket.New(func(c *websocket.Conn) {
		userID, _ := c.Locals("userId").(string)
		userStreams.Handle(c, userID)
	}))

	// Start Asynq worker server
	go startWorkerServer(cfg, redisClient, jobStore, renderService, masterService, sunoClient, audioClient, storage, hub, accountService, socialWorker, creditWorker, creditService, lyricsService, lyricsJobService, importService)

	// The import server is only started when imports are fully configured;
	// jobs left queued by a turned-off flag are failed by import:sweep-stale.
	var importSrv *asynq.Server
	if importService.Available() {
		importSrv = startImportWorkerServer(cfg, redisClient, jobStore, storage, audioClient, importService, creditService)
	}

	// Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	shutdownDone := make(chan struct{})
	go func() {
		<-quit
		log.Println("Shutting down server...")
		if err := app.ShutdownWithTimeout(10 * time.Second); err != nil {
			log.Printf("Server shutdown error: %v", err)
		}
		// Gracefully stop the import server so an in-flight separation is
		// requeued instead of lost (Shutdown waits, then requeues active tasks).
		if importSrv != nil {
			importSrv.Shutdown()
		}
		close(shutdownDone)
	}()

	// Start server
	addr := ":" + cfg.Server.Port
	log.Printf("Server starting on %s", addr)
	if err := app.Listen(addr); err != nil {
		log.Fatalf("Server error: %v", err)
	}
	<-shutdownDone
}

// newPushWorker builds the push worker. The FCM sender exists only when
// PUSH_ENABLED is true and the credentials are valid; otherwise the worker
// drops its tasks.
func newPushWorker(cfg *config.Config, repo worker.PushRepo, spender credit.Spender) *worker.PushWorker {
	var sender push.Sender
	enabled := cfg.Push.Enabled
	switch {
	case !enabled:
	case cfg.Push.FirebaseCredentials == "":
		log.Println("Push: PUSH_ENABLED is true but PUSH_FIREBASE_CREDENTIALS is empty, push is off")
		enabled = false
	default:
		f, err := push.NewFCM([]byte(cfg.Push.FirebaseCredentials), nil)
		if err != nil {
			log.Printf("Push: credentials rejected, push is off: %v", err)
			enabled = false
		} else {
			sender = f
			log.Printf("Push: FCM enabled for project %s", cfg.Push.ProjectID)
		}
	}
	return worker.NewPushWorker(repo, sender, spender.Enforced, enabled)
}

// asynqQueues is the queue weight map. A lyrics job holds a slot for up to
// minutes, renders mostly wait on Suno, hence the concurrency of 20.
func asynqQueues() map[string]int {
	return map[string]int{
		"render":      6,
		"master":      4,
		"social":      2,
		"maintenance": 1,
		"credit":      3,
		"lyrics":      8,
		"push":        5,
	}
}

func asynqLogLevelFor(cfg *config.Config) asynq.LogLevel {
	switch {
	case strings.EqualFold(cfg.Server.LogLevel, "debug"):
		return asynq.DebugLevel
	case strings.EqualFold(cfg.Server.LogLevel, "warn"):
		return asynq.WarnLevel
	case strings.EqualFold(cfg.Server.LogLevel, "error"):
		return asynq.ErrorLevel
	}
	return asynq.InfoLevel
}

// startImportWorkerServer runs the dedicated asynq server of the import
// queue. It is separate from the main server so a long separation never
// blocks the other queues and waiting imports stay queued. It uses Start, not
// Run, so main stops it with Shutdown after the HTTP server on SIGTERM.
// It returns nil when the server could not start.
func startImportWorkerServer(
	cfg *config.Config,
	redisClient *redis.Client,
	jobStore *jobs.PostgresStore,
	storage client.StorageClient,
	audioClient *client.AudioClient,
	importService *service.ImportService,
	creditSpender credit.Spender,
) *asynq.Server {
	concurrency := cfg.Import.Concurrency
	if concurrency < 1 {
		concurrency = 1
	}
	srv := asynq.NewServer(
		asynq.RedisClientOpt{
			Addr:     cfg.Redis.Addr,
			Password: cfg.Redis.Password,
			DB:       cfg.Redis.DB,
		},
		asynq.Config{
			Concurrency: concurrency,
			Queues:      map[string]int{service.ImportQueue: 1},
			LogLevel:    asynqLogLevelFor(cfg),
		},
	)
	// A nil transcriber interface (not a typed nil) when OpenAI is not set.
	var transcriber client.TimedTranscriber
	if t := client.NewOpenAITranscriber(&cfg.OpenAI, &cfg.Hum); t.IsConfigured() {
		transcriber = t
	}
	w := worker.NewImportWorker(worker.ImportWorkerDeps{
		Repo: jobStore, Storage: storage, Separator: client.NewSeparationClient(&cfg.Import), Audio: audioClient,
		Transcriber: transcriber, Credits: creditSpender,
		Deletion:          deletionmark.NewRedisChecker(redisClient),
		ScheduleCleanup:   importService.ScheduleSourceCleanup,
		TranscribeTimeout: cfg.Import.TranscribeTimeout,
	})
	mux := asynq.NewServeMux()
	mux.HandleFunc(service.TaskTypeImport, w.ProcessTask)
	if err := srv.Start(mux); err != nil {
		log.Printf("Asynq import worker error: %v", err)
		return nil
	}
	return srv
}

func startWorkerServer(
	cfg *config.Config,
	redisClient *redis.Client,
	jobStore *jobs.PostgresStore,
	renderService *service.RenderService,
	masterService *service.MasterService,
	sunoClient *client.SunoClient,
	audioClient *client.AudioClient,
	storage client.StorageClient,
	hub *ws.Hub,
	accountService *service.AccountService,
	socialWorker *worker.SocialWorker,
	creditWorker *worker.CreditWorker,
	creditSpender credit.Spender,
	lyricsGenerator service.LyricsGenerator,
	lyricsJobs *service.LyricsJobService,
	importService *service.ImportService,
) {
	asynqLogLevel := asynqLogLevelFor(cfg)

	srv := asynq.NewServer(
		asynq.RedisClientOpt{
			Addr:     cfg.Redis.Addr,
			Password: cfg.Redis.Password,
			DB:       cfg.Redis.DB,
		},
		asynq.Config{
			Concurrency: 20,
			Queues:      asynqQueues(),
			LogLevel:    asynqLogLevel,
		},
	)

	// Create workers with external clients
	// Workers check the job owner's deleted mark before the paid Suno call
	// and before every R2 write.
	deletionChecker := deletionmark.NewRedisChecker(redisClient)
	renderWorker := worker.NewRenderWorker(renderService, sunoClient, storage, hub, deletionChecker).WithCredits(creditSpender)
	renderWorker.WithCoverWeights(worker.CoverWeights{
		AudioFaithful: cfg.Hum.AudioWeightFaithful,
		AudioFree:     cfg.Hum.AudioWeightFree,
		StyleFaithful: cfg.Hum.StyleWeightFaithful,
		StyleFree:     cfg.Hum.StyleWeightFree,
	})
	if cfg.Suno.CallbackToken != "" {
		renderWorker.WithPollInterval(30 * time.Second)
	}
	if audioClient.IsConfigured() {
		// The vocal analysis (note strip, key shift) needs audio-service; without it it is skipped.
		renderWorker.WithGuideAudio(audioClient)
	}
	masterWorker := worker.NewMasterWorker(jobStore, audioClient, storage, masterService, hub, &cfg.R2, deletionChecker).WithCredits(creditSpender)

	mux := asynq.NewServeMux()
	mux.HandleFunc(service.TaskTypeLyrics, worker.NewLyricsWorker(jobStore, lyricsGenerator, creditSpender).ProcessTask)
	mux.HandleFunc(worker.TaskTypePush, newPushWorker(cfg, jobStore, creditSpender).ProcessTask)
	jobsWorker := worker.NewJobsWorker(jobStore, lyricsJobs).WithImportStale(importService)
	mux.HandleFunc(worker.TaskTypeJobsSweep, jobsWorker.Sweep)
	mux.HandleFunc(worker.TaskTypeLyricsStale, jobsWorker.FailStaleLyrics)
	mux.HandleFunc(worker.TaskTypeImportStale, jobsWorker.FailStaleImports)
	mux.HandleFunc(jobs.TaskTypeRedisImport, jobs.NewRedisImportHandler(redisClient, jobStore))
	mux.HandleFunc(service.TaskTypeRender, renderWorker.ProcessTask)
	mux.HandleFunc(service.TaskTypeMaster, masterWorker.ProcessTask)
	mux.HandleFunc(service.TaskTypeAccountCleanup, worker.NewAccountWorker(accountService).ProcessTask)
	mux.HandleFunc(service.TaskTypeImportSourceCleanup, worker.NewImportCleanupWorker(jobStore, storage, cfg.Import.SourceRetention).ProcessTask)
	mux.HandleFunc(social.TaskTypePrepare, socialWorker.Prepare)
	mux.HandleFunc(social.TaskTypeDeleteFiles, socialWorker.DeleteFiles)
	mux.HandleFunc(social.TaskTypeSweepStale, socialWorker.SweepStale)
	mux.HandleFunc(social.TaskTypeModerationSweep, socialWorker.SweepModeration)
	mux.HandleFunc(credit.TaskTypeNotification, creditWorker.ProcessNotification)
	mux.HandleFunc(credit.TaskTypeRefill, creditWorker.ProcessRefill)
	mux.HandleFunc(credit.TaskTypeExpire, creditWorker.ProcessExpire)

	scheduler, err := startScheduler(cfg)
	if err != nil {
		log.Printf("Scheduler could not start: %v", err)
	}
	if scheduler != nil {
		defer scheduler.Shutdown()
	}

	if err := srv.Run(mux); err != nil {
		log.Printf("Asynq worker error: %v", err)
	}
}

// scheduleEntry is one periodic task of the scheduler.
type scheduleEntry struct {
	spec string
	task *asynq.Task
	opts []asynq.Option
}

// scheduleEntries lists the periodic tasks cfg enables. Every API replica runs
// a scheduler; Unique keeps them from piling up duplicate jobs (both tasks are
// idempotent, so an occasional duplicate is harmless). The lock is a little
// shorter than the interval so a replica's own next tick is never swallowed by
// its previous one. An interval <= 0 disables that entry.
func scheduleEntries(cfg *config.Config) []scheduleEntry {
	var entries []scheduleEntry
	add := func(interval time.Duration, taskType, queue string) {
		entries = append(entries, scheduleEntry{
			spec: "@every " + interval.String(),
			task: asynq.NewTask(taskType, nil),
			opts: []asynq.Option{
				asynq.Queue(queue),
				asynq.MaxRetry(0),
				asynq.Unique(interval - interval/10),
			},
		})
	}
	if iv := cfg.Social.StaleSweepInterval; iv > 0 {
		add(iv, social.TaskTypeSweepStale, social.QueueSocial)
	} else {
		log.Println("Stale sweep scheduler disabled (social stale_sweep_interval <= 0)")
	}
	if iv := cfg.Social.ModerationSweepInterval; iv > 0 {
		add(iv, social.TaskTypeModerationSweep, worker.QueueMaintenance)
	} else {
		log.Println("Moderation sweep scheduler disabled (social moderation_sweep_interval <= 0)")
	}
	if iv := cfg.Jobs.SweepInterval; iv > 0 {
		add(iv, worker.TaskTypeJobsSweep, worker.QueueMaintenance)
	} else {
		log.Println("Jobs sweep scheduler disabled (jobs.sweep_interval <= 0)")
	}
	if iv := cfg.Jobs.StaleSweepInterval; iv > 0 {
		add(iv, worker.TaskTypeLyricsStale, worker.QueueMaintenance)
	} else {
		log.Println("Lyrics stale sweep scheduler disabled (jobs.stale_sweep_interval <= 0)")
	}
	if iv := cfg.Import.StaleSweepInterval; iv > 0 {
		add(iv, worker.TaskTypeImportStale, worker.QueueMaintenance)
	} else {
		log.Println("Import stale sweep scheduler disabled (import.stale_sweep_interval <= 0)")
	}
	if iv := cfg.Credits.RefillInterval; iv > 0 {
		add(iv, credit.TaskTypeRefill, credit.QueueCredit)
	} else {
		log.Println("Credit refill scheduler disabled (credits.refill_interval <= 0)")
	}
	if iv := cfg.Credits.ExpireInterval; iv > 0 {
		add(iv, credit.TaskTypeExpire, credit.QueueCredit)
	} else {
		log.Println("Credit expiry scheduler disabled (credits.expire_interval <= 0)")
	}
	return entries
}

// startScheduler starts the periodic social:sweep-stale and credit:refill
// schedules. It returns nil when both are disabled.
func startScheduler(cfg *config.Config) (*asynq.Scheduler, error) {
	entries := scheduleEntries(cfg)
	if len(entries) == 0 {
		return nil, nil
	}
	scheduler := asynq.NewScheduler(asynq.RedisClientOpt{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.DB,
	}, nil)
	for _, e := range entries {
		if _, err := scheduler.Register(e.spec, e.task, e.opts...); err != nil {
			return nil, err
		}
	}
	if err := scheduler.Start(); err != nil {
		return nil, err
	}
	return scheduler, nil
}

// googlePushJWKSURL is where Google publishes the keys that sign Pub/Sub push
// tokens.
const googlePushJWKSURL = "https://www.googleapis.com/oauth2/v3/certs"

// creditSettings converts the config into the credit service settings
// (config never imports internal/credit).
func creditSettings(cfg *config.Config) credit.Settings {
	c := cfg.Credits
	return credit.Settings{
		Enforce:     c.Enforce,
		PlanCredits: map[credit.Tier]int{credit.TierPlus: c.PlanPlus, credit.TierPro: c.PlanPro},
		RefundGrace: c.RefundGrace,
		Costs: credit.Costs{
			RenderMix:       c.Costs.RenderMix,
			RenderFocus:     c.Costs.RenderFocus,
			RenderStems:     c.Costs.RenderStems,
			RenderAlternate: c.Costs.RenderAlternate,
			LyricsGenerate:  c.Costs.LyricsGenerate,
			LyricsRewrite:   c.Costs.LyricsRewrite,
			Master:          c.Costs.Master,
			Import:          c.Costs.Import,
		},
	}
}

// creditRouteHandlers are the handlers of the credit routes.
type creditRouteHandlers struct {
	Credits   *handler.CreditsHandler
	Purchases *handler.PurchasesHandler
	Webhooks  *handler.WebhooksHandler
	Suno      *handler.SunoWebhookHandler // nil: no Suno callback route
}

// newAPIRouter registers the store webhooks and then creates the
// authenticated /api group with authChain. The order is the point: Fiber
// matches in registration order, so webhooks registered after the group would
// be answered 401. main and the route tests both go through here.
func newAPIRouter(app *fiber.App, h creditRouteHandlers, rl *middleware.RateLimiter, cfg *config.Config, authChain ...fiber.Handler) fiber.Router {
	registerWebhookRoutes(app, h, rl, cfg)
	return app.Group("/api", authChain...)
}

// secretPathPrefixes are route prefixes whose next segment is a secret (the
// Suno callback token, a device push token).
var secretPathPrefixes = []string{"/api/webhooks/suno/", "/api/devices/"}

// maskSecretPath replaces the secret segment of a request path with ***, so
// the access log never persists the Suno callback token or a device token.
func maskSecretPath(path string) string {
	for _, p := range secretPathPrefixes {
		if strings.HasPrefix(path, p) {
			rest := path[len(p):]
			if i := strings.IndexByte(rest, '/'); i >= 0 {
				return p + "***" + rest[i:]
			}
			return p + "***"
		}
	}
	return path
}

// registerWebhookRoutes binds the store webhooks. It must run before the
// authenticated /api group is created: Fiber matches in registration order,
// and a store POST carries no Bearer token.
func registerWebhookRoutes(app *fiber.App, h creditRouteHandlers, rl *middleware.RateLimiter, cfg *config.Config) {
	webhooks := app.Group("/api/webhooks",
		rl.LimitIP("webhook", cfg.RateLimit.WebhooksPerMin, time.Minute, "", 0, 0))
	webhooks.Post("/appstore", h.Webhooks.AppStore)
	webhooks.Post("/googleplay", h.Webhooks.GooglePlay)
	if h.Suno != nil {
		// Wake-only callback, secret path token. Both limits apply: the
		// /api/webhooks group limiter (the route falls under that prefix) and
		// the dedicated suno-geri bucket.
		app.Post("/api/webhooks/suno/:token",
			rl.LimitIP("suno-callback", cfg.RateLimit.WebhooksPerMin, time.Minute, "", 0, 0), h.Suno.Handle)
	}
}

// adminPerMin is the per-admin request limit of /api/admin.
const adminPerMin = 120

// Per-user limits of the jobs endpoints (contract: 60 reads, 30 actions per minute).
const (
	jobsReadPerMin = 60
	jobsActPerMin  = 30
	devicesPerMin  = 30
)

// registerAdminRoutes binds /api/admin. Without the admin-web client secret
// the panel is off and every /api/admin path answers 404. The chain is
// token (admin audience) -> rate limit per admin -> e-mail gate.
func registerAdminRoutes(app *fiber.App, rl *middleware.RateLimiter, enabled bool, auth, gate fiber.Handler) fiber.Router {
	if !enabled {
		app.Use("/api/admin", func(c *fiber.Ctx) error { return fiber.ErrNotFound })
		return nil
	}
	admin := app.Group("/api/admin", auth, rl.Limit("admin", adminPerMin, time.Minute), gate)
	admin.Get("/me", func(c *fiber.Ctx) error {
		return response.OK(c, fiber.Map{"email": middleware.GetAdminEmail(c)})
	})
	return admin
}

// registerCreditRoutes binds the authenticated credit and purchase routes on
// the /api group.
func registerCreditRoutes(api fiber.Router, h creditRouteHandlers, rl *middleware.RateLimiter, cfg *config.Config) {
	api.Get("/credits", h.Credits.Get)
	api.Get("/credits/history", h.Credits.History)

	purchases := api.Group("/purchases", rl.Limit("purchase", cfg.RateLimit.PurchasesPerMin, time.Minute))
	purchases.Post("/apple", h.Purchases.Apple)
	purchases.Post("/google", h.Purchases.Google)
}

// customErrorHandler answers errors that reach Fiber (unknown routes,
// oversized bodies, panics caught by recover) in the shared error shape
// with code SERVICE_ERROR and a localized message chosen by status.
func customErrorHandler(c *fiber.Ctx, err error) error {
	code, msg := errorStatusKey(err)
	return response.Error(c, code, response.CodeServiceError, msg, nil)
}

// errorStatusKey maps an error that reached Fiber to its HTTP status and
// message key. Non-Fiber errors are an internal error (500).
func errorStatusKey(err error) (int, i18n.Key) {
	var e *fiber.Error
	if !errors.As(err, &e) {
		return fiber.StatusInternalServerError, i18n.KeyInternal
	}
	switch e.Code {
	case fiber.StatusNotFound:
		return e.Code, i18n.KeyRouteNotFound
	case fiber.StatusMethodNotAllowed:
		return e.Code, i18n.KeyMethodNotAllowed
	case fiber.StatusRequestEntityTooLarge:
		return e.Code, i18n.KeyBodyTooLarge
	case fiber.StatusUpgradeRequired:
		return e.Code, i18n.KeyUpgradeRequired
	default:
		return e.Code, i18n.KeyRequestFailed
	}
}
