# Máquina de estados

Toda mudança de estado acontece no núcleo, numa transação SQLite, e gera um evento `workspace.transition` ou `node.transition` no journal ([events.md](events.md)). Uma transição que não está nestas tabelas é um bug, e o núcleo a recusa com erro.

O espelhamento no tracker (labels e comentário) acontece **depois** do commit da transação, de forma idempotente. Se o tracker falhar, o Kluzo tenta de novo, mas o estado do Kluzo não volta atrás.

## Workspace

```
refining → awaiting_approval → approved → running → closing → ready_to_merge → merged → archived
    ▲              │                         │  ▲
    └── rejected ──┘                     pause  resume
                                             ▼  │
                                           paused
qualquer estado ativo ── cancel ──► cancelled
qualquer estado ativo ── erro irrecuperável ──► failed
```

| De | Para | Gatilho | Condição | Efeito |
|---|---|---|---|---|
| — | `refining` | `kluzo workspace create` / web | milestone existe e sem workspace ativo | cria a branch `milestone/<nome>`; inicia o flow `upstream` |
| — | `awaiting_approval` | `kluzo plan` com plano escrito à mão (v0.1) | milestone existe e sem workspace ativo; plano válido | cria a branch `milestone/<nome>`; registra a proposta de plano |
| `refining` | `awaiting_approval` | flow `upstream` chega na etapa `approval` | resultado do planner válido | gera a proposta de plano; item na Inbox |
| `awaiting_approval` | `refining` | humano recusa algum item | — | devolve ao planner com os comentários |
| `awaiting_approval` | `approved` | humano aprova o plano | nenhum item pendente; grafo válido | cria issues e links aprovados; commit de `plans/<milestone>.yaml` |
| `approved` | `running` | imediato | efeito `git.milestone` concluído | scheduler começa a despachar nós |
| `approved` | `paused` | efeito `git.milestone` falha permanente (branch local e remota divergentes) | — | notificação; nenhum nó é despachado; o humano reconcilia a branch e retoma (`resume` reenfileira o efeito) |
| `running` | `paused` | efeito `git.milestone` reenfileirado por um `resume` falha permanente | — | igual à linha anterior |
| `running` | `paused` | humano pausa | — | sessões ativas recebem `Cancel`; o nó fica no estado da etapa em que estava, sem sessão, e a sessão cancelada volta ao outbox para depois do `resume`; a pausa não gera transição de nó nem consome tentativa ou rodada |
| `running` | `paused` | credencial do runtime recusada (401/403, ADR 0024) | — | igual à pausa humana, com notificação; retomar exige `kluzo doctor` verde |
| `running` | `paused` | a conferência antes da sessão falha: credencial do host encontrada sem `security.allow_host_credentials` (ADR 0020), ou o CLI do harness não roda (binário ausente, `auth status` com erro) | — | igual à linha anterior; não entra na política de tentativas do outbox |
| `running` | `paused` | a sincronia com a `main` não passa, no começo de uma integração (ADR 0003): o merge da `main` na milestone tem conflito, ou os gates da milestone ficam vermelhos depois dele | — | `milestone.sync_failed` com a causa (`conflict`, com os arquivos, ou `gates`) e notificação, na transação da pausa; a milestone não é tocada (o merge é um commit fora da branch, que só anda com os gates verdes e é empurrado) e o nó segue `integrating`, com o efeito `git.rebase` pendente: o `resume` busca a `main` e tenta de novo. Sem conflito e com gates verdes: `milestone.synced`, sem transição |
| `running` | `paused` | o custo da milestone atinge o orçamento (`budget.usd` do plano, ou `budgets.milestone.usd`) | custo ≥ orçamento, na transação do `session.finished` que somou o custo | motivo `budget`: `budget.exhausted` (gasto, orçamento e nós parados) e notificação, na transação da pausa. Nenhuma sessão nova nem rodada de review começa (o nó que esperava uma sessão fica no estado em que está); as sessões em voo **não** recebem `Cancel` e terminam normalmente, com o teto de cada nó valendo; os gates e a integração (rebase, freshness, merge) de nós já revisados seguem; o workspace não fecha enquanto estiver pausado. O motivo fica em `workspace.pause_reason` e sobrevive a um crash (vem do `workspace.transition`) |
| `paused` | `running` | humano retoma | — | scheduler volta a despachar (só depois de `git.milestone` concluído). Numa pausa por `budget`, o `resume` exige `--budget <usd>` com valor maior que o gasto e grava `budget.raised` na mesma transação; sem ele, ou com valor que não passa do gasto, é recusado e nada é gravado |
| `running` | `closing` | último nó vira `integrated` | todos os nós `integrated` ou `cancelled` | inicia o flow `closing` |
| `closing` | `ready_to_merge` | flow `closing` termina | gate E2E verde | abre o PR/MR `milestone → main` com o relatório |
| `closing` | `running` | gate E2E falha | — | triagem cria um nó de correção (proposta, exige aprovação) |
| `ready_to_merge` | `merged` | tracker informa merge na `main` | — | `cleanup.workspace`; com `tag` no plano, antes dele, `git.tag_milestone` (tag anotada no merge commit); com todos os nós `integrated`, também `tracker.close_milestone`, que fecha a milestone do tracker. Com algum nó `cancelled` a milestone fica aberta, porque tem issue aberta. Os efeitos são independentes: a falha de um não impede o outro |
| `merged` | `archived` | imediato ou humano | — | remove worktrees; mantém o journal |
| ativo | `cancelled` | humano cancela | — | `Cancel` em todas as sessões; branch mantida |
| ativo | `failed` | erro irrecuperável (repositório inacessível, config inválida no meio da execução) | — | item na Inbox com o diagnóstico |

