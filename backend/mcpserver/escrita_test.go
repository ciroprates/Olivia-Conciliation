package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"olivia-conciliation/backend/config"
	"olivia-conciliation/backend/service"
)

// repoEscrita registra escritas em vez de panicar (a fakeRepo da fase 1).
type repoEscrita struct {
	sheets   map[string][][]interface{}
	appended map[string]int
	written  []string
}

func (r *repoEscrita) FetchRows(sheet string) ([][]interface{}, error) {
	return r.sheets[sheet], nil
}
func (r *repoEscrita) WriteCell(sheet string, rowIdx, colIdx int, value string) error {
	r.written = append(r.written, sheet+":"+value)
	return nil
}
func (r *repoEscrita) AppendRow(sheet string, values []interface{}) error {
	r.appended[sheet]++
	return nil
}

func newEscritaServer(t *testing.T) (*Server, *repoEscrita, string) {
	t.Helper()
	header := []interface{}{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"}
	dif := [][]interface{}{
		header,
		row("10/12/2026", "LOJA X 1/3", "100,00", "Compras", "sim", "tx-1"),
		row("12/12/2026", "Mercado", "250,00", "Alimentação", "não", "tx-3"),
		row("13/12/2026", "PIX recebido", "500,00", "Transfers", "não", "tx-4"),
		row("14/12/2026", "PIX enviado", "300,00", "Transfers", "não", "tx-5"),
	}
	repo := &repoEscrita{
		sheets: map[string][][]interface{}{
			"DIF": dif,
			"HOM": dif,
			"ES":  {header, row("12/12/2026", "LOJA X 1/3", "100,05", "Compras", "sim", "")},
			"REJ": {header},
		},
		appended: make(map[string]int),
	}
	cfg := config.Config{SheetDIF: "DIF", SheetES: "ES", SheetREJ: "REJ", SheetHOM: "HOM"}
	logic := service.NewLogic(repo, cfg)
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	s := New(logic, nil).WithEscrita(&Escrita{logic: logic, audit: &auditLog{path: auditPath}})
	return s, repo, auditPath
}

func structured(t *testing.T, resp map[string]interface{}) map[string]interface{} {
	t.Helper()
	result, ok := resp["result"].(map[string]interface{})
	if !ok {
		t.Fatalf("resposta sem result: %v", resp)
	}
	if result["isError"] == true {
		t.Fatalf("tool retornou erro: %v", result["content"])
	}
	sc, ok := result["structuredContent"].(map[string]interface{})
	if !ok {
		t.Fatalf("sem structuredContent: %v", result)
	}
	return sc
}

func TestEscritaDesligadaNaoRegistraTools(t *testing.T) {
	s := newTestServer() // sem WithEscrita: somente-leitura
	list := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	raw, _ := json.Marshal(list)
	for _, proibida := range []string{"categorizar", "conciliar", "rejeitar", "importar_nao_recorrente"} {
		if strings.Contains(string(raw), proibida) {
			t.Errorf("flag desligada não deveria registrar %q", proibida)
		}
	}
	resp := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"rejeitar","arguments":{"categoria":"Transfers","confirmado":true,"proposta_id":"x"}}}`)
	if resp["error"] == nil {
		t.Errorf("chamar tool de escrita desligada deveria falhar: %v", resp)
	}
	// E o construtor a partir da config respeita a flag.
	if EscritaFromConfig(config.Config{}, nil) != nil {
		t.Error("EscritaFromConfig sem MCP_ENABLE_ESCRITA deveria ser nil")
	}
}

func TestRejeitarDryRunDepoisConfirmadoComAuditoria(t *testing.T) {
	s, repo, auditPath := newEscritaServer(t)

	dry := structured(t, call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rejeitar","arguments":{"categoria":"Transfers"}}}`))
	if dry["dryRun"] != true || dry["total"].(float64) != 2 || dry["soma"].(float64) != 800 {
		t.Fatalf("dry-run inesperado: %v", dry)
	}
	propostaID, _ := dry["propostaId"].(string)
	if propostaID == "" {
		t.Fatal("dry-run sem propostaId")
	}
	if repo.appended["REJ"] != 0 {
		t.Fatal("dry-run não pode escrever")
	}
	if _, err := os.Stat(auditPath); !os.IsNotExist(err) {
		t.Fatal("dry-run não pode auditar escrita")
	}

	// Confirmado sem proposta_id: recusado.
	resp := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"rejeitar","arguments":{"categoria":"Transfers","confirmado":true}}}`)
	if !strings.Contains(mustJSON(t, resp), `"isError":true`) || repo.appended["REJ"] != 0 {
		t.Errorf("confirmado sem proposta_id deveria ser recusado sem escrever: %v", resp)
	}

	// Confirmado com o proposta_id do dry-run: executa e audita antes/depois.
	ok := structured(t, call(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"rejeitar","arguments":{"categoria":"Transfers","confirmado":true,"proposta_id":"`+propostaID+`"}}}`))
	if ok["executado"] != true || ok["afetadas"].(float64) != 2 || repo.appended["REJ"] != 2 {
		t.Fatalf("execução inesperada: %v appended=%v", ok, repo.appended)
	}
	audit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	linhas := strings.Split(strings.TrimSpace(string(audit)), "\n")
	if len(linhas) != 2 || !strings.Contains(linhas[0], `"fase":"solicitado"`) ||
		!strings.Contains(linhas[1], `"fase":"concluido"`) ||
		!strings.Contains(string(audit), `"tx-4"`) || !strings.Contains(string(audit), `"origem":"agente-mcp"`) {
		t.Errorf("auditoria antes/depois inesperada: %s", audit)
	}
}

