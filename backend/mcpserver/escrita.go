package mcpserver

// Tools de escrita da Fase 2 do MCP (issue #74): categorizar, conciliar,
// rejeitar e importar_nao_recorrente.
//
// Guardrails, todos obrigatórios:
//   - Só existem com MCP_ENABLE_ESCRITA=true; sem a flag o servidor segue
//     somente-leitura (Fase 1) e as tools nem são registradas.
//   - Sem confirmado=true devolvem só a proposta (dry-run): conjunto exato
//     afetado, total, soma e soma por categoria, mais um proposta_id.
//   - Confirmar exige confirmado=true E o proposta_id do dry-run. A proposta
//     é recalculada na confirmação e o hash comparado: se o conjunto mudou
//     entre proposta e confirmação (linha sumiu, valor/categoria mudou), a
//     escrita aborta em vez de escrever no escuro.
//   - Toda referência é IdParcela; rowIndex continua recusado na entrada.
//   - Auditoria append-only antes e depois (mesmo log do Processamento);
//     se o registro "antes" falhar, nada é escrito.
//   - conciliar exige a candidata explicitamente identificada: "1 candidata"
//     nunca é autorização de escrita (ver docs/mcp.md).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"olivia-conciliation/backend/config"
	"olivia-conciliation/backend/service"
)

// Escrita executa as tools da Fase 2 sobre o service, com auditoria.
type Escrita struct {
	logic *service.Logic
	audit *auditLog
}

// EscritaFromConfig devolve o executor só com o opt-in ligado; nil mantém o
// servidor MCP somente-leitura.
func EscritaFromConfig(cfg config.Config, logic *service.Logic) *Escrita {
	if !cfg.MCPEnableEscrita {
		return nil
	}
	return &Escrita{logic: logic, audit: &auditLog{path: cfg.MCPAuditLog}}
}

const amostraMax = 50

// propostaID é o hash determinístico do conjunto afetado + detalhe da ação.
// Recalculado na confirmação: qualquer mudança no conjunto muda o hash.
func propostaID(p *service.PropostaEscrita) string {
	itens := make([]service.ItemEscrita, len(p.Itens))
	copy(itens, p.Itens)
	sort.Slice(itens, func(i, j int) bool { return itens[i].IdParcela < itens[j].IdParcela })
	canonico, _ := json.Marshal(struct {
		Acao    string
		Detalhe string
		Itens   []service.ItemEscrita
	}{p.Acao, p.Detalhe(), itens})
	soma := sha256.Sum256(canonico)
	return hex.EncodeToString(soma[:])[:16]
}

func idsDaProposta(p *service.PropostaEscrita) []string {
	ids := make([]string, 0, len(p.Itens))
	for _, item := range p.Itens {
		ids = append(ids, item.IdParcela)
	}
	return ids
}

// respostaProposta monta a saída do dry-run: resumo completo + amostra das
// linhas + lista exata de IdParcela afetados.
func respostaProposta(p *service.PropostaEscrita) map[string]interface{} {
	amostra := p.Itens
	truncada := false
	if len(amostra) > amostraMax {
		amostra = amostra[:amostraMax]
		truncada = true
	}
	return map[string]interface{}{
		"dryRun":                true,
		"acao":                  p.Acao,
		"detalhe":               p.Detalhe(),
		"propostaId":            propostaID(p),
		"total":                 p.Total,
		"soma":                  p.Soma,
		"porCategoria":          p.PorCategoria,
		"ignoradasSemIdParcela": p.Ignoradas,
		"ids":                   idsDaProposta(p),
		"amostra":               amostra,
		"amostraTruncada":       truncada,
		"mensagem":              "Nada foi escrito. Para executar exatamente este conjunto, repita a chamada com confirmado=true e o proposta_id acima; se o conjunto tiver mudado, a escrita aborta e um novo dry-run é necessário.",
	}
}

