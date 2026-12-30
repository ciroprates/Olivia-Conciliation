package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"

	"olivia-conciliation/backend/config"
	"olivia-conciliation/backend/handlers"
	"olivia-conciliation/backend/mcpserver"
	"olivia-conciliation/backend/service"
	"olivia-conciliation/backend/sheets"

	"github.com/joho/godotenv"
)

func main() {
	// Load .env if present, without failing when missing.
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		log.Printf("warning: failed to load .env: %v", err)
	}

	requiredEnvVars := []string{
		"SHEET_SPREADSHEET_ID",
		"ADMIN_USER",
		"ADMIN_PASS",
		"JWT_SECRET",
		"SHEET_ES",
		"SHEET_DIF",
		"SHEET_REJ",
		"SHEET_HOM",
	}

	missingEnvVars := collectMissingEnvVars(requiredEnvVars)
	if len(missingEnvVars) > 0 {
		log.Printf("missing or empty required env vars: %s", strings.Join(missingEnvVars, ", "))
		log.Fatal("startup aborted due to missing required env vars")
	}

	cfg := config.FromEnv()

	// Init Sheets Client
	client, err := sheets.NewClient(context.Background(), cfg.SpreadsheetID, cfg.SheetES, cfg.SheetREJ)
	if err != nil {
		log.Fatalf("Failed to create sheets client: %v", err)
	}

	// Init Service
	svc := service.NewLogic(client, cfg)

	// Init Handlers
	h := handlers.NewHandler(svc, cfg)

	mux := http.NewServeMux()

	// Public Routes
	// Use path-based patterns for broader compatibility across deployments.
	mux.HandleFunc("/api/login", h.Login)
	mux.HandleFunc("/api/logout", h.Logout)
	mux.HandleFunc("/api/auth/verify", h.Verify)

	// Protected Routes
	protectedMux := http.NewServeMux()
	protectedMux.HandleFunc("/api/conciliations", h.GetConciliations)
	protectedMux.HandleFunc("/api/dif/non-recurring", h.ListNonRecurringDif)
	protectedMux.HandleFunc("/api/dif/non-recurring/move-all-to-es", h.MoveAllNonRecurringDifToES)

	protectedMux.HandleFunc("/api/conciliations/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasSuffix(path, "/accept") && r.Method == "POST" {
			h.AcceptConciliation(w, r)
			return
		}
		if strings.HasSuffix(path, "/reject") && r.Method == "POST" {
			h.RejectConciliation(w, r)
			return
		}
		if r.Method == "GET" {
			h.GetConciliationDetails(w, r)
			return
		}
		http.NotFound(w, r)
	})

	protectedMux.HandleFunc("/api/dif/non-recurring/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if strings.HasSuffix(path, "/move-to-es") && r.Method == "POST" {
			h.MoveNonRecurringDifToES(w, r)
			return
		}
		if strings.HasSuffix(path, "/move-to-rej") && r.Method == "POST" {
			h.MoveNonRecurringDifToREJ(w, r)
			return
		}
		if strings.HasSuffix(path, "/category") && r.Method == "PATCH" {
			h.UpdateNonRecurringDifCategory(w, r)
			return
		}
		if strings.HasSuffix(path, "/date") && r.Method == "PATCH" {
			h.UpdateNonRecurringDifDate(w, r)
			return
		}
		http.NotFound(w, r)
	})

	// Mount protected routes with AuthMiddleware
	mux.Handle("/api/", h.AuthMiddleware(protectedMux))

	// Servidor MCP (#74): leitura por padrão; Processamento e escrita da
	// Fase 2 só com opt-in por ambiente. Autenticação própria por
	// X-Internal-Api-Key (não o JWT de browser); sem INTERNAL_API_KEY o
	// endpoint responde 503. Não expor no nginx: só rede Docker.
	mcp := mcpserver.New(svc, map[string]string{
		"HOM": cfg.SheetHOM, "DIF": cfg.SheetDIF, "ES": cfg.SheetES, "REJ": cfg.SheetREJ,
	}).WithProcessamento(mcpserver.ProcessamentoFromConfig(cfg)).
		WithEscrita(mcpserver.EscritaFromConfig(cfg, svc))
	mux.Handle("/mcp", mcp.HTTPHandler(cfg.InternalAPIKey))

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("Server listening on port %s", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}

func collectMissingEnvVars(names []string) []string {
	missing := make([]string, 0)
	seen := make(map[string]struct{}, len(names))

	for _, name := range names {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}

		value, exists := os.LookupEnv(name)
		if !exists || strings.TrimSpace(value) == "" {
			missing = append(missing, name)
		}
	}

	slices.Sort(missing)
	return missing
}