O estado da branch da milestone é o estado do último efeito `git.milestone` no outbox (`pending`, `done`, `failed`); sem efeito, `pending`. O scheduler só despacha sessão, gate ou integração com o workspace `running` **e** esse estado `done`.

A pausa vale para o processo que estiver rodando o `kluzo run`, mesmo vinda de outro processo (CLI, web): a cada volta o supervisor relê o estado e, achando `paused`, envia `Cancel` às sessões ativas e devolve os nós ao último estado estável, como na linha `running → paused`.

Na v0.1 não existe upstream com agentes: `kluzo plan` cria o workspace direto em `awaiting_approval`, a partir de um plano escrito à mão.

## Nó

```
planned → ready → running → in_review → gating → queued → integrating → integrated
                     ▲          │           │                  │
                     └─ reject ─┴── fail ───┘                  │
                     ▲                                          │
                     └──────────── rebase conflict / freshness fail
qualquer estado não final ──► blocked ──► (estado anterior)
qualquer estado não final ──► failed | cancelled
```

| Estado | Significado | Label no tracker |
|---|---|---|
| `planned` | No plano; alguma dependência ainda não satisfeita | `orch/planned` |
| `ready` | Dependências satisfeitas; aguarda vaga no scheduler | `orch/ready` |
| `running` | Papel de implementação ativo (etapas anteriores ao primeiro `role` de revisão) | `orch/running` |
| `in_review` | Papel de revisão ativo | `orch/review` |
| `gating` | Gates rodando | `orch/gates` |
| `queued` | Aguardando a vez na fila de merge | `orch/queued` |
| `integrating` | Rebase, freshness gate e merge em andamento | `orch/queued` |
| `integrated` | Merge feito na branch da milestone (final) | `orch/integrated` |
| `blocked` | Parado por um motivo que exige ação (ver abaixo) | `orch/blocked` |
| `failed` | Desistência após triagem (final, até ação humana) | `orch/failed` |
| `cancelled` | Removido da milestone (final) | `orch/cancelled` |

