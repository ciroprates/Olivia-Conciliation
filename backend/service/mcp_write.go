package service

// Escritas da Fase 2 do servidor MCP (issue #74).
//
// Contrato (mesmo da Fase 1, agora com escrita guardada): nenhuma referência
// é rowIndex — toda transação é identificada pelo IdParcela, resolvido
// internamente no momento da escrita. Cada operação é primeiro uma proposta
// (Propor*) que descreve exatamente o conjunto afetado; a execução
// (Executar*) só acontece sobre uma proposta recém-recalculada pelo chamador,
// que compara o conjunto com o aprovado no dry-run e aborta se mudou.
//
// O matching continua sendo filtro de candidata, não autoridade de escrita:
// conciliar exige a candidata explicitamente identificada pelo chamador e
// nunca escolhe "a única candidata" por conta própria.

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"olivia-conciliation/backend/models"
)

// ItemEscrita descreve uma linha afetada por uma proposta de escrita, sem
// expor índice de linha.
type ItemEscrita struct {
	IdParcela  string  `json:"idParcela"`
	Descricao  string  `json:"descricao"`
	Categoria  string  `json:"categoria"`
	Data       string  `json:"data"`
	Valor      float64 `json:"valor"`
	Recorrente bool    `json:"recorrente"`
}

// PropostaEscrita é o conjunto exato que uma escrita afetaria. Os campos
// internos (linhas brutas, índices) nunca são serializados: servem só para
// executar a proposta recém-recalculada sem reler a planilha.
type PropostaEscrita struct {
	Acao         string             `json:"acao"`
	Itens        []ItemEscrita      `json:"itens"`
	Total        int                `json:"total"`
	Soma         float64            `json:"soma"`
	PorCategoria map[string]float64 `json:"porCategoria"`
	// Ignoradas conta linhas que casaram com o filtro mas não têm IdParcela
	// (sem identidade estável não há escrita segura por referência).
	Ignoradas int `json:"ignoradasSemIdParcela"`

	linhasBrutas [][]interface{}
	indicesES    []int // só conciliar: linha da candidata na ES
	detalhe      string
}

// Detalhe devolve a descrição curta da proposta (ex.: categoria nova,
// candidata escolhida), usada no hash de confirmação e na auditoria.
func (p *PropostaEscrita) Detalhe() string { return p.detalhe }

func novoItem(t models.Transaction) ItemEscrita {
	return ItemEscrita{
		IdParcela:  strings.TrimSpace(t.IdParcela),
		Descricao:  t.Descricao,
		Categoria:  t.Categoria,
		Data:       t.Data,
		Valor:      t.Valor,
		Recorrente: t.Recorrente,
	}
}

func (p *PropostaEscrita) fechar() *PropostaEscrita {
	p.Total = len(p.Itens)
	p.PorCategoria = make(map[string]float64)
	for _, item := range p.Itens {
		p.Soma += item.Valor
		categoria := strings.TrimSpace(item.Categoria)
		if categoria == "" {
			categoria = "(sem categoria)"
		}
		p.PorCategoria[categoria] += item.Valor
	}
	p.Soma = math.Round(p.Soma*100) / 100
	for categoria := range p.PorCategoria {
		p.PorCategoria[categoria] = math.Round(p.PorCategoria[categoria]*100) / 100
	}
	return p
}

// linhasDIF lê a DIF uma vez devolvendo transações e linhas brutas alinhadas.
func (l *Logic) linhasDIF() ([]models.Transaction, [][]interface{}, error) {
	rows, err := l.repo.FetchRows(l.cfg.SheetDIF)
	if err != nil {
		return nil, nil, err
	}
	transacoes := make([]models.Transaction, 0, len(rows))
	brutas := make([][]interface{}, 0, len(rows))
	for i := 1; i < len(rows); i++ {
		if l.parser.IsEmpty(rows[i]) {
			continue
		}
		transacoes = append(transacoes, l.parser.ParseTransaction(i, rows[i], "DIF"))
		brutas = append(brutas, rows[i])
	}
	return transacoes, brutas, nil
}

func (l *Logic) encontrarNaDIF(idParcela string) (models.Transaction, []interface{}, error) {
	alvo := strings.TrimSpace(idParcela)
	if alvo == "" {
		return models.Transaction{}, nil, ErrEmptyIdParcela
	}
	transacoes, brutas, err := l.linhasDIF()
	if err != nil {
		return models.Transaction{}, nil, err
	}
	var encontrada *models.Transaction
	var bruta []interface{}
	for i := range transacoes {
		if strings.TrimSpace(transacoes[i].IdParcela) == alvo {
			if encontrada != nil {
				return models.Transaction{}, nil, fmt.Errorf("IdParcela %q duplicado na DIF: identidade ambígua, escrita recusada", alvo)
			}
			encontrada = &transacoes[i]
			bruta = brutas[i]
		}
	}
	if encontrada == nil {
		return models.Transaction{}, nil, ErrTransactionNotInDIF
	}
	return *encontrada, bruta, nil
}