// executar aplica o contrato comum: dry-run sem confirmação; com
// confirmação, exige proposta_id igual ao recalculado, audita antes/depois
// e só então chama a escrita.
func (e *Escrita) executar(p *service.PropostaEscrita, confirmado bool, propostaIDInformado string, escrever func() (int, error)) (interface{}, error) {
	if !confirmado {
		return respostaProposta(p), nil
	}
	atual := propostaID(p)
	if propostaIDInformado == "" {
		return nil, fmt.Errorf("confirmado=true exige proposta_id do dry-run correspondente; rode primeiro sem confirmado para ver o conjunto exato")
	}
	if propostaIDInformado != atual {
		return nil, fmt.Errorf("o conjunto mudou entre a proposta e a confirmação (proposta_id %s != atual %s): escrita abortada, rode um novo dry-run e revise", propostaIDInformado, atual)
	}

	registro := map[string]interface{}{
		"acao":       p.Acao,
		"detalhe":    p.Detalhe(),
		"propostaId": atual,
		"total":      p.Total,
		"soma":       p.Soma,
		"ids":        idsDaProposta(p),
	}
	antes := map[string]interface{}{"fase": "solicitado"}
	for k, v := range registro {
		antes[k] = v
	}
	if err := e.audit.registrar(antes); err != nil {
		return nil, fmt.Errorf("auditoria indisponível, escrita abortada: %w", err)
	}

	afetadas, err := escrever()
	depois := map[string]interface{}{"fase": "concluido", "afetadas": afetadas}
	for k, v := range registro {
		depois[k] = v
	}
	if err != nil {
		depois["fase"] = "erro"
		depois["erro"] = err.Error()
	}
	_ = e.audit.registrar(depois)
	if err != nil {
		return nil, fmt.Errorf("escrita falhou após %d linha(s) afetada(s): %w", afetadas, err)
	}
	return map[string]interface{}{
		"executado":  true,
		"acao":       p.Acao,
		"detalhe":    p.Detalhe(),
		"propostaId": atual,
		"afetadas":   afetadas,
		"soma":       p.Soma,
		"ids":        idsDaProposta(p),
	}, nil
}

// --- argumentos ---

type categorizarArgs struct {
	IdParcela  string `json:"id_parcela"`
	Categoria  string `json:"categoria"`
	Confirmado bool   `json:"confirmado"`
	PropostaID string `json:"proposta_id"`
}

func (e *Escrita) categorizar(args categorizarArgs) (interface{}, error) {
	p, err := e.logic.ProporCategorizar(args.IdParcela, args.Categoria)
	if err != nil {
		return nil, err
	}
	return e.executar(p, args.Confirmado, args.PropostaID, func() (int, error) {
		return 1, e.logic.ExecutarCategorizar(args.IdParcela, args.Categoria)
	})
}

type conciliarArgs struct {
	IdParcela          string   `json:"id_parcela"`
	IdParcelaCandidata string   `json:"id_parcela_candidata"`
	DescricaoCandidata string   `json:"descricao_candidata"`
	DataCandidata      string   `json:"data_candidata"`
	ValorCandidata     *float64 `json:"valor_candidata"`
	Confirmado         bool     `json:"confirmado"`
	PropostaID         string   `json:"proposta_id"`
}

func (e *Escrita) conciliar(args conciliarArgs) (interface{}, error) {
	candidata := service.CandidataRef{
		IdParcela: args.IdParcelaCandidata,
		Descricao: args.DescricaoCandidata,
		Data:      args.DataCandidata,
		Valor:     args.ValorCandidata,
	}
	p, err := e.logic.ProporConciliar(args.IdParcela, candidata)
	if err != nil {
		return nil, err
	}
	return e.executar(p, args.Confirmado, args.PropostaID, func() (int, error) {
		return 1, e.logic.ExecutarConciliar(p)
	})
}

type moverArgs struct {
	filtrosArgs
	IDs        []string `json:"ids"`
	Tipo       string   `json:"tipo"`
	Confirmado bool     `json:"confirmado"`
	PropostaID string   `json:"proposta_id"`
}

func (e *Escrita) mover(acao string, args moverArgs) (interface{}, error) {
	p, err := e.logic.ProporMover(acao, args.paraFiltros(), args.IDs, args.Tipo)
	if err != nil {
		return nil, err
	}
	return e.executar(p, args.Confirmado, args.PropostaID, func() (int, error) {
		return e.logic.ExecutarMover(p)
	})
}

// --- definições das tools ---

