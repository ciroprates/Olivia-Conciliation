// Comando olivia-mcp: servidor MCP de conciliação (issue #74; leitura por
// padrão, escrita da Fase 2 só com MCP_ENABLE_ESCRITA=true) por stdio, para
// agente local (ex.: Claude Code na máquina do
// Ciro). O transporte HTTP vive no backend principal, em /mcp.
//
// Uso: go run ./backend/cmd/olivia-mcp  (requer as mesmas env vars de
// planilha do backend; logs em stderr, stdout é só protocolo MCP)
package main

import (
	"context"
	"log"
	"os"
	"strings"

	"olivia-conciliation/backend/config"
	"olivia-conciliation/backend/mcpserver"
	"olivia-conciliation/backend/service"
	"olivia-conciliation/backend/sheets"

	"github.com/joho/godotenv"
)

func main() {
	log.SetOutput(os.Stderr)
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		log.Printf("warning: failed to load .env: %v", err)
	}

	for _, name := range []string{"SHEET_SPREADSHEET_ID", "SHEET_ES", "SHEET_DIF", "SHEET_REJ", "SHEET_HOM"} {
		if strings.TrimSpace(os.Getenv(name)) == "" {
			log.Fatalf("missing required env var: %s", name)
		}
	}

	cfg := config.FromEnv()
	client, err := sheets.NewClient(context.Background(), cfg.SpreadsheetID, cfg.SheetES, cfg.SheetREJ)
	if err != nil {
		log.Fatalf("Failed to create sheets client: %v", err)
	}

	svc := service.NewLogic(client, cfg)
	server := mcpserver.New(svc, map[string]string{
		"HOM": cfg.SheetHOM, "DIF": cfg.SheetDIF, "ES": cfg.SheetES, "REJ": cfg.SheetREJ,
	}).WithProcessamento(mcpserver.ProcessamentoFromConfig(cfg)).
		WithEscrita(mcpserver.EscritaFromConfig(cfg, svc))
	if err := server.ServeStdio(os.Stdin, os.Stdout); err != nil {
		log.Fatalf("stdio MCP encerrado com erro: %v", err)
	}
}
