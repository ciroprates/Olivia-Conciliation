package service

import (
	"errors"
	"testing"

	"olivia-conciliation/backend/models"
)

func makeFullRow(data, descricao, valor, categoria, dono, banco, conta, recorrente, idParcela string) []interface{} {
	row := make([]interface{}, 10)
	row[models.ColumnData] = data
	row[models.ColumnDescricao] = descricao
	row[models.ColumnValor] = valor
	row[models.ColumnCategoria] = categoria
	row[models.ColumnDono] = dono
	row[models.ColumnBanco] = banco
	row[models.ColumnConta] = conta
	row[models.ColumnRecorrente] = recorrente
	row[models.ColumnIdParcela] = idParcela
	return row
}

var mcpHeader = []interface{}{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"}

// Cenário: uma pendência com candidata única, uma ambígua (duas compras do
// mesmo comerciante/conta/parcela — guardrail da #74), uma não-recorrente e
// uma ES já conciliada.
func mcpFixture(t *testing.T) *Logic {
	t.Helper()
	return newTestLogic(t, map[string][][]interface{}{
		"DIF": {
			mcpHeader,
			makeFullRow("10/12/2026", "LOJA X 1/3", "100,00", "Compras", "Alice", "BancoBR", "Corrente", "sim", "tx-1"),
			makeFullRow("11/12/2026", "LOJAS RIACHUELO 2/3", "63,04", "Compras", "Alice", "BancoBR", "Corrente", "sim", "tx-2"),
			makeFullRow("12/12/2026", "Mercado", "250,00", "Alimentação", "Alice", "BancoBR", "Corrente", "não", "tx-3"),
		},
		"ES": {
			mcpHeader,
			makeFullRow("12/12/2026", "LOJA X 1/3", "100,05", "Compras", "Alice", "BancoBR", "Corrente", "sim", ""),
			makeFullRow("11/12/2026", "LOJAS RIACHUELO 2/3", "63,04", "Compras", "Alice", "BancoBR", "Corrente", "sim", "synthetic-a"),
			makeFullRow("11/12/2026", "LOJAS RIACHUELO 2/3", "63,05", "Compras", "Alice", "BancoBR", "Corrente", "sim", "synthetic-b"),
			makeFullRow("05/12/2026", "Assinatura", "50,00", "Streaming", "Alice", "BancoBR", "Corrente", "não", "tx-real-9"),
		},
	})
}

func TestListarPendencias(t *testing.T) {
	pendencias, err := mcpFixture(t).ListarPendencias(FiltrosLeitura{})
	if err != nil {
		t.Fatal(err)
	}
	if len(pendencias) != 2 {
		t.Fatalf("esperava 2 pendências parceladas, veio %d", len(pendencias))
	}
	if pendencias[0].IdParcela != "tx-1" || pendencias[0].NumCandidatas != 1 || pendencias[0].NecessitaRevisao {
		t.Errorf("tx-1 deveria ter candidata única sem revisão: %+v", pendencias[0])
	}
	// Guardrail: duas compras iguais continuam duas candidatas e vão para revisão.
	if pendencias[1].IdParcela != "tx-2" || pendencias[1].NumCandidatas != 2 || !pendencias[1].NecessitaRevisao {
		t.Errorf("tx-2 ambígua deveria pedir revisão: %+v", pendencias[1])
	}
}

func TestListarPendenciasFiltroPeriodoEDono(t *testing.T) {
	logic := mcpFixture(t)
	got, err := logic.ListarPendencias(FiltrosLeitura{Dono: "bob"})
	if err != nil || len(got) != 0 {
		t.Errorf("filtro dono=bob deveria zerar: %v %v", got, err)
	}
	got, err = logic.ListarPendencias(FiltrosLeitura{DataInicio: "2026-12-11", DataFim: "2026-12-11"})
	if err != nil || len(got) != 1 || got[0].IdParcela != "tx-2" {
		t.Errorf("filtro de período deveria isolar tx-2: %v %v", got, err)
	}
}

func TestBuscarCandidatasDeltas(t *testing.T) {
	res, err := mcpFixture(t).BuscarCandidatas("tx-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Ambiguo || len(res.Candidatas) != 1 {
		t.Fatalf("esperava candidata única: %+v", res)
	}
	c := res.Candidatas[0]
	if c.DeltaValor != 0.05 {
		t.Errorf("deltaValor = %v, want 0.05", c.DeltaValor)
	}
	if c.DeltaDias == nil || *c.DeltaDias != 2 {
		t.Errorf("deltaDias = %v, want 2", c.DeltaDias)
	}
}

func TestBuscarCandidatasAmbiguoENaoEncontrada(t *testing.T) {
	logic := mcpFixture(t)
	res, err := logic.BuscarCandidatas("tx-2")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Ambiguo || len(res.Candidatas) != 2 {
		t.Errorf("par ambíguo deveria vir marcado: %+v", res)
	}
	if _, err := logic.BuscarCandidatas("tx-inexistente"); !errors.Is(err, ErrTransactionNotInDIF) {
		t.Errorf("esperava ErrTransactionNotInDIF, veio %v", err)
	}
	if _, err := logic.BuscarCandidatas("  "); !errors.Is(err, ErrEmptyIdParcela) {
		t.Errorf("esperava ErrEmptyIdParcela, veio %v", err)
	}
}

func TestListarNaoRecorrentes(t *testing.T) {
	got, err := mcpFixture(t).ListarNaoRecorrentes(FiltrosLeitura{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].IdParcela != "tx-3" || got[0].Categoria != "Alimentação" {
		t.Errorf("esperava só tx-3: %+v", got)
	}
}

func TestResumoPorCategoria(t *testing.T) {
	resumo, err := mcpFixture(t).ResumoPorCategoria(FiltrosLeitura{})
	if err != nil {
		t.Fatal(err)
	}
	porCat := map[string]ResumoCategoria{}
	for _, r := range resumo {
		porCat[r.Categoria] = r
	}
	if r := porCat["Streaming"]; r.TotalConciliado != 50 || r.QtdConciliado != 1 || r.QtdPendente != 0 {
		t.Errorf("Streaming conciliado errado: %+v", r)
	}
	if r := porCat["Compras"]; r.QtdPendente != 2 || r.TotalPendente != 163.04 || r.QtdConciliado != 0 {
		t.Errorf("Compras pendente errado (sintéticas não contam como conciliado): %+v", r)
	}
	if r := porCat["Alimentação"]; r.QtdPendente != 1 || r.TotalPendente != 250 {
		t.Errorf("Alimentação pendente errada: %+v", r)
	}
}
