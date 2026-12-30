# Servidor MCP de conciliação (issue #74)

Expõe as operações de conciliação como tools MCP para um agente operar a
rotina; o console fica como superfície de auditoria e revisão do ambíguo.

## Estado: Fase 1 (leitura) entregue; Fase 2 (escrita guardada) neste PR

| Tool | Entrada | Saída |
|---|---|---|
| `listar_pendencias` | filtros opcionais (`dono`, `banco`, `categoria`, `data_inicio`, `data_fim`) | DIF parceladas sem conciliação, com `idParcela`, valor, data, `numCandidatas` e `necessitaRevisao` |
| `buscar_candidatas` | `id_parcela` da DIF | candidatas da ES com `deltaValor` e `deltaDias`; `ambiguo=true` se não houver exatamente uma |
| `resumo_por_categoria` | filtros opcionais (período etc.) | totais por categoria, separando conciliado de pendente |
| `listar_nao_recorrentes` | filtros opcionais | DIF não-parceladas aguardando ES ou REJ |

Resources: `olivia://glossario` (termos do `CONTEXT.md`) e
`olivia://esquema-abas` (abas e colunas).

Guardrails da fase 1:

- **Nenhuma tool aceita `rowIndex`** — toda referência é `IdParcela`, e a
  saída também não expõe índice de linha.
- **Não existe caminho de escrita** (nem tool, nem flag). O matching é o
  determinístico do console (mesmo Dono/Banco/Conta, diferença de valor
  < R$ 5,00); tolerância é filtro de candidata, não autoridade de escrita.
- Par ambíguo (zero ou mais de uma candidata) vem marcado
  (`ambiguo`/`necessitaRevisao`) para revisão humana no console.
- **"1 candidata" não é match único no nível da compra.** Candidata é só
  mesmo dono/banco/conta com valor a menos de R$ 5,00, sem olhar lojista,
  parcela nem data — duas compras distintas podem gerar uma única candidata
  "errada". Contagem de candidatas nunca pode virar autorização de escrita
  na Fase 2; match para escrita exige identidade no nível da compra.

## Processamento (trazer transações novas) — opt-in, fora da Fase 1

A Fase 1 acima é somente-leitura e é o padrão. Com
`MCP_ENABLE_PROCESSAMENTO=true`, duas tools extras são registradas:

| Tool | Comportamento |
|---|---|
| `disparar_processamento` | Sem `confirmado=true` devolve só a proposta (dry-run). Confirmado, chama `POST /v1/executions/transactions` no olivia-api internamente (`OLIVIA_API_URL`, padrão `http://olivia-api:8080`), com os mesmos defaults do console (`start_date`/`exclude_categories` sobrescrevíveis). Se já houver Processamento rodando, devolve o conflito (409) com o `executionId` ativo, sem disparar outro. |
| `status_processamento` | Consulta o status pelo `execution_id`. |

Guardrails: cada disparo confirmado é registrado antes e depois num log de
auditoria append-only (`MCP_AUDIT_LOG`); no compose ele aponta para
`/app/data/mcp-audit.log`, num volume nomeado (`mcp_audit`), para a
auditoria sobreviver a deploy/recriação do container; se a auditoria não
puder ser escrita, o disparo é abortado. `start_date` posterior ao padrão
do console (2026-01-15) é recusada com erro: reescreveria a HOM só com
aquele recorte e linhas anteriores sairiam da DIF. As credenciais do
Pluggy ficam no olivia-api e nunca são expostas ao agente; a chamada interna
usa a confiança da rede Docker (quem autentica o browser em `/executions/` é
o nginx). Evolução ligada à #31: com o webhook do Pluggy, o Processamento
pode ser disparado por evento e a tool vira só o caminho manual.

## Fase 2 (escrita guardada) — opt-in

As tools de escrita só são registradas com `MCP_ENABLE_ESCRITA=true`; sem a
flag o servidor segue somente-leitura e elas nem aparecem em `tools/list`.

| Tool | Efeito |
|---|---|
| `categorizar` | grava `Categoria` da pendência (na HOM, endereçada por `IdParcela`) |
| `conciliar` | vincula a parcelada da DIF à candidata da ES **explicitamente identificada** (`id_parcela_candidata` ou `descricao_candidata`+`data_candidata`+`valor_candidata`, como devolvidos por `buscar_candidatas`), gravando o `IdParcela` nela |
| `rejeitar` | move pendências da DIF para a REJ — individual (`ids`) ou em bloco por filtro (dono/banco/categoria/período/`tipo`) |
| `importar_nao_recorrente` | move não-recorrentes da DIF para a ES — individual (`ids`) ou em bloco por filtro; é o caminho principal de zerar a DIF, cuja maior parte é transação avulsa, não parcela |

Contrato comum de escrita:

- **Dry-run por padrão**: sem `confirmado=true` a tool devolve só a
  proposta — conjunto exato afetado (lista de `IdParcela`, amostra das
  linhas), total, soma e soma por categoria — e um `propostaId`. Nada é
  escrito nem auditado.
- **Confirmação amarrada ao conjunto**: executar exige `confirmado=true` e
  o `proposta_id` do dry-run. A proposta é recalculada na confirmação e o
  hash comparado; se o conjunto mudou entre proposta e confirmação (linha
  sumiu, valor ou categoria mudou), a escrita **aborta** e um novo dry-run
  é necessário.
- **Bloco exige regra**: `rejeitar`/`importar_nao_recorrente` sem `ids` e
  sem nenhum filtro são recusados — "mover tudo" não é regra aprovada.
  Linhas sem `IdParcela` não têm identidade estável: são contadas em
  `ignoradasSemIdParcela` e nunca movidas. `IdParcela` duplicado no
  conjunto aborta a proposta.
- **`conciliar` nunca escolhe candidata**: sem identificação explícita, ou
  com identificação que casa com zero/mais de uma candidata, a tool recusa.
  "1 candidata" continua não sendo autorização de escrita (ver guardrails
  da Fase 1) — quem escolhe é o usuário, caso a caso.
- **Auditoria antes e depois** no mesmo log append-only do Processamento
  (`MCP_AUDIT_LOG`, volume no compose): ação, detalhe, `propostaId`, total,
  soma e a lista exata de `IdParcela`. Se o registro "antes" falhar, a
  escrita aborta. Erro no meio de um bloco registra quantas linhas já
  foram afetadas.
- Nenhuma tool aceita `rowIndex`, nem como argumento extra; a saída também
  não expõe índice de linha.

## Transportes

### stdio (agente local)

```bash
go run ./backend/cmd/olivia-mcp
```

Requer as mesmas variáveis de planilha do backend (`.env`). Exemplo de
configuração de cliente MCP:

```json
{
  "mcpServers": {
    "olivia-conciliacao": {
      "command": "go",
      "args": ["run", "./backend/cmd/olivia-mcp"],
      "cwd": "/caminho/para/Olivia-Conciliation"
    }
  }
}
```

### HTTP (consumidor remoto, ex.: n8n)

O backend principal serve `POST /mcp` (JSON-RPC), autenticado por
`X-Internal-Api-Key` com o valor de `INTERNAL_API_KEY`. Sem essa variável o
endpoint responde `503` — não há caminho não autenticado. O endpoint **não**
deve ser exposto pelo nginx; o acesso é só da rede Docker.

```bash
curl -X POST http://backend:8080/mcp \
  -H "X-Internal-Api-Key: $INTERNAL_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"listar_pendencias","arguments":{}}}'
```
