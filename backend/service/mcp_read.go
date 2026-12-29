package service

// Leituras da Fase 1 do servidor MCP (issue #74).
//
// Contrato: nenhuma função aqui escreve na planilha e nenhuma referência é
// rowIndex — toda transação é identificada pelo IdParcela (identidade estável,
// ver CONTEXT.md). O matching continua sendo o determinístico já usado pelo
// console (isMatch); tolerância é filtro de candidata, não autoridade de
// escrita, e par ambíguo é sinalizado para revisão em vez de resolvido.

import (
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"olivia-conciliation/backend/models"
)

// ErrTransactionNotInDIF sinaliza que nenhuma linha parcelada da DIF tem o
// IdParcela pedido (ex.: já foi conciliada/rejeitada ou a HOM foi reescrita).
var ErrTransactionNotInDIF = errors.New("transaction not found in DIF")

// FiltrosLeitura são os filtros opcionais das tools de leitura do MCP.
// Datas aceitam "2006-01-02" ou "02/01/2006".
type FiltrosLeitura struct {
	Dono       string
	Banco      string
	Categoria  string
	DataInicio string
	DataFim    string
}

// Pendencia é uma linha parcelada da DIF aguardando conciliação.
type Pendencia struct {
	IdParcela        string  `json:"idParcela"`
	Dono             string  `json:"dono"`
	Banco            string  `json:"banco"`
	Conta            string  `json:"conta"`
	Descricao        string  `json:"descricao"`
	Categoria        string  `json:"categoria"`
	Data             string  `json:"data"`
	Valor            float64 `json:"valor"`
	NumCandidatas    int     `json:"numCandidatas"`
	NecessitaRevisao bool    `json:"necessitaRevisao"`
}

// Candidata é uma Transação Pendente da ES que satisfaz o matching
// determinístico com a referência, com os deltas em relação a ela.
type Candidata struct {
	Descricao  string  `json:"descricao"`
	Categoria  string  `json:"categoria"`
	Data       string  `json:"data"`
	Valor      float64 `json:"valor"`
	IdParcela  string  `json:"idParcela,omitempty"` // vazio ou synthetic-* numa pendente
	DeltaValor float64 `json:"deltaValor"`          // candidata - referência
	DeltaDias  *int    `json:"deltaDias"`           // candidata - referência; null se alguma data não parseia
}

// CandidatasResult é a saída de BuscarCandidatas.
type CandidatasResult struct {
	Referencia Pendencia   `json:"referencia"`
	Candidatas []Candidata `json:"candidatas"`
	// Ambiguo é true quando não há exatamente uma candidata: zero ou mais de
	// uma. Par ambíguo vai para revisão humana, nunca para escrita automática.
	Ambiguo bool `json:"ambiguo"`
}

// NaoRecorrente é uma linha não-parcelada da DIF aguardando ES ou REJ.
type NaoRecorrente struct {
	IdParcela string  `json:"idParcela"`
	Dono      string  `json:"dono"`
	Banco     string  `json:"banco"`
	Conta     string  `json:"conta"`
	Descricao string  `json:"descricao"`
	Categoria string  `json:"categoria"`
	Data      string  `json:"data"`
	Valor     float64 `json:"valor"`
}

// ResumoCategoria agrega totais por categoria, separando conciliado (ES com
// IdParcela real) de pendente (linhas da DIF).
type ResumoCategoria struct {
	Categoria       string  `json:"categoria"`
	TotalConciliado float64 `json:"totalConciliado"`
	QtdConciliado   int     `json:"qtdConciliado"`
	TotalPendente   float64 `json:"totalPendente"`
	QtdPendente     int     `json:"qtdPendente"`
}

var layoutsData = []string{"2006-01-02", "02/01/2006", "02-01-2006", "2006/01/02", time.RFC3339}

