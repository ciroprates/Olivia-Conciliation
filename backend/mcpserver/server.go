// Package mcpserver expõe o servidor MCP de conciliação da issue #74: tools
// de leitura da Fase 1 sobre o service, resources com glossário e esquema
// das abas, transporte stdio (agente local) e HTTP (consumidor remoto na
// rede Docker, autenticado por X-Internal-Api-Key). Processamento e as
// tools de escrita da Fase 2 são opt-ins desligados por padrão
// (MCP_ENABLE_PROCESSAMENTO / MCP_ENABLE_ESCRITA); sem eles o servidor é
// somente-leitura.
//
// Guardrail estrutural: nenhuma tool aceita rowIndex — toda referência é
// IdParcela, resolvido internamente.
package mcpserver

import (
	"bufio"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"olivia-conciliation/backend/service"
)

const protocolVersion = "2025-03-26"

// Server é o núcleo JSON-RPC do MCP, independente de transporte.
type Server struct {
	logic *service.Logic
	// sheetNames alimenta o resource de esquema com os nomes reais das abas.
	sheetNames map[string]string
	// processamento é nil por padrão: a Fase 1 é somente-leitura e a tool de
	// Processamento só existe com opt-in explícito (ver processamento.go).
	processamento *ProcessamentoClient
	// escrita é nil por padrão: as tools da Fase 2 só existem com opt-in
	// explícito (ver escrita.go).
	escrita *Escrita
}

// WithProcessamento habilita disparar_processamento/status_processamento.
func (s *Server) WithProcessamento(c *ProcessamentoClient) *Server {
	s.processamento = c
	return s
}

// WithEscrita habilita as tools de escrita da Fase 2 (categorizar,
// conciliar, rejeitar, importar_nao_recorrente).
func (s *Server) WithEscrita(e *Escrita) *Server {
	s.escrita = e
	return s
}