// --- categorizar ---

// ProporCategorizar valida a pendência e a categoria nova sem escrever.
func (l *Logic) ProporCategorizar(idParcela, novaCategoria string) (*PropostaEscrita, error) {
	novaCategoria = strings.TrimSpace(novaCategoria)
	if novaCategoria == "" {
		return nil, errors.New("categoria é obrigatória")
	}
	t, _, err := l.encontrarNaDIF(idParcela)
	if err != nil {
		return nil, err
	}
	// A escrita cai na HOM (ver ADR 0004); confirma já na proposta que a
	// linha existe lá, para o dry-run não aprovar algo inexequível.
	if _, err := l.findHOMRowByIdParcela(t.IdParcela); err != nil {
		return nil, err
	}
	p := &PropostaEscrita{
		Acao:    "categorizar",
		Itens:   []ItemEscrita{novoItem(t)},
		detalhe: fmt.Sprintf("categoria %q -> %q", t.Categoria, novaCategoria),
	}
	return p.fechar(), nil
}

// ExecutarCategorizar grava a categoria na HOM, endereçada por IdParcela.
func (l *Logic) ExecutarCategorizar(idParcela, novaCategoria string) error {
	return l.UpdateDifCategory(strings.TrimSpace(idParcela), strings.TrimSpace(novaCategoria))
}

// --- conciliar ---

// CandidataRef identifica explicitamente a candidata escolhida da ES.
// Pendentes da ES frequentemente não têm IdParcela real (vazio ou
// synthetic-*), então a identidade pode ser a impressão digital completa
// (descricao+data+valor, dentro do mesmo dono/banco/conta do matching).
type CandidataRef struct {
	IdParcela string
	Descricao string
	Data      string
	Valor     *float64
}

func (r CandidataRef) identificada() bool {
	if strings.TrimSpace(r.IdParcela) != "" {
		return true
	}
	return strings.TrimSpace(r.Descricao) != "" && strings.TrimSpace(r.Data) != "" && r.Valor != nil
}

func (r CandidataRef) casa(es models.Transaction) bool {
	if id := strings.TrimSpace(r.IdParcela); id != "" && strings.TrimSpace(es.IdParcela) != id {
		return false
	}
	if d := strings.TrimSpace(r.Descricao); d != "" && !strings.EqualFold(strings.TrimSpace(es.Descricao), d) {
		return false
	}
	if d := strings.TrimSpace(r.Data); d != "" && strings.TrimSpace(es.Data) != d {
		return false
	}
	if r.Valor != nil && math.Abs(es.Valor-*r.Valor) > 0.005 {
		return false
	}
	return true
}

// resolverCandidata localiza exatamente uma candidata pendente da ES que
// satisfaz o matching com a referência e a identificação explícita. Zero ou
// mais de uma é erro: a tool nunca desempata por conta própria.
func (l *Logic) resolverCandidata(ref models.Transaction, candidata CandidataRef) (models.Transaction, error) {
	if !candidata.identificada() {
		return models.Transaction{}, errors.New("candidata precisa ser identificada explicitamente (id_parcela_candidata ou descricao+data+valor): contagem de candidatas não é autorização de escrita")
	}
	pendentes, err := l.candidatasES()
	if err != nil {
		return models.Transaction{}, err
	}
	var achadas []models.Transaction
	for _, es := range pendentes {
		if isMatch(ref, es) && candidata.casa(es) {
			achadas = append(achadas, es)
		}
	}
	switch len(achadas) {
	case 1:
		return achadas[0], nil
	case 0:
		return models.Transaction{}, errors.New("nenhuma candidata pendente da ES corresponde à identificação informada para esta pendência")
	default:
		return models.Transaction{}, fmt.Errorf("%d candidatas correspondem à identificação informada: identidade ambígua, refine a identificação ou resolva no console", len(achadas))
	}
}

// ProporConciliar valida referência parcelada + candidata escolhida.
func (l *Logic) ProporConciliar(idParcela string, candidata CandidataRef) (*PropostaEscrita, error) {
	ref, _, err := l.encontrarNaDIF(idParcela)
	if err != nil {
		return nil, err
	}
	if !ref.Recorrente {
		return nil, errors.New("pendência não é parcelada: use importar_nao_recorrente ou rejeitar")
	}
	es, err := l.resolverCandidata(ref, candidata)
	if err != nil {
		return nil, err
	}
	p := &PropostaEscrita{
		Acao:      "conciliar",
		Itens:     []ItemEscrita{novoItem(ref)},
		indicesES: []int{es.RowIndex},
		detalhe: fmt.Sprintf("vincular à candidata da ES %q %s %.2f (idParcela atual %q)",
			es.Descricao, es.Data, es.Valor, strings.TrimSpace(es.IdParcela)),
	}
	return p.fechar(), nil
}

