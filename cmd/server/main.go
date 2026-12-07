package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/siygle/agentgate/internal/blobstore"
	"github.com/siygle/agentgate/internal/cleanup"
	"github.com/siygle/agentgate/internal/db"
	"github.com/siygle/agentgate/internal/server"
	"github.com/siygle/agentgate/web"
)

func main() {
	port := flag.Int("port", envOrDefaultInt("PORT", 8080), "HTTP port")
	dbPath := flag.String("db", envOrDefault("DATABASE_PATH", "./agentgate.db"), "SQLite database path")
	baseURL := flag.String("base-url", envOrDefault("BASE_URL", "http://localhost:8080"), "Public base URL")
	blobDir := flag.String("blob-dir", envOrDefault("AGENTGATE_BLOB_DIR", ""), "Directory for external encrypted blob storage (empty = store blobs inline in the DB)")
	flag.Parse()

	// Open database.
	database, err := db.Open(*dbPath)
	if err != nil {
		log.Fatalf("failed to open database: %v", err)
	}
	defer database.Close()

	// Optional filesystem blob store (empty dir = inline storage).
	blobs, err := blobstore.New(*blobDir)
	if err != nil {
		log.Fatalf("failed to init blob store: %v", err)
	}
	if blobs.Enabled() {
		log.Printf("blob storage: filesystem (%s)", *blobDir)
	}

	// Prepare embedded filesystem.
	staticFS, err := fs.Sub(web.StaticFS, "static")
	if err != nil {
		log.Fatalf("failed to create static sub-FS: %v", err)
	}

	// Owner dashboard config. Accepts AGENTGATE_SESSION_SECRET / AGENTGATE_OWNER_KEY
	// and falls back to SESSION_SECRET / OWNER_KEY (Cloudflare Worker naming) so
	// deployments never trip over prefix mismatches. Empty secret disables /admin.
	sessionSecret := envFirst("AGENTGATE_SESSION_SECRET", "SESSION_SECRET")
	ownerKey := envFirst("AGENTGATE_OWNER_KEY", "OWNER_KEY")
	sessionTTLSec := envFirstInt("AGENTGATE_SESSION_TTL", "SESSION_TTL")

	adminCfg := server.AdminConfig{
		SessionSecret: sessionSecret,
		SessionTTL:    time.Duration(sessionTTLSec) * time.Second,
		OwnerKey:      ownerKey,
		SecureCookies: strings.HasPrefix(*baseURL, "https://"),
		CFAccess: server.CFAccessConfig{
			Enabled:    os.Getenv("AGENTGATE_CF_ACCESS_ENABLED") == "true",
			TeamDomain: envFirst("AGENTGATE_CF_ACCESS_TEAM_DOMAIN", "CF_ACCESS_TEAM_DOMAIN"),
			AUD:        envFirst("AGENTGATE_CF_ACCESS_AUD", "CF_ACCESS_AUD"),
			Emails:     splitCSV(envFirst("AGENTGATE_CF_ACCESS_EMAILS", "CF_ACCESS_EMAILS")),
		},
	}
	if adminCfg.SessionSecret == "" {
		log.Printf("admin dashboard: disabled (session_secret=empty, owner_key_set=%v — set AGENTGATE_SESSION_SECRET or SESSION_SECRET)", adminCfg.OwnerKey != "")
	} else {
		log.Printf("admin dashboard: enabled at /admin (owner_key_set=%v, cf_access=%v)", adminCfg.OwnerKey != "", adminCfg.CFAccess.Enabled)
	}

	// Create server.
	srv := server.New(database, *baseURL, staticFS, blobs, adminCfg)

	// Start cleanup goroutine.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cleanup.Start(ctx, database, blobs, 1*time.Hour)

	// Start HTTP server.
	addr := fmt.Sprintf(":%d", *port)
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// Graceful shutdown on SIGINT/SIGTERM.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		sig := <-sigCh
		log.Printf("received signal %v, shutting down...", sig)
		cancel()

		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()

		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("HTTP server shutdown error: %v", err)
		}
	}()

	log.Printf("starting server on %s (base URL: %s)", addr, *baseURL)
	if err := httpServer.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatalf("HTTP server error: %v", err)
	}
	log.Println("server stopped")
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envFirst(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func envFirstInt(keys ...string) int {
	for _, k := range keys {
		if n := envOrDefaultInt(k, 0); n > 0 {
			return n
		}
	}
	return 0
}

// splitCSV parses a comma-separated env var into trimmed, non-empty entries.
func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envOrDefaultInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
		return fallback
	}
	return n
}
