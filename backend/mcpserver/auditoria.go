package mcpserver

// Log de auditoria append-only compartilhado pelas tools de escrita do MCP
// (Processamento e Fase 2): um JSON por linha, com timestamp e origem.
// Quem escreve registra antes e depois; se o registro "antes" falhar, a
// escrita é abortada — sem auditoria, sem escrita.

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

type auditLog struct {
	path string
	mu   sync.Mutex
}

func (a *auditLog) registrar(evento map[string]interface{}) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	evento["timestamp"] = time.Now().UTC().Format(time.RFC3339)
	evento["origem"] = "agente-mcp"
	linha, err := json.Marshal(evento)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(a.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(linha, '\n'))
	return err
}
