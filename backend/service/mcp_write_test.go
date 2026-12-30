package service

import (
	"strings"
	"testing"

	"olivia-conciliation/backend/config"
	"olivia-conciliation/backend/models"
)

// Fixture da Fase 2: DIF com parcelada (tx-1), não-recorrentes de duas
// categorias (tx-3 Mercado, tx-4/tx-5 Transfers) e uma sem IdParcela; ES com
// candidata pendente sem Id; HOM espelhando a DIF (categorizar grava lá).
func escritaFixture() (*Logic, *memRepo) {
	dif := [][]interface{}{
		mcpHeader,
		makeFullRow("10/12/2026", "LOJA X 1/3", "100,00", "Compras", "Alice", "BancoBR", "Corrente", "sim", "tx-1"),
		makeFullRow("12/12/2026", "Mercado", "250,00", "Alimentação", "Alice", "BancoBR", "Corrente", "não", "tx-3"),
		makeFullRow("13/12/2026", "PIX recebido", "500,00", "Transfers", "Alice", "BancoBR", "Corrente", "não", "tx-4"),
		makeFullRow("14/12/2026", "PIX enviado", "300,00", "Transfers", "Alice", "BancoBR", "Corrente", "não", "tx-5"),
		makeFullRow("15/12/2026", "Sem identidade", "10,00", "Transfers", "Alice", "BancoBR", "Corrente", "não", ""),
	}
	repo := newMemRepo(map[string][][]interface{}{
		"DIF": dif,
		"HOM": dif,
		"ES": {
			mcpHeader,
			makeFullRow("12/12/2026", "LOJA X 1/3", "100,05", "Compras", "Alice", "BancoBR", "Corrente", "sim", ""),
		},
		"REJ": {mcpHeader},
	})
	cfg := config.Config{SheetDIF: "DIF", SheetES: "ES", SheetREJ: "REJ", SheetHOM: "HOM"}
	return NewLogic(repo, cfg), repo
}

func TestProporCategorizarNaoEscreveEExecutarGravaNaHOM(t *testing.T) {
	logic, repo := escritaFixture()
	p, err := logic.ProporCategorizar("tx-3", "Mercado")
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 1 || !strings.Contains(p.Detalhe(), `"Alimentação" -> "Mercado"`) {
		t.Errorf("proposta inesperada: %+v detalhe=%q", p, p.Detalhe())
	}
	if len(repo.written) != 0 {
		t.Fatalf("proposta não pode escrever: %v", repo.written)
	}
	if err := logic.ExecutarCategorizar("tx-3", "Mercado"); err != nil {
		t.Fatal(err)
	}
	if len(repo.written) != 1 || repo.written[0].sheet != "HOM" ||
		repo.written[0].col != models.ColumnCategoria || repo.written[0].value != "Mercado" {
		t.Errorf("escrita deveria cair na HOM coluna Categoria: %v", repo.written)
	}
	if _, err := logic.ProporCategorizar("tx-inexistente", "X"); err == nil {
		t.Error("IdParcela fora da DIF deveria falhar")
	}
	if _, err := logic.ProporCategorizar("tx-3", "  "); err == nil {
		t.Error("categoria vazia deveria falhar")
	}
}

func TestProporConciliarExigeCandidataIdentificada(t *testing.T) {
	logic, repo := escritaFixture()
	// Sem identificação: recusado mesmo havendo candidata única.
	if _, err := logic.ProporConciliar("tx-1", CandidataRef{}); err == nil {
		t.Fatal("conciliar sem identificar a candidata deveria ser recusado")
	}
	valor := 100.05
	p, err := logic.ProporConciliar("tx-1", CandidataRef{
		Descricao: "LOJA X 1/3", Data: "12/12/2026", Valor: &valor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.written) != 0 {
		t.Fatalf("proposta não pode escrever: %v", repo.written)
	}
	if err := logic.ExecutarConciliar(p); err != nil {
		t.Fatal(err)
	}
	if len(repo.written) != 1 || repo.written[0].sheet != "ES" ||
		repo.written[0].col != models.ColumnIdParcela || repo.written[0].value != "tx-1" {
		t.Errorf("conciliar deveria gravar o IdParcela na candidata da ES: %v", repo.written)
	}
	// Não-recorrente não concilia.
	if _, err := logic.ProporConciliar("tx-3", CandidataRef{IdParcela: "x"}); err == nil {
		t.Error("não-recorrente não deveria conciliar")
	}
}

func TestProporMoverBlocoPorCategoria(t *testing.T) {
	logic, repo := escritaFixture()
	p, err := logic.ProporMover("rejeitar", FiltrosLeitura{Categoria: "Transfers"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 2 || p.Soma != 800 || p.PorCategoria["Transfers"] != 800 {
		t.Errorf("bloco Transfers inesperado: total=%d soma=%.2f porCategoria=%v", p.Total, p.Soma, p.PorCategoria)
	}
	if p.Ignoradas != 1 {
		t.Errorf("linha sem IdParcela deveria contar como ignorada: %d", p.Ignoradas)
	}
	if len(repo.appended["REJ"]) != 0 {
		t.Fatal("proposta não pode escrever")
	}
	movidas, err := logic.ExecutarMover(p)
	if err != nil || movidas != 2 || len(repo.appended["REJ"]) != 2 {
		t.Errorf("executar deveria anexar 2 linhas na REJ: movidas=%d err=%v appended=%v", movidas, err, repo.appended)
	}
}

func TestProporImportarSoNaoRecorrentes(t *testing.T) {
	logic, repo := escritaFixture()
	p, err := logic.ProporMover("importar_nao_recorrente", FiltrosLeitura{Categoria: "Alimentação"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 1 || p.Itens[0].IdParcela != "tx-3" {
		t.Errorf("importar deveria selecionar só tx-3: %+v", p.Itens)
	}
	if _, err := logic.ExecutarMover(p); err != nil {
		t.Fatal(err)
	}
	if len(repo.appended["ES"]) != 1 {
		t.Errorf("importar deveria anexar na ES: %v", repo.appended)
	}
	// Parcelada por ids é recusada no importar.
	if _, err := logic.ProporMover("importar_nao_recorrente", FiltrosLeitura{}, []string{"tx-1"}, ""); err == nil {
		t.Error("importar parcelada deveria falhar")
	}
}

func TestProporMoverGuardrails(t *testing.T) {
	logic, _ := escritaFixture()
	if _, err := logic.ProporMover("rejeitar", FiltrosLeitura{}, nil, ""); err == nil {
		t.Error("bloco sem ids e sem filtro deveria ser recusado")
	}
	if _, err := logic.ProporMover("rejeitar", FiltrosLeitura{}, []string{"tx-3", "tx-sumiu"}, ""); err == nil {
		t.Error("id inexistente deveria abortar a proposta inteira")
	}
	if _, err := logic.ProporMover("rejeitar", FiltrosLeitura{Categoria: "Nada"}, nil, ""); err == nil {
		t.Error("seleção vazia deveria falhar")
	}
	p, err := logic.ProporMover("rejeitar", FiltrosLeitura{}, []string{"tx-1"}, TipoParceladas)
	if err != nil || p.Total != 1 {
		t.Errorf("rejeitar parcelada por id deveria funcionar: %v %+v", err, p)
	}
}