Qual etapa do flow corresponde a `running` ou a `in_review` é definido pelo campo `phase` de cada etapa `role` ([config.md](config.md#flows)).

### Transições do nó

| De | Para | Gatilho | Condição |
|---|---|---|---|
| `planned` | `ready` | uma dependência vira `integrated` | todas as arestas `blocks` de entrada `integrated`; todas as `contract` de entrada com o contrato publicado |
| `ready` | `running` | scheduler despacha | vaga livre; nenhum nó que toma área (inclusive `blocked`) com área em comum |
| `running` | `in_review` | resultado do implementer com `status: done` | resultado válido pelo schema |
| `in_review` | `running` | veredito derivado `request_changes` ([results.md](results.md#review-result-reviewer)) | `rounds < max_rounds` |
| `in_review` | `blocked` (`triage`) | veredito derivado `request_changes` | `rounds == max_rounds`: as rodadas acabaram com finding `blocking` aberto. A Inbox mostra os findings abertos e as respostas do implementer |
| `in_review` | `gating` | veredito derivado `approve` | — |
| `gating` | `running` | algum gate falha | tentativas restantes |
| `gating` | `queued` | todos os gates verdes | conferência de áreas feita (ADR 0011) |
| `queued` | `integrating` | chega a vez na fila | nenhum outro nó `integrating` no workspace |
| `integrating` | `integrated` | merge feito | freshness gate verde |
| `integrating` | `running` | conflito no rebase ou freshness gate vermelho | tentativas restantes; nova tentativa com o contexto do erro |
| qualquer não final | `blocked` | ver motivos | — |
| `blocked` | estado anterior | motivo resolvido | decisão humana (proposta aprovada, `kluzo node unblock`): não precisa de vaga livre, o nó já tem as áreas |
| `blocked` | `running` | humano pede nova tentativa (`kluzo node retry`) | vaga livre e nenhuma área em conflito com um nó que não seja `queued`, como no despacho; o nó já foi despachado; tentativas restantes; a tentativa nova começa da primeira etapa, com worktree novo |
| qualquer não final | `failed` | triagem decide desistir | — |
| qualquer não final, ou `failed` | `cancelled` | humano remove o nó | nenhum dependente ativo, ou dependentes também cancelados |

Um nó `failed` só sai da milestone por `cancel` humano. Sem isso, o workspace nunca chegaria a `closing`, que exige todos os nós `integrated` ou `cancelled`. Um nó com as tentativas esgotadas vai para `blocked` (`triage`), não para `failed`; `failed` vem de uma garantia violada (adulteração do repositório).

Os **gates rápidos** (`fast: true`, ADR 0020) rodam com o nó ainda em `running`, entre o implementer e o reviewer. Uma falha volta ao implementer na mesma sessão e na mesma tentativa. Ela tem contador próprio, limitado pelo `max_retries` da etapa `gate` (padrão 3), que zera a cada tentativa (não a cada rodada) e não consome as rodadas de review. Esgotado o limite, o nó vai para `blocked` (`triage`). O gatilho `implementer_done` só é emitido depois que os gates rápidos passam.

No desempate do scheduler, referências numéricas são comparadas como números (ordem de criação no tracker); só referências não numéricas usam a ordem de texto.

Uma **tentativa** (`attempt`) começa a cada entrada em `running` vinda de `ready`, `gating` ou `integrating`. Uma devolução do reviewer (`in_review → running`) é uma **rodada** dentro da mesma tentativa.

### Triagem

A tabela decide cada falha, sem humano, em `core.Apply`; a primeira regra que casa vale ([config.md](config.md#triage) tem os campos e a tabela embutida):

| Falha | Ação da regra | Efeito |
|---|---|---|
| gate vermelho | `return_to_implementer` | o nó volta ao implementer com a saída do gate, como antes (gate rápido: mesma tentativa, limitado por `max_retries`; gate completo: nova tentativa, limitada por `budgets.node.attempts`) |
| sessão sem resultado | `retry` | nova sessão da mesma etapa (a do implementer não retoma a conversa que falhou); o nó não muda de estado |
| sessão sem resultado | `switch_model` | como `retry`, no `fallback.model` do papel até o fim da tentativa; `model.switched` no journal |
| qualquer | `block` ou nenhuma regra casa | `blocked` (`triage`) |
| sem regra específica, com o papel `triage` | a tabela embutida não tem a regra `block` final quando o projeto tem o papel | sessão do papel `triage`, uma por tentativa; sem o papel, `block` decide |

O núcleo guarda no `node.flow`, por nó, a assinatura da última falha decidida, quantas vezes seguidas ela se repetiu e quantas vezes cada regra decidiu (`max`). Cada decisão grava `triage.decided` (regra, ação, causa, etapa, gate, contagem) na mesma transação da decisão, e o `kluzo report` a mostra por nó. Um nó `blocked` não segura um nó sem dependência dele: não ocupa vaga e só retém as áreas que declarou ([abaixo](#motivos-de-bloqueio)); o aceite está no teste do supervisor.

### Motivos de bloqueio

| `blocked_reason` | Quando | Como resolve |
|---|---|---|
| `question` | `kluzo_ask` | resposta humana |
| `proposal` | `kluzo_propose_node` com `blocking: true`; ou a conferência depois de uma rodada do implementer encontra mudança em `protected_paths`, teste apagado sem compensação ou teste desativado (ADR 0020, ADR 0027: um teste com nome movido para outro arquivo de teste é compensado; o guard não sabe se o runner alcança o destino; um teste substituído no mesmo arquivo por tantos ou mais da mesma forma não bloqueia e é registrado em `guard.test_replaced`; com menos, todos os removidos são proposta), com `proposal.created` (`kind: change`) | proposta aprovada (e o nó novo integrado) ou recusada |
| `budget` | orçamento do nó estourou | humano aumenta o orçamento, troca o modelo ou cancela |
| `triage` | a tabela de triagem decide `block` (ou nenhuma regra casa) | ação humana indicada no item da Inbox |
| `dependency_failed` | uma dependência virou `failed` ou `cancelled` | dependência resolvida, ou o nó é replanejado |
| `paused` | workspace pausado | workspace retomado |

Toda etapa que falha passa antes pela **tabela de regras da triagem** (`triage.rules`, [config.md](config.md#triage)), e só vai para `blocked` (`triage`), com notificação e o motivo no comentário (que nomeia a regra), quando a regra que casa é `block` ou nenhuma casa. Passam pela tabela: a sessão que não entregou (`CauseGuard`, `CauseMaxTurns`, `CauseRefusal`, `CauseNoResult`, `timeout`, as repetições esgotadas de `CauseRateLimit` e `CauseRuntime` e o `worktree.setup` que continua falhando) e o gate vermelho. Não passam: `status: failed` do implementer, as rodadas de review esgotadas, os limites de tentativas e de repetições dos gates rápidos, o conflito de rebase e os gates de frescor, que seguem para `blocked` (`triage`) como antes. `CauseAuth` leva o nó a `blocked` (`paused`) e o workspace a `paused`; `CauseBudget`, e o orçamento do nó esgotado antes de uma sessão, levam a `blocked` (`budget`). A conferência pós-sessão que encontra adulteração leva a `failed`. A saída de `blocked` na v0.1 é humana, pela CLI ([v0.1, item 10b](../planning/milestones/v0.1.md)): `kluzo node unblock` volta ao estado anterior e a etapa atual roda de novo (um nó que estava integrando refaz o rebase; a contagem dos gates rápidos zera); `kluzo node retry` começa uma tentativa nova; `kluzo node cancel` cancela o nó, fora de `running`, `in_review`, `gating` e `integrating`. Um nó bloqueado por `proposal` sai pela decisão da proposta (`kluzo proposal approve|reject`): aprovar segue para a etapa seguinte; recusar o devolve ao implementer, na mesma tentativa, com um finding automático (`blocking`) por mudança pedindo a reversão.

**Vaga e área (ADR 0028, D5).** Um nó `blocked` **toma área** e **não ocupa vaga**: ele guarda o worktree e as áreas, mas o scheduler não o desconta de `max_parallel`, então os nós `ready` sem área em comum seguem. Ocupam vaga `running`, `in_review`, `gating`, `queued` e `integrating`. O despacho do laço e o `retry` conferem vaga e área dentro da transação; a volta de `blocked` por decisão humana (`unblock`, proposta decidida) não confere vaga. Há uma só definição de vaga de trabalho, `core.HoldsSlot`, usada pelo despacho (`NextToDispatch`) e pelo `slotFree` do supervisor (volta de `blocked`, `retry`); `queued` conta, então um nó `queued` e um `running` enchem as duas vagas de `max_parallel: 2`. A fila de merge é regra à parte, `core.HoldsMergeQueue`: um nó `integrating` por vez, qualquer que seja `max_parallel`.

**Impasse entre `blocked` e `queued`.** As áreas que um nó `blocked` toma são as do plano mais os desvios do diff atual (`area.deviation`, ADR 0011); o `kluzo status` as mostra, com o desvio, para o nó bloqueado também. Um nó `queued` só espera a fila de merge e cede a quem volta ao trabalho (`NextToIntegrate`): por isso o conflito de área do `retry` **ignora** nós `queued`, e o `retry` de um `blocked` não é recusado por um `queued` que espera as áreas dele (antes, um esperava o outro e ninguém avançava). A vaga continua contada (`queued` ocupa vaga). Se, mesmo assim, nenhum nó trabalha, ninguém é escolhido para a fila de merge nem para despacho, e há `queued` e `blocked` com área em comum (`core.Graph.Deadlock`), o supervisor notifica uma vez, com os nós e as áreas, em vez de ficar parado em silêncio; a saída é `kluzo node retry` ou `kluzo node unblock` do nó `blocked`.

## Labels no tracker

- Todas as labels `orch/*` pertencem ao Kluzo. O Kluzo ignora qualquer `orch/*` aplicada por outro usuário e a reverte.
- Um nó tem exatamente uma label `orch/*` por vez. A troca é feita removendo a anterior e aplicando a nova.
- O nó ganha a primeira label quando o plano é aprovado: `orch/planned` (ou `orch/ready`, se já estiver pronto), sem comentário. Antes da aprovação, a issue não tem label `orch/*`.
- Cada transição gera um comentário curto na issue: o estado novo, o motivo e um link para a tela do nó, quando a web existir.
