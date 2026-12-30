package mcpserver

// Tool de Processamento (trazer transações novas do Pluggy via olivia-api).
//
// Não faz parte da Fase 1 somente-leitura da #74: só é registrada quando
// MCP_ENABLE_PROCESSAMENTO=true, exige confirmado=true explícito (sem isso
// devolve só a proposta), respeita a trava de concorrência do olivia-api
// (409 com o executionId ativo) e registra auditoria append-only antes e
// depois do disparo. As credenciais do Pluggy ficam no olivia-api; o agente
// nunca as vê. A chamada interna backend -> olivia-api usa a confiança da
// rede Docker (o nginx é quem autentica o browser em /executions/).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"olivia-conciliation/backend/config"
)

// ProcessamentoClient chama o olivia-api internamente.
type ProcessamentoClient struct {
	BaseURL   string // ex.: http://olivia-api:8080
	HTTP      *http.Client
	AuditPath string // log append-only (JSON por linha)
	SheetHOM  string

	mu sync.Mutex
}

func (c *ProcessamentoClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *ProcessamentoClient) auditar(evento map[string]interface{}) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	evento["timestamp"] = time.Now().UTC().Format(time.RFC3339)
	evento["origem"] = "agente-mcp"
	linha, err := json.Marshal(evento)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(c.AuditPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(linha, '\n'))
	return err
}

type dispararArgs struct {
	Confirmado        bool     `json:"confirmado"`
	StartDate         string   `json:"start_date"`
	ExcludeCategories []string `json:"exclude_categories"`
}

// startDatePadrao espelha o console (frontend/constants.js) e é o teto
// aceito: uma data posterior reescreveria a HOM só com aquele recorte e as
// linhas anteriores sairiam da DIF até rodar de novo.
const startDatePadrao = "2026-01-15"

func (a dispararArgs) validarStartDate() error {
	if a.StartDate == "" {
		return nil
	}
	data, err := time.Parse("2006-01-02", a.StartDate)
	if err != nil {
		return fmt.Errorf("start_date inválida %q: use AAAA-MM-DD", a.StartDate)
	}
	limite, _ := time.Parse("2006-01-02", startDatePadrao)
	if data.After(limite) {
		return fmt.Errorf("start_date %s posterior ao padrão do console (%s) recusada: reescreveria a HOM só com esse recorte e linhas anteriores sairiam da DIF; use %s ou uma data anterior", a.StartDate, startDatePadrao, startDatePadrao)
	}
	return nil
}

// defaults espelham frontend/constants.js (DEFAULT_EXECUTION_OPTIONS/PAYLOAD).
func (a dispararArgs) payload(sheetHOM string) map[string]interface{} {
	startDate := a.StartDate
	if startDate == "" {
		startDate = startDatePadrao
	}
	exclude := a.ExcludeCategories
	if exclude == nil {
		exclude = []string{"Same person transfer", "Credit card payment"}
	}
	tab := sheetHOM
	if tab == "" {
		tab = "Homologação"
	}
	return map[string]interface{}{
		"options":   map[string]interface{}{"excludeCategories": exclude, "startDate": startDate},
		"sheet":     map[string]interface{}{"enabled": true, "tabName": tab},
		"artifacts": map[string]interface{}{"csvEnabled": false},
	}
}

