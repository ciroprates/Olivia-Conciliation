package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeOliviaAPI(t *testing.T, status int, chamadas *int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*chamadas++
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/status") {
			_, _ = w.Write([]byte(`{"data":{"executionId":"exec-1","status":"RUNNING","progress":40,"step":"FETCHING_TRANSACTIONS"}}`))
			return
		}
		w.WriteHeader(status)
		if status == http.StatusConflict {
			_, _ = w.Write([]byte(`{"data":{"executionId":"exec-ativo","status":"RUNNING"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"executionId":"exec-1","status":"QUEUED"}}`))
	}))
}

func TestProcessamentoDesabilitadoPorPadrao(t *testing.T) {
	s := newTestServer() // sem WithProcessamento: Fase 1 somente-leitura
	list := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), "disparar_processamento") {
		t.Errorf("tool de Processamento não deveria existir sem opt-in: %s", raw)
	}
	resp := call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"disparar_processamento","arguments":{"confirmado":true}}}`)
	if resp["error"] == nil {
		t.Errorf("disparo desabilitado deveria falhar: %v", resp)
	}
}

func TestDispararProcessamentoDryRunNaoChamaAPI(t *testing.T) {
	chamadas := 0
	api := fakeOliviaAPI(t, http.StatusAccepted, &chamadas)
	defer api.Close()
	s := newTestServer().WithProcessamento(&ProcessamentoClient{
		BaseURL: api.URL, AuditPath: filepath.Join(t.TempDir(), "audit.log"), SheetHOM: "Homologação",
	})
	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"disparar_processamento","arguments":{}}}`)
	raw, _ := json.Marshal(resp)
	if !strings.Contains(string(raw), "dryRun") || chamadas != 0 {
		t.Errorf("sem confirmado deveria ser só proposta, sem chamar a API: chamadas=%d %s", chamadas, raw)
	}
}

func TestDispararProcessamentoConfirmadoEAuditoria(t *testing.T) {
	chamadas := 0
	api := fakeOliviaAPI(t, http.StatusAccepted, &chamadas)
	defer api.Close()
	audit := filepath.Join(t.TempDir(), "audit.log")
	s := newTestServer().WithProcessamento(&ProcessamentoClient{
		BaseURL: api.URL, AuditPath: audit, SheetHOM: "Homologação",
	})
	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"disparar_processamento","arguments":{"confirmado":true}}}`)
	raw, _ := json.Marshal(resp)
	if !strings.Contains(string(raw), "exec-1") || chamadas != 1 {
		t.Fatalf("disparo confirmado falhou: chamadas=%d %s", chamadas, raw)
	}
	conteudo, err := os.ReadFile(audit)
	if err != nil || !strings.Contains(string(conteudo), "solicitado") || !strings.Contains(string(conteudo), "aceito") {
		t.Errorf("auditoria deveria registrar solicitado+aceito: %v %s", err, conteudo)
	}

	resp = call(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"status_processamento","arguments":{"execution_id":"exec-1"}}}`)
	raw, _ = json.Marshal(resp)
	if !strings.Contains(string(raw), "RUNNING") {
		t.Errorf("status deveria vir do olivia-api: %s", raw)
	}
}

func TestDispararProcessamentoConflito409(t *testing.T) {
	chamadas := 0
	api := fakeOliviaAPI(t, http.StatusConflict, &chamadas)
	defer api.Close()
	s := newTestServer().WithProcessamento(&ProcessamentoClient{
		BaseURL: api.URL, AuditPath: filepath.Join(t.TempDir(), "audit.log"), SheetHOM: "Homologação",
	})
	resp := call(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"disparar_processamento","arguments":{"confirmado":true}}}`)
	raw, _ := json.Marshal(resp)
	if !strings.Contains(string(raw), "conflito") || !strings.Contains(string(raw), "exec-ativo") {
		t.Errorf("409 deveria devolver o executionId ativo: %s", raw)
	}
}
