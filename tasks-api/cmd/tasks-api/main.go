// Command tasks-api es el backend de SpeedyTasks.
package main

import (
	"fmt"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speedygo-app2/tasks-api/internal/auth"
	"github.com/speedygo-app2/tasks-api/internal/config"
	"github.com/speedygo-app2/tasks-api/internal/controller"
	httphandler "github.com/speedygo-app2/tasks-api/internal/handler/http"
	"github.com/speedygo-app2/tasks-api/internal/repository/postgres"
)

const serviceName = "tasks-api"

// version puede fijarse con -ldflags "-X main.version=...".
var version = "0.1.0"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})).
		With("service", serviceName)
	if err := run(log); err != nil {
		log.Error("tasks-api terminó con error", "error", err.Error())
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	// En local se puede usar un archivo .env; las variables del sistema siempre tienen prioridad.
	if err := config.LoadDotEnv(".env"); err != nil {
		return fmt.Errorf("no se pudo leer .env: %w", err)
	}
	cfg, probs := config.Load(os.Getenv)
	if len(probs) > 0 {
		for _, p := range probs {
			// Solo el NOMBRE de la variable y el motivo; nunca el valor.
			log.Error("configuración inválida", "variable", p.Var, "motivo", p.Reason)
		}
		return errors.New("configuración inválida")
	}
	log = log.With("env", cfg.Env)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return errors.New("DATABASE_URL no válida")
	}
	poolCfg.MaxConns = 20
	poolCfg.MaxConnIdleTime = 5 * time.Minute
	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(startCtx, poolCfg)
	if err != nil {
		return errors.New("no se pudo crear el pool de base de datos")
	}
	defer pool.Close()
	if err := pool.Ping(startCtx); err != nil {
		return errors.New("la base de datos no responde")
	}
	if cfg.MigrateOnStart {
		applied, err := postgres.Migrate(startCtx, pool)
		if err != nil {
			return err
		}
		log.Info("migraciones aplicadas", "nuevas", applied)
	}

	var google controller.Google
	if cfg.GoogleConfigured() {
		google = auth.NewGoogleClient(cfg.GoogleClientID, cfg.GoogleClientSecret, cfg.GoogleRedirectURL)
	}
	svc := controller.New(postgres.New(pool), google, controller.Config{
		AccessSecret:    cfg.AccessTokenSecret,
		AccessTTL:       cfg.AccessTokenTTL,
		RefreshTTL:      cfg.RefreshTokenTTL,
		SessionMaxAge:   cfg.SessionMaxAge,
		AllowedDomains:  cfg.AllowedEmailDomains,
		PublicWebURL:    cfg.PublicWebURL,
		DevLoginEnabled: cfg.DevLoginEnabled,
	}, log)
	handler := httphandler.New(svc, log, httphandler.Options{
		CookiePath:   cfg.CookiePath,
		CookieSecure: cfg.CookieSecure,
		RefreshTTL:   cfg.RefreshTokenTTL,
		Swagger:      cfg.SwaggerEnabled(),
		Version:      version,
	})

	srv := &http.Server{
		Addr:              ":" + strconv.Itoa(cfg.Port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	log.Info("tasks-api iniciado",
		"version", version, "port", cfg.Port, "swagger", cfg.SwaggerEnabled(),
		"google_configured", cfg.GoogleConfigured(), "dev_login", cfg.DevLoginEnabled)

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	log.Info("señal recibida, cerrando")
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	log.Info("tasks-api detenido")
	return nil
}
