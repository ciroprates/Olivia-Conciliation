package config

import (
	"os"
	"strings"
)

// Config holds all configuration read from environment variables at startup.
type Config struct {
	SpreadsheetID string
	SheetES       string
	SheetDIF      string
	SheetREJ      string
	SheetHOM      string
	AdminUser     string
	AdminPass     string
	JWTSecret     string
	AppOrigin     string
	CookieDomain  string
	CookieSecure  bool
	// InternalAPIKey autentica o servidor MCP HTTP (X-Internal-Api-Key, #74).
	// Vazia = endpoint MCP HTTP desligado.
	InternalAPIKey string
	// Processamento via MCP (#74): opt-in, fora da Fase 1 somente-leitura.
	MCPEnableProcessamento bool
	// Escrita via MCP (#74 Fase 2): opt-in; desligada, o servidor MCP é
	// somente-leitura e as tools de escrita nem são registradas.
	MCPEnableEscrita bool
	OliviaAPIURL     string
	MCPAuditLog      string
}

func FromEnv() Config {
	return Config{
		SpreadsheetID:          os.Getenv("SHEET_SPREADSHEET_ID"),
		SheetES:                os.Getenv("SHEET_ES"),
		SheetDIF:               os.Getenv("SHEET_DIF"),
		SheetREJ:               os.Getenv("SHEET_REJ"),
		SheetHOM:               os.Getenv("SHEET_HOM"),
		AdminUser:              os.Getenv("ADMIN_USER"),
		AdminPass:              os.Getenv("ADMIN_PASS"),
		JWTSecret:              os.Getenv("JWT_SECRET"),
		AppOrigin:              os.Getenv("APP_ORIGIN"),
		CookieDomain:           os.Getenv("COOKIE_DOMAIN"),
		CookieSecure:           strings.ToLower(strings.TrimSpace(os.Getenv("COOKIE_SECURE"))) != "false",
		InternalAPIKey:         os.Getenv("INTERNAL_API_KEY"),
		MCPEnableProcessamento: strings.ToLower(strings.TrimSpace(os.Getenv("MCP_ENABLE_PROCESSAMENTO"))) == "true",
		MCPEnableEscrita:       strings.ToLower(strings.TrimSpace(os.Getenv("MCP_ENABLE_ESCRITA"))) == "true",
		OliviaAPIURL:           envOr("OLIVIA_API_URL", "http://olivia-api:8080"),
		MCPAuditLog:            envOr("MCP_AUDIT_LOG", "mcp-audit.log"),
	}
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}