func New(logic *service.Logic, sheetNames map[string]string) *Server {
	return &Server{logic: logic, sheetNames: sheetNames}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  interface{}     `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Handle processa uma mensagem JSON-RPC. Retorna nil para notificações.
func (s *Server) Handle(raw []byte) []byte {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return marshal(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
	}
	if len(req.ID) == 0 {
		return nil // notificação (ex.: notifications/initialized)
	}

	result, rpcErr := s.dispatch(req.Method, req.Params)
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr}
	return marshal(resp)
}

func marshal(v interface{}) []byte {
	b, _ := json.Marshal(v)
	return b
}

func (s *Server) instructions() string {
	base := "Conciliação do Olivia via MCP. Toda referência é por IdParcela, nunca rowIndex. Par ambíguo (ambiguo=true / necessitaRevisao=true) vai para revisão humana; '1 candidata' não é match único nem autorização de escrita."
	if s.escrita == nil {
		return base + " Servidor somente-leitura (Fase 1): nenhuma tool de escrita está habilitada."
	}
	return base + " Tools de escrita (Fase 2) habilitadas: toda escrita começa em dry-run (sem confirmado=true devolve a proposta com propostaId) e só executa com confirmado=true + proposta_id do dry-run aprovado pelo usuário."
}

func (s *Server) dispatch(method string, params json.RawMessage) (interface{}, *rpcError) {
	switch method {
	case "initialize":
		return map[string]interface{}{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]interface{}{"tools": map[string]interface{}{}, "resources": map[string]interface{}{}},
			"serverInfo":      map[string]interface{}{"name": "olivia-conciliacao", "version": "0.1.0"},
			"instructions":    s.instructions(),
		}, nil
	case "ping":
		return map[string]interface{}{}, nil
	case "tools/list":
		tools := toolDefinitions()
		if s.processamento != nil {
			tools = append(tools, processamentoToolDefinitions()...)
		}
		if s.escrita != nil {
			tools = append(tools, escritaToolDefinitions()...)
		}
		return map[string]interface{}{"tools": tools}, nil
	case "tools/call":
		return s.callTool(params)
	case "resources/list":
		return map[string]interface{}{"resources": resourceDefinitions()}, nil
	case "resources/read":
		return s.readResource(params)
	default:
		return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
	}
}

// --- tools ---

func filtroSchema() map[string]interface{} {
	str := map[string]interface{}{"type": "string"}
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"dono":        str,
			"banco":       str,
			"categoria":   str,
			"data_inicio": map[string]interface{}{"type": "string", "description": "Data inicial do período (AAAA-MM-DD ou DD/MM/AAAA)"},
			"data_fim":    map[string]interface{}{"type": "string", "description": "Data final do período (AAAA-MM-DD ou DD/MM/AAAA)"},
		},
		"additionalProperties": false,
	}
}

func toolDefinitions() []map[string]interface{} {
	readOnly := map[string]interface{}{"readOnlyHint": true}
	return []map[string]interface{}{
		{
			"name":        "listar_pendencias",
			"description": "Lista as transações parceladas da DIF aguardando conciliação, com IdParcela e número de candidatas pelo matching determinístico. necessitaRevisao=true quando não há exatamente uma candidata.",
			"inputSchema": filtroSchema(),
			"annotations": readOnly,
		},
		{
			"name":        "buscar_candidatas",
			"description": "Busca as candidatas da ES para uma pendência da DIF, referenciada pelo IdParcela, com delta de valor e de dias de cada candidata. ambiguo=true quando não há exatamente uma candidata.",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id_parcela": map[string]interface{}{"type": "string", "description": "IdParcela da transação da DIF"},
				},
				"required":             []string{"id_parcela"},
				"additionalProperties": false,
			},
			"annotations": readOnly,
		},
		{
			"name":        "resumo_por_categoria",
			"description": "Totais por categoria no período, separando conciliado (ES com IdParcela real) de pendente (DIF).",
			"inputSchema": filtroSchema(),
			"annotations": readOnly,
		},
		{
			"name":        "listar_nao_recorrentes",
			"description": "Lista as transações não-parceladas da DIF aguardando envio para ES ou REJ.",
			"inputSchema": filtroSchema(),
			"annotations": readOnly,
		},
	}
}

type filtrosArgs struct {
	Dono       string `json:"dono"`
	Banco      string `json:"banco"`
	Categoria  string `json:"categoria"`
	DataInicio string `json:"data_inicio"`
	DataFim    string `json:"data_fim"`
}

func (a filtrosArgs) paraFiltros() service.FiltrosLeitura {
	return service.FiltrosLeitura{
		Dono: a.Dono, Banco: a.Banco, Categoria: a.Categoria,
		DataInicio: a.DataInicio, DataFim: a.DataFim,
	}
}

func toolResult(payload interface{}) (interface{}, *rpcError) {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, &rpcError{Code: -32603, Message: err.Error()}
	}
	return map[string]interface{}{
		"content":           []map[string]interface{}{{"type": "text", "text": string(b)}},
		"structuredContent": payload,
		"isError":           false,
	}, nil
}

func toolError(err error) (interface{}, *rpcError) {
	return map[string]interface{}{
		"content": []map[string]interface{}{{"type": "text", "text": err.Error()}},
		"isError": true,
	}, nil
}

func (s *Server) callTool(params json.RawMessage) (interface{}, *rpcError) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &call); err != nil {
		return nil, &rpcError{Code: -32602, Message: "invalid params"}
	}
	// Guardrail estrutural: rowIndex não é aceito em nenhuma tool, nem como
	// argumento extra.
	if strings.Contains(string(call.Arguments), "rowIndex") || strings.Contains(string(call.Arguments), "row_index") {
		return toolError(fmt.Errorf("rowIndex não é aceito: referencie por IdParcela"))
	}

	parseFiltros := func() (service.FiltrosLeitura, error) {
		var args filtrosArgs
		if len(call.Arguments) > 0 {
			if err := json.Unmarshal(call.Arguments, &args); err != nil {
				return service.FiltrosLeitura{}, err
			}
		}
		return args.paraFiltros(), nil
	}

	switch call.Name {
	case "listar_pendencias":
		f, err := parseFiltros()
		if err != nil {
			return toolError(err)
		}
		pendencias, err := s.logic.ListarPendencias(f)
		if err != nil {
			return toolError(err)
		}
		return toolResult(map[string]interface{}{"pendencias": pendencias, "total": len(pendencias)})
	case "buscar_candidatas":
		var args struct {
			IdParcela string `json:"id_parcela"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return toolError(err)
		}
		res, err := s.logic.BuscarCandidatas(args.IdParcela)
		if err != nil {
			return toolError(err)
		}
		return toolResult(res)
	case "resumo_por_categoria":
		f, err := parseFiltros()
		if err != nil {
			return toolError(err)
		}
		resumo, err := s.logic.ResumoPorCategoria(f)
		if err != nil {
			return toolError(err)
		}
		return toolResult(map[string]interface{}{"categorias": resumo})
	case "listar_nao_recorrentes":
		f, err := parseFiltros()
		if err != nil {
			return toolError(err)
		}
		itens, err := s.logic.ListarNaoRecorrentes(f)
		if err != nil {
			return toolError(err)
		}
		return toolResult(map[string]interface{}{"naoRecorrentes": itens, "total": len(itens)})
	case "disparar_processamento", "status_processamento":
		if s.processamento == nil {
			return nil, &rpcError{Code: -32602, Message: "tool de Processamento desabilitada (MCP_ENABLE_PROCESSAMENTO)"}
		}
		if call.Name == "disparar_processamento" {
			var args dispararArgs
			if len(call.Arguments) > 0 {
				if err := json.Unmarshal(call.Arguments, &args); err != nil {
					return toolError(err)
				}
			}
			res, err := s.processamento.disparar(args)
			if err != nil {
				return toolError(err)
			}
			return toolResult(res)
		}
		var args struct {
			ExecutionID string `json:"execution_id"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return toolError(err)
		}
		res, err := s.processamento.status(args.ExecutionID)
		if err != nil {
			return toolError(err)
		}
		return toolResult(res)
	case "categorizar", "conciliar", "rejeitar", "importar_nao_recorrente":
		if s.escrita == nil {
			return nil, &rpcError{Code: -32602, Message: "tools de escrita desabilitadas (MCP_ENABLE_ESCRITA): servidor somente-leitura"}
		}
		var res interface{}
		var err error
		switch call.Name {
		case "categorizar":
			var args categorizarArgs
			if len(call.Arguments) > 0 {
				err = json.Unmarshal(call.Arguments, &args)
			}
			if err == nil {
				res, err = s.escrita.categorizar(args)
			}
		case "conciliar":
			var args conciliarArgs
			if len(call.Arguments) > 0 {
				err = json.Unmarshal(call.Arguments, &args)
			}
			if err == nil {
				res, err = s.escrita.conciliar(args)
			}
		default: // rejeitar, importar_nao_recorrente
			var args moverArgs
			if len(call.Arguments) > 0 {
				err = json.Unmarshal(call.Arguments, &args)
			}
			if err == nil {
				res, err = s.escrita.mover(call.Name, args)
			}
		}
		if err != nil {
			return toolError(err)
		}
		return toolResult(res)
	default:
		return nil, &rpcError{Code: -32602, Message: "unknown tool: " + call.Name}
	}
}

// --- resources ---

func resourceDefinitions() []map[string]interface{} {
	return []map[string]interface{}{
		{
			"uri":         "olivia://glossario",
			"name":        "Glossário de domínio",
			"description": "Termos do domínio (Transação, HOM, DIF, ES, REJ, IdParcela, Candidata) — espelho resumido do CONTEXT.md",
			"mimeType":    "text/markdown",
		},
		{
			"uri":         "olivia://esquema-abas",
			"name":        "Esquema das abas",
			"description": "Abas da planilha, colunas e papel de cada uma no fluxo de conciliação",
			"mimeType":    "text/markdown",
		},
	}
}

const glossario = `# Glossário de domínio (resumo do CONTEXT.md)

- **Transação**: uma linha em qualquer aba (ES, DIF, HOM, REJ), com Dono, Banco, Conta, Valor, Data, Descrição e Categoria.
- **HOM (Homologação)**: import bruto e volátil do Pluggy; apagado e reescrito a cada Processamento.
- **DIF (Diferença)**: gerada por fórmula a partir da HOM; transações ainda sem correspondência na ES.
- **ES (Entradas e Saídas)**: transações confirmadas; registro definitivo.
- **REJ (Rejeitados)**: trilha de auditoria das rejeitadas.
- **Transação Parcelada**: Recorrente=true; uma parcela de compra parcelada.
- **Transação Não-Parcelada**: Recorrente=false; vai direto para ES ou REJ, sem matching.
- **Parcela Sintética**: placeholder de parcela futura, IdParcela com prefixo "synthetic".
- **Transação Pendente**: parcelada na ES ainda sem vínculo (sem IdParcela ou sintética); é candidata.
- **Candidata**: pendente da ES com mesmo Dono, Banco e Conta da referência e diferença de Valor inferior a R$ 5,00.
- **IdParcela**: identificador único e estável da transação importada; é a única referência aceita pelas tools.
- **Conciliação**: casar uma parcelada da DIF com exatamente uma candidata, vinculando pelo IdParcela. Par ambíguo vai para revisão, nunca para escrita automática.
`

func (s *Server) esquemaAbas() string {
	nome := func(chave, padrao string) string {
		if v := s.sheetNames[chave]; v != "" {
			return v
		}
		return padrao
	}
	return fmt.Sprintf(`# Esquema das abas

| Aba | Nome na planilha | Papel |
|---|---|---|
| HOM | %s | Import bruto do Pluggy (volátil) |
| DIF | %s | Fórmula sobre a HOM: o que falta conciliar |
| ES | %s | Transações confirmadas |
| REJ | %s | Rejeitadas (auditoria) |

Colunas (todas as abas): B=Data, C=Descricao, D=Valor, E=Categoria, F=Dono, G=Banco, H=Conta, I=Recorrente, J=IdParcela.
A linha 0 é o cabeçalho. Índice de linha (rowIndex) NÃO é referência estável e não é aceito pelas tools; use IdParcela.
`, nome("HOM", "Homologação"), nome("DIF", "Diferença"), nome("ES", "Entradas e Saídas"), nome("REJ", "Rejeitados"))
}

func (s *Server) readResource(params json.RawMessage) (interface{}, *rpcError) {
	var p struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{Code: -32602, Message: "invalid params"}
	}
	var text string
	switch p.URI {
	case "olivia://glossario":
		text = glossario
	case "olivia://esquema-abas":
		text = s.esquemaAbas()
	default:
		return nil, &rpcError{Code: -32602, Message: "unknown resource: " + p.URI}
	}
	return map[string]interface{}{
		"contents": []map[string]interface{}{{"uri": p.URI, "mimeType": "text/markdown", "text": text}},
	}, nil
}

// --- transportes ---

// HTTPHandler serve o MCP via HTTP (POST JSON-RPC), autenticado por
// X-Internal-Api-Key. Sem chave configurada o endpoint responde 503: não
// existe caminho não autenticado. O acesso deve ficar restrito à rede Docker
// (o nginx não expõe /mcp publicamente).
func (s *Server) HTTPHandler(apiKey string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if apiKey == "" {
			http.Error(w, "MCP HTTP não configurado (INTERNAL_API_KEY ausente)", http.StatusServiceUnavailable)
			return
		}
		provided := r.Header.Get("X-Internal-Api-Key")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(apiKey)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		resp := s.Handle(body)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp)
	})
}

// ServeStdio serve o MCP por stdio (JSON-RPC delimitado por linha), para
// agente local. Logs vão para stderr; stdout é só protocolo.
func (s *Server) ServeStdio(in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	writer := bufio.NewWriter(out)
	defer writer.Flush()
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if resp := s.Handle([]byte(line)); resp != nil {
			if _, err := writer.Write(append(resp, '\n')); err != nil {
				return err
			}
			if err := writer.Flush(); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}