func escritaToolDefinitions() []map[string]interface{} {
	str := map[string]interface{}{"type": "string"}
	confirmacao := map[string]interface{}{
		"confirmado":  map[string]interface{}{"type": "boolean", "description": "Confirmação explícita do usuário; sem true devolve só a proposta (dry-run) e nada é escrito"},
		"proposta_id": map[string]interface{}{"type": "string", "description": "propostaId retornado pelo dry-run; obrigatório com confirmado=true. Se o conjunto mudou, a escrita aborta"},
	}
	comConfirmacao := func(props map[string]interface{}) map[string]interface{} {
		for k, v := range confirmacao {
			props[k] = v
		}
		return props
	}
	blocoProps := func() map[string]interface{} {
		return comConfirmacao(map[string]interface{}{
			"ids":         map[string]interface{}{"type": "array", "items": str, "description": "Lista exata de IdParcela afetados (alternativa ao filtro)"},
			"dono":        str,
			"banco":       str,
			"categoria":   str,
			"data_inicio": map[string]interface{}{"type": "string", "description": "Data inicial do período (AAAA-MM-DD ou DD/MM/AAAA)"},
			"data_fim":    map[string]interface{}{"type": "string", "description": "Data final do período (AAAA-MM-DD ou DD/MM/AAAA)"},
			"tipo":        map[string]interface{}{"type": "string", "enum": []string{"parceladas", "nao_recorrentes", "todas"}},
		})
	}
	anotacoes := map[string]interface{}{"readOnlyHint": false, "destructiveHint": true}
	return []map[string]interface{}{
		{
			"name":        "categorizar",
			"description": "Define a categoria de uma pendência da DIF pelo IdParcela (grava na HOM). Sem confirmado=true devolve a proposta (categoria atual -> nova); confirmar exige proposta_id do dry-run.",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": comConfirmacao(map[string]interface{}{
					"id_parcela": str,
					"categoria":  map[string]interface{}{"type": "string", "description": "Categoria nova"},
				}),
				"required":             []string{"id_parcela", "categoria"},
				"additionalProperties": false,
			},
			"annotations": anotacoes,
		},
		{
			"name":        "conciliar",
			"description": "Vincula uma pendência parcelada da DIF à candidata da ES explicitamente identificada (id_parcela_candidata ou descricao_candidata+data_candidata+valor_candidata, como devolvidos por buscar_candidatas). Nunca escolhe candidata sozinha: '1 candidata' não é autorização de escrita. Sem confirmado=true devolve a proposta; confirmar exige proposta_id do dry-run.",
			"inputSchema": map[string]interface{}{
				"type": "object",
				"properties": comConfirmacao(map[string]interface{}{
					"id_parcela":           str,
					"id_parcela_candidata": map[string]interface{}{"type": "string", "description": "IdParcela atual da candidata na ES (vazio/synthetic-* em pendentes)"},
					"descricao_candidata":  str,
					"data_candidata":       str,
					"valor_candidata":      map[string]interface{}{"type": "number"},
				}),
				"required":             []string{"id_parcela"},
				"additionalProperties": false,
			},
			"annotations": anotacoes,
		},
		{
			"name":        "rejeitar",
			"description": "Move pendências da DIF para a REJ, individual (ids com um IdParcela) ou em bloco por filtro aprovado (dono/banco/categoria/período/tipo). Sem confirmado=true devolve a proposta com total, soma, soma por categoria e amostra das linhas; confirmar exige proposta_id do dry-run e aborta se o conjunto mudou.",
			"inputSchema": map[string]interface{}{
				"type":                 "object",
				"properties":           blocoProps(),
				"additionalProperties": false,
			},
			"annotations": anotacoes,
		},
		{
			"name":        "importar_nao_recorrente",
			"description": "Move transações não-recorrentes da DIF para a ES (gasto legítimo confirmado), individual (ids) ou em bloco por filtro aprovado (dono/banco/categoria/período). Sem confirmado=true devolve a proposta com total, soma, soma por categoria e amostra das linhas; confirmar exige proposta_id do dry-run e aborta se o conjunto mudou.",
			"inputSchema": map[string]interface{}{
				"type":                 "object",
				"properties":           blocoProps(),
				"additionalProperties": false,
			},
			"annotations": anotacoes,
		},
	}
}
