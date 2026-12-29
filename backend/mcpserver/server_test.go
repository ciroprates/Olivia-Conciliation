package mcpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"olivia-conciliation/backend/config"
	"olivia-conciliation/backend/models"
	"olivia-conciliation/backend/service"
)

type fakeRepo struct{ sheets map[string][][]interface{} }

func (f fakeRepo) FetchRows(sheet string) ([][]interface{}, error) { return f.sheets[sheet], nil }
func (f fakeRepo) WriteCell(string, int, int, string) error {
	panic("fase 1 não escreve")
}
func (f fakeRepo) AppendRow(string, []interface{}) error { panic("fase 1 não escreve") }

func row(data, descricao, valor, categoria, recorrente, idParcela string) []interface{} {
	r := make([]interface{}, 10)
	r[models.ColumnData] = data
	r[models.ColumnDescricao] = descricao
	r[models.ColumnValor] = valor
	r[models.ColumnCategoria] = categoria
	r[models.ColumnDono] = "Alice"
	r[models.ColumnBanco] = "BancoBR"
	r[models.ColumnConta] = "Corrente"
	r[models.ColumnRecorrente] = recorrente
	r[models.ColumnIdParcela] = idParcela
	return r
}

func newTestServer() *Server {
	header := []interface{}{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"}
	repo := fakeRepo{sheets: map[string][][]interface{}{
		"DIF": {header, row("10/12/2026", "LOJA X 1/3", "100,00", "Compras", "sim", "tx-1")},
		"ES":  {header, row("12/12/2026", "LOJA X 1/3", "100,05", "Compras", "sim", "")},
	}}
	cfg := config.Config{SheetDIF: "DIF", SheetES: "ES", SheetREJ: "REJ", SheetHOM: "HOM"}
	return New(service.NewLogic(repo, cfg), map[string]string{"DIF": "Diferença", "ES": "Entradas e Saídas"})
}

func call(t *testing.T, s *Server, raw string) map[string]interface{} {
	t.Helper()
	resp := s.Handle([]byte(raw))
	if resp == nil {
		t.Fatalf("resposta nil para %s", raw)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(resp, &out); err != nil {
		t.Fatalf("resposta inválida: %v (%s)", err, resp)
	}
	return out
}

func TestInitializeEToolsListSemEscritaSemRowIndex(t *testing.T) {
	s := newTestServer()
	init := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if init["error"] != nil {
		t.Fatalf("initialize falhou: %v", init)
	}
	list := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	raw, _ := json.Marshal(list)
	for _, proibido := range []string{"rowIndex", "row_index", "categorizar", "conciliar", "rejeitar"} {
		if strings.Contains(string(raw), proibido) {
			t.Errorf("tools/list não deveria conter %q: %s", proibido, raw)
		}
	}
	for _, esperada := range []string{"listar_pendencias", "buscar_candidatas", "resumo_por_categoria", "listar_nao_recorrentes"} {
		if !strings.Contains(string(raw), esperada) {
			t.Errorf("tools/list sem %q", esperada)
		}
	}
}

func TestToolsCallBuscarCandidatas(t *testing.T) {
	s := newTestServer()
	resp := call(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"buscar_candidatas","arguments":{"id_parcela":"tx-1"}}}`)
	raw, _ := json.Marshal(resp)
	if strings.Contains(string(raw), "rowIndex") {
		t.Errorf("saída não pode expor rowIndex: %s", raw)
	}
	if !strings.Contains(string(raw), "deltaValor") || !strings.Contains(string(raw), "deltaDias") {
		t.Errorf("saída sem deltas: %s", raw)
	}
}

func TestToolsCallRejeitaRowIndexEToolDeEscrita(t *testing.T) {
	s := newTestServer()
	resp := call(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"buscar_candidatas","arguments":{"rowIndex":1}}}`)
	raw, _ := json.Marshal(resp)
	if !strings.Contains(string(raw), `"isError":true`) {
		t.Errorf("rowIndex deveria ser rejeitado: %s", raw)
	}
	resp = call(t, s, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"conciliar","arguments":{"id_parcela":"tx-1"}}}`)
	if resp["error"] == nil {
		t.Errorf("tool de escrita não existe na fase 1: %v", resp)
	}
}

func TestResources(t *testing.T) {
	s := newTestServer()
	for _, uri := range []string{"olivia://glossario", "olivia://esquema-abas"} {
		resp := call(t, s, `{"jsonrpc":"2.0","id":6,"method":"resources/read","params":{"uri":"`+uri+`"}}`)
		if resp["error"] != nil {
			t.Errorf("resource %s falhou: %v", uri, resp)
		}
	}
}

func TestHTTPAuth(t *testing.T) {
	s := newTestServer()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

	// Sem chave configurada: 503, nunca aberto.
	rec := httptest.NewRecorder()
	s.HTTPHandler("").ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("sem INTERNAL_API_KEY esperava 503, veio %d", rec.Code)
	}

	handler := s.HTTPHandler("segredo")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body)))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("sem header esperava 401, veio %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("X-Internal-Api-Key", "segredo")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "listar_pendencias") {
		t.Errorf("com chave esperava 200 com tools, veio %d: %s", rec.Code, rec.Body.String())
	}
}

func TestServeStdio(t *testing.T) {
	s := newTestServer()
	in := strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{}}\n" +
		"{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"listar_pendencias\",\"arguments\":{}}}\n")
	var out bytes.Buffer
	if err := s.ServeStdio(in, &out); err != nil {
		t.Fatal(err)
	}
	linhas := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(linhas) != 2 {
		t.Fatalf("esperava 2 respostas (notificação sem resposta), veio %d: %s", len(linhas), out.String())
	}
	if !strings.Contains(linhas[1], "tx-1") {
		t.Errorf("listar_pendencias via stdio sem tx-1: %s", linhas[1])
	}
}