func (c *ProcessamentoClient) disparar(args dispararArgs) (interface{}, error) {
	if err := args.validarStartDate(); err != nil {
		return nil, err
	}
	payload := args.payload(c.SheetHOM)
	if !args.Confirmado {
		return map[string]interface{}{
			"dryRun":   true,
			"proposta": "Disparar o Processamento no olivia-api: buscar transações novas no Pluggy e reescrever a HOM (a DIF recalcula em seguida). Nada foi disparado. Para executar, repita com confirmado=true.",
			"payload":  payload,
		}, nil
	}

	// Auditoria antes do disparo: se não der para registrar, não dispara.
	if err := c.auditar(map[string]interface{}{"acao": "disparar_processamento", "fase": "solicitado", "payload": payload}); err != nil {
		return nil, fmt.Errorf("auditoria indisponível, disparo abortado: %w", err)
	}

	body, _ := json.Marshal(payload)
	resp, err := c.httpClient().Post(strings.TrimRight(c.BaseURL, "/")+"/v1/executions/transactions", "application/json", bytes.NewReader(body))
	if err != nil {
		_ = c.auditar(map[string]interface{}{"acao": "disparar_processamento", "fase": "erro", "erro": err.Error()})
		return nil, fmt.Errorf("olivia-api inacessível: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	var parsed struct {
		Data  map[string]interface{} `json:"data"`
		Error string                 `json:"error"`
	}
	_ = json.Unmarshal(raw, &parsed)

	if resp.StatusCode == http.StatusConflict {
		_ = c.auditar(map[string]interface{}{"acao": "disparar_processamento", "fase": "conflito-409", "resposta": parsed.Data})
		return map[string]interface{}{
			"conflito":    true,
			"mensagem":    "Já existe um Processamento em andamento; nenhum novo foi disparado. Consulte status_processamento com o executionId ativo.",
			"executionId": parsed.Data["executionId"],
			"detalhes":    parsed.Data,
		}, nil
	}
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		_ = c.auditar(map[string]interface{}{"acao": "disparar_processamento", "fase": "erro", "statusHttp": resp.StatusCode})
		return nil, fmt.Errorf("olivia-api respondeu HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	_ = c.auditar(map[string]interface{}{"acao": "disparar_processamento", "fase": "aceito", "executionId": parsed.Data["executionId"]})
	return map[string]interface{}{
		"disparado":   true,
		"executionId": parsed.Data["executionId"],
		"status":      parsed.Data["status"],
		"mensagem":    "Processamento aceito. Acompanhe com status_processamento; ao concluir, listar_pendencias já reflete a HOM nova.",
	}, nil
}

func (c *ProcessamentoClient) status(executionID string) (interface{}, error) {
	executionID = strings.TrimSpace(executionID)
	if executionID == "" {
		return nil, fmt.Errorf("execution_id é obrigatório")
	}
	resp, err := c.httpClient().Get(strings.TrimRight(c.BaseURL, "/") + "/v1/executions/transactions/" + executionID + "/status")
	if err != nil {
		return nil, fmt.Errorf("olivia-api inacessível: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("olivia-api respondeu HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Data == nil {
		return nil, fmt.Errorf("resposta de status inválida do olivia-api")
	}
	return parsed.Data, nil
}

func processamentoToolDefinitions() []map[string]interface{} {
	return []map[string]interface{}{
		{
			"name":        "disparar_processamento",
			"description": "Traz transações novas do Pluggy disparando o Processamento no olivia-api (reescreve a HOM; a DIF recalcula). Sem confirmado=true devolve só a proposta (dry-run). Se já houver Processamento rodando, devolve o conflito com o executionId ativo sem disparar outro.",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"confirmado":         map[string]interface{}{"type": "boolean", "description": "Confirmação explícita do usuário para disparar; sem true, nada é disparado"},
					"start_date":         map[string]interface{}{"type": "string", "description": "Data inicial da busca (AAAA-MM-DD); padrão " + startDatePadrao + " igual ao do console; datas posteriores ao padrão são recusadas (reescreveriam a HOM só com o recorte)"},
					"exclude_categories": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
				},
				"additionalProperties": false,
			},
			"annotations": map[string]interface{}{"readOnlyHint": false, "destructiveHint": true},
		},
		{
			"name":        "status_processamento",
			"description": "Consulta o status de um Processamento pelo executionId retornado por disparar_processamento.",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"execution_id": map[string]interface{}{"type": "string"},
				},
				"required":             []string{"execution_id"},
				"additionalProperties": false,
			},
			"annotations": map[string]interface{}{"readOnlyHint": true},
		},
	}
}

// ProcessamentoFromConfig devolve o cliente só com o opt-in ligado; nil
// mantém o servidor MCP somente-leitura (Fase 1).
func ProcessamentoFromConfig(cfg config.Config) *ProcessamentoClient {
	if !cfg.MCPEnableProcessamento {
		return nil
	}
	return &ProcessamentoClient{BaseURL: cfg.OliviaAPIURL, AuditPath: cfg.MCPAuditLog, SheetHOM: cfg.SheetHOM}
}