func parseData(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range layoutsData {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func (f FiltrosLeitura) aceita(t models.Transaction) bool {
	if f.Dono != "" && !strings.EqualFold(strings.TrimSpace(t.Dono), strings.TrimSpace(f.Dono)) {
		return false
	}
	if f.Banco != "" && !strings.EqualFold(strings.TrimSpace(t.Banco), strings.TrimSpace(f.Banco)) {
		return false
	}
	if f.Categoria != "" && !strings.EqualFold(strings.TrimSpace(t.Categoria), strings.TrimSpace(f.Categoria)) {
		return false
	}
	if f.DataInicio != "" || f.DataFim != "" {
		data, ok := parseData(t.Data)
		if !ok {
			return false
		}
		if inicio, ok := parseData(f.DataInicio); f.DataInicio != "" && ok && data.Before(inicio) {
			return false
		}
		if fim, ok := parseData(f.DataFim); f.DataFim != "" && ok && data.After(fim) {
			return false
		}
	}
	return true
}

func (l *Logic) transacoes(sheet string) ([]models.Transaction, error) {
	rows, err := l.repo.FetchRows(sheet)
	if err != nil {
		return nil, err
	}
	out := make([]models.Transaction, 0, len(rows))
	for i := 1; i < len(rows); i++ {
		if l.parser.IsEmpty(rows[i]) {
			continue
		}
		out = append(out, l.parser.ParseTransaction(i, rows[i], sheet))
	}
	return out, nil
}

func (l *Logic) candidatasES() ([]models.Transaction, error) {
	es, err := l.transacoes(l.cfg.SheetES)
	if err != nil {
		return nil, err
	}
	out := make([]models.Transaction, 0)
	for _, t := range es {
		if l.parser.IsPending(t) {
			out = append(out, t)
		}
	}
	return out, nil
}

func contarCandidatas(dif models.Transaction, candidatas []models.Transaction) int {
	n := 0
	for _, es := range candidatas {
		if isMatch(dif, es) {
			n++
		}
	}
	return n
}

func paraPendencia(dif models.Transaction, numCandidatas int) Pendencia {
	return Pendencia{
		IdParcela:        dif.IdParcela,
		Dono:             dif.Dono,
		Banco:            dif.Banco,
		Conta:            dif.Conta,
		Descricao:        dif.Descricao,
		Categoria:        dif.Categoria,
		Data:             dif.Data,
		Valor:            dif.Valor,
		NumCandidatas:    numCandidatas,
		NecessitaRevisao: numCandidatas != 1,
	}
}

// ListarPendencias devolve as DIF parceladas sem conciliação, com o número de
// candidatas de cada uma pelo matching determinístico.
func (l *Logic) ListarPendencias(f FiltrosLeitura) ([]Pendencia, error) {
	dif, err := l.transacoes(l.cfg.SheetDIF)
	if err != nil {
		return nil, err
	}
	candidatas, err := l.candidatasES()
	if err != nil {
		return nil, err
	}

	out := make([]Pendencia, 0)
	for _, t := range dif {
		if !t.Recorrente || (t.Dono == "" && t.Valor == 0) || !f.aceita(t) {
			continue
		}
		out = append(out, paraPendencia(t, contarCandidatas(t, candidatas)))
	}
	return out, nil
}

// BuscarCandidatas localiza a referência na DIF pelo IdParcela e devolve as
// candidatas da ES com delta de valor e de dias.
func (l *Logic) BuscarCandidatas(idParcela string) (*CandidatasResult, error) {
	alvo := strings.TrimSpace(idParcela)
	if alvo == "" {
		return nil, ErrEmptyIdParcela
	}

	dif, err := l.transacoes(l.cfg.SheetDIF)
	if err != nil {
		return nil, err
	}
	var ref *models.Transaction
	for i := range dif {
		if dif[i].Recorrente && strings.TrimSpace(dif[i].IdParcela) == alvo {
			ref = &dif[i]
			break
		}
	}
	if ref == nil {
		return nil, ErrTransactionNotInDIF
	}

	pendentes, err := l.candidatasES()
	if err != nil {
		return nil, err
	}

	dataRef, okRef := parseData(ref.Data)
	candidatas := make([]Candidata, 0)
	for _, es := range pendentes {
		if !isMatch(*ref, es) {
			continue
		}
		c := Candidata{
			Descricao:  es.Descricao,
			Categoria:  es.Categoria,
			Data:       es.Data,
			Valor:      es.Valor,
			IdParcela:  es.IdParcela,
			DeltaValor: math.Round((es.Valor-ref.Valor)*100) / 100,
		}
		if dataES, ok := parseData(es.Data); ok && okRef {
			dias := int(dataES.Sub(dataRef).Hours() / 24)
			c.DeltaDias = &dias
		}
		candidatas = append(candidatas, c)
	}
	sort.Slice(candidatas, func(i, j int) bool {
		return math.Abs(candidatas[i].DeltaValor) < math.Abs(candidatas[j].DeltaValor)
	})

	return &CandidatasResult{
		Referencia: paraPendencia(*ref, len(candidatas)),
		Candidatas: candidatas,
		Ambiguo:    len(candidatas) != 1,
	}, nil
}

// ListarNaoRecorrentes devolve as DIF sem parcela, aguardando ES ou REJ.
func (l *Logic) ListarNaoRecorrentes(f FiltrosLeitura) ([]NaoRecorrente, error) {
	dif, err := l.transacoes(l.cfg.SheetDIF)
	if err != nil {
		return nil, err
	}
	out := make([]NaoRecorrente, 0)
	for _, t := range dif {
		if t.Recorrente || !f.aceita(t) {
			continue
		}
		out = append(out, NaoRecorrente{
			IdParcela: t.IdParcela,
			Dono:      t.Dono,
			Banco:     t.Banco,
			Conta:     t.Conta,
			Descricao: t.Descricao,
			Categoria: t.Categoria,
			Data:      t.Data,
			Valor:     t.Valor,
		})
	}
	return out, nil
}

// ResumoPorCategoria soma, por categoria, o conciliado (ES com IdParcela real)
// e o pendente (DIF), opcionalmente restrito ao período.
func (l *Logic) ResumoPorCategoria(f FiltrosLeitura) ([]ResumoCategoria, error) {
	es, err := l.transacoes(l.cfg.SheetES)
	if err != nil {
		return nil, err
	}
	dif, err := l.transacoes(l.cfg.SheetDIF)
	if err != nil {
		return nil, err
	}

	porCategoria := make(map[string]*ResumoCategoria)
	pegar := func(categoria string) *ResumoCategoria {
		categoria = strings.TrimSpace(categoria)
		if categoria == "" {
			categoria = "(sem categoria)"
		}
		r, ok := porCategoria[categoria]
		if !ok {
			r = &ResumoCategoria{Categoria: categoria}
			porCategoria[categoria] = r
		}
		return r
	}

	for _, t := range es {
		id := strings.ToLower(strings.TrimSpace(t.IdParcela))
		if id == "" || strings.HasPrefix(id, "synthetic") || !f.aceita(t) {
			continue
		}
		r := pegar(t.Categoria)
		r.TotalConciliado += t.Valor
		r.QtdConciliado++
	}
	for _, t := range dif {
		if (t.Dono == "" && t.Valor == 0) || !f.aceita(t) {
			continue
		}
		r := pegar(t.Categoria)
		r.TotalPendente += t.Valor
		r.QtdPendente++
	}

	out := make([]ResumoCategoria, 0, len(porCategoria))
	for _, r := range porCategoria {
		r.TotalConciliado = math.Round(r.TotalConciliado*100) / 100
		r.TotalPendente = math.Round(r.TotalPendente*100) / 100
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Categoria < out[j].Categoria })
	return out, nil
}