// ExecutarConciliar grava o IdParcela da referência na linha da candidata
// resolvida na proposta recém-recalculada (mesmo efeito do Accept do console).
func (l *Logic) ExecutarConciliar(p *PropostaEscrita) error {
	if p.Acao != "conciliar" || len(p.Itens) != 1 || len(p.indicesES) != 1 {
		return errors.New("proposta de conciliação inválida")
	}
	return l.repo.WriteCell(l.cfg.SheetES, p.indicesES[0], models.ColumnIdParcela, p.Itens[0].IdParcela)
}

// --- rejeitar / importar em bloco ---

// Tipos de seleção em bloco.
const (
	TipoParceladas     = "parceladas"
	TipoNaoRecorrentes = "nao_recorrentes"
	TipoTodas          = "todas"
)

func filtroVazio(f FiltrosLeitura) bool {
	return strings.TrimSpace(f.Dono) == "" && strings.TrimSpace(f.Banco) == "" &&
		strings.TrimSpace(f.Categoria) == "" && strings.TrimSpace(f.DataInicio) == "" &&
		strings.TrimSpace(f.DataFim) == ""
}

// ProporMover seleciona o conjunto de linhas da DIF para rejeitar (REJ) ou
// importar (ES, só não-recorrentes), por lista exata de IdParcela ou por
// filtro. Sem lista e sem filtro recusa: bloco "tudo" não é regra aprovada.
func (l *Logic) ProporMover(acao string, f FiltrosLeitura, ids []string, tipo string) (*PropostaEscrita, error) {
	if acao != "rejeitar" && acao != "importar_nao_recorrente" {
		return nil, fmt.Errorf("ação de bloco desconhecida: %q", acao)
	}
	if tipo == "" {
		tipo = TipoTodas
		if acao == "importar_nao_recorrente" {
			tipo = TipoNaoRecorrentes
		}
	}
	switch tipo {
	case TipoParceladas, TipoNaoRecorrentes, TipoTodas:
	default:
		return nil, fmt.Errorf("tipo inválido %q: use parceladas, nao_recorrentes ou todas", tipo)
	}
	if acao == "importar_nao_recorrente" && tipo != TipoNaoRecorrentes {
		return nil, errors.New("importar_nao_recorrente só move não-recorrentes; parceladas vão por conciliar/rejeitar")
	}

	queridos := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			queridos[id] = true
		}
	}
	if len(queridos) == 0 && filtroVazio(f) {
		return nil, errors.New("informe ids (lista exata de IdParcela) ou ao menos um filtro (dono/banco/categoria/período): bloco sem regra não é executado")
	}

	transacoes, brutas, err := l.linhasDIF()
	if err != nil {
		return nil, err
	}

	p := &PropostaEscrita{Acao: acao}
	vistos := make(map[string]bool)
	for i, t := range transacoes {
		if t.Dono == "" && t.Valor == 0 {
			continue
		}
		if tipo == TipoParceladas && !t.Recorrente {
			continue
		}
		if tipo == TipoNaoRecorrentes && t.Recorrente {
			continue
		}
		id := strings.TrimSpace(t.IdParcela)
		if len(queridos) > 0 {
			if !queridos[id] {
				continue
			}
		} else if !f.aceita(t) {
			continue
		}
		if id == "" {
			p.Ignoradas++
			continue
		}
		if vistos[id] {
			return nil, fmt.Errorf("IdParcela %q duplicado no conjunto selecionado: identidade ambígua, escrita recusada", id)
		}
		vistos[id] = true
		p.Itens = append(p.Itens, novoItem(t))
		p.linhasBrutas = append(p.linhasBrutas, brutas[i])
	}

	if len(queridos) > 0 {
		var faltando []string
		for id := range queridos {
			if !vistos[id] {
				faltando = append(faltando, id)
			}
		}
		if len(faltando) > 0 {
			sort.Strings(faltando)
			return nil, fmt.Errorf("IdParcela não encontrado na DIF (ou fora do tipo %s): %s", tipo, strings.Join(faltando, ", "))
		}
	}
	if len(p.Itens) == 0 {
		return nil, errors.New("nenhuma linha da DIF corresponde à seleção")
	}
	destino := "REJ"
	if acao == "importar_nao_recorrente" {
		destino = "ES"
	}
	p.detalhe = fmt.Sprintf("mover %d linha(s) da DIF para %s (tipo %s)", len(p.Itens), destino, tipo)
	return p.fechar(), nil
}

// ExecutarMover anexa as linhas brutas da proposta recém-recalculada no
// destino. A fórmula da DIF remove cada linha sozinha no recálculo (ver
// #41/#23). Em erro no meio, devolve quantas já foram movidas.
func (l *Logic) ExecutarMover(p *PropostaEscrita) (int, error) {
	destino := l.cfg.SheetREJ
	if p.Acao == "importar_nao_recorrente" {
		destino = l.cfg.SheetES
	} else if p.Acao != "rejeitar" {
		return 0, fmt.Errorf("proposta de bloco inválida: %q", p.Acao)
	}
	movidas := 0
	for _, linha := range p.linhasBrutas {
		if err := l.repo.AppendRow(destino, linha); err != nil {
			return movidas, err
		}
		movidas++
	}
	return movidas, nil
}