func TestConfirmacaoAbortaSeConjuntoMudou(t *testing.T) {
	s, repo, _ := newEscritaServer(t)
	dry := structured(t, call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"importar_nao_recorrente","arguments":{"categoria":"Alimentação"}}}`))
	propostaID := dry["propostaId"].(string)

	// O conjunto muda entre proposta e confirmação (valor da linha muda).
	repo.sheets["DIF"][2] = row("12/12/2026", "Mercado", "251,00", "Alimentação", "não", "tx-3")

	resp := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"importar_nao_recorrente","arguments":{"categoria":"Alimentação","confirmado":true,"proposta_id":"`+propostaID+`"}}}`)
	if !strings.Contains(mustJSON(t, resp), "conjunto mudou") {
		t.Errorf("confirmação com conjunto mudado deveria abortar: %v", resp)
	}
	if repo.appended["ES"] != 0 {
		t.Error("nada deveria ter sido importado")
	}
}

func TestConciliarECategorizarViaMCP(t *testing.T) {
	s, repo, _ := newEscritaServer(t)

	// Conciliar sem identificar a candidata: recusado.
	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"conciliar","arguments":{"id_parcela":"tx-1"}}}`)
	if !strings.Contains(mustJSON(t, resp), `"isError":true`) {
		t.Errorf("conciliar sem candidata identificada deveria falhar: %v", resp)
	}

	dry := structured(t, call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"conciliar","arguments":{"id_parcela":"tx-1","descricao_candidata":"LOJA X 1/3","data_candidata":"12/12/2026","valor_candidata":100.05}}}`))
	ok := structured(t, call(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"conciliar","arguments":{"id_parcela":"tx-1","descricao_candidata":"LOJA X 1/3","data_candidata":"12/12/2026","valor_candidata":100.05,"confirmado":true,"proposta_id":"`+dry["propostaId"].(string)+`"}}}`))
	if ok["executado"] != true || len(repo.written) != 1 || repo.written[0] != "ES:tx-1" {
		t.Errorf("conciliar deveria gravar tx-1 na ES: %v written=%v", ok, repo.written)
	}

	dry = structured(t, call(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"categorizar","arguments":{"id_parcela":"tx-3","categoria":"Mercado"}}}`))
	ok = structured(t, call(t, s, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"categorizar","arguments":{"id_parcela":"tx-3","categoria":"Mercado","confirmado":true,"proposta_id":"`+dry["propostaId"].(string)+`"}}}`))
	if ok["executado"] != true || len(repo.written) != 2 || repo.written[1] != "HOM:Mercado" {
		t.Errorf("categorizar deveria gravar na HOM: %v written=%v", ok, repo.written)
	}
}

func TestEscritaRejeitaRowIndex(t *testing.T) {
	s, repo, _ := newEscritaServer(t)
	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"rejeitar","arguments":{"rowIndex":3,"confirmado":true,"proposta_id":"x"}}}`)
	if !strings.Contains(mustJSON(t, resp), `"isError":true`) || repo.appended["REJ"] != 0 {
		t.Errorf("rowIndex deveria ser rejeitado sem escrever: %v", resp)
	}
}

func mustJSON(t *testing.T, v interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
