package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"vetapp-backend/internal/config"
	"vetapp-backend/internal/database"
	"vetapp-backend/internal/database/migrations"
	"vetapp-backend/internal/handlers"
	"vetapp-backend/internal/router"
	"vetapp-backend/internal/services"
)

// @title VetApp API
// @version 1.0
// @description Veterinary clinic management API
// @host localhost:8080
// @BasePath /api
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
func main() {
	// Configure structured logging: JSON in production, text in dev
	var handler slog.Handler
	if os.Getenv("RAILWAY_ENVIRONMENT") != "" || os.Getenv("ENV") == "production" {
		handler = slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
	} else {
		handler = slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug})
	}
	slog.SetDefault(slog.New(handler))

	// Load configuration from environment / .env file
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	// Connect to database
	db, err := database.Connect(cfg)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}

	migrateOnly := len(os.Args) == 2 && os.Args[1] == "migrate"
	if migrateOnly || os.Getenv("DB_RUN_MIGRATIONS") != "false" {
		if err := migrations.Run(db); err != nil {
			slog.Error("failed to run migrations", "error", err)
			os.Exit(1)
		}
	}
	if migrateOnly {
		return
	}

	// Initialize services
	authService := services.NewAuthService(cfg)
	smsService := services.NewSMSService(cfg)
	// EmailService degrades gracefully when RESEND_API_KEY is unset —
	// the SendEmailVerification handler returns status="pending"
	// rather than 5xx so the mobile UI shows the friendly fallback.
	emailService := services.NewEmailService(cfg)
	ipayService := services.NewIPayService(cfg)
	bogService := services.NewBOGService(cfg)
	storageService := services.NewStorageService(cfg)
	services.StartFileDeletionWorker(context.Background(), db, storageService)

	// Setup router with all routes
	// Daily SMS reminders — only when SMS_DAILY_AT is set (see handlers).
	handlers.StartSMSScheduler(context.Background(), db, smsService, os.Getenv("SMS_DAILY_AT"))

	services.StartSecurityStateCleanup(context.Background(), db)
	r := router.Setup(db, authService, smsService, emailService, ipayService, bogService, storageService, cfg.PaymentProvider, cfg.BaseURL, cfg.EmailVerifyBaseURL)

	// Start server
	addr := ":" + cfg.Port
	slog.Info("server starting", "addr", addr)
	server := &http.Server{
		Addr: addr, Handler: r,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second,
	}
	if err := server.ListenAndServe(); err != nil {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
}
