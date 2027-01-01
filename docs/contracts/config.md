# Configuração `.kluzo/`

```
.kluzo/
├── kluzo.yaml
├── roles/<role>.md
├── flows/{upstream,node,closing}.yaml
├── profiles/<profile>.yaml      # v0.4
├── schemas/<name>.json          # opcional: sobrescreve os schemas embutidos
└── plans/<milestone>.yaml       # escrito pelo Kluzo na aprovação (plan.md)
```

A validação acontece ao carregar a configuração e antes de criar ou retomar um workspace. Cada erro informa o arquivo, a linha e a chave. Chaves desconhecidas são erro, não aviso, para pegar erros de digitação.

## `kluzo.yaml`

```yaml
version: 1

project:
  name: agiclin
  language: pt-BR             # idioma de summary, message e rationale (ADR 0019)

tracker:
  kind: github                 # github | gitlab
  repo: kennyjsa/kluzo         # GitLab: grupo/projeto (ou grupo/subgrupo/projeto)
  # base_url: https://gitlab.example.com   # só com kind: gitlab; instância própria (padrão: gitlab.com)
  auth:
    kind: github_app           # github_app | token
    app_id_env: KLUZO_GH_APP_ID
    key_file_env: KLUZO_GH_APP_KEY
    # kind: token → token_env: KLUZO_GH_TOKEN (padrão; GitLab: KLUZO_GL_TOKEN)
    # installation_id do App: descoberto pela API
  poll_interval: 30s
  operators: [kennyjsa]        # quem pode aprovar e usar /kluzo pelo tracker
  # Labels que decidem uma proposta pelo tracker, aplicadas por quem está em operators: kluzo/approve-<id curto> e kluzo/reject-<id curto> (os 8 últimos caracteres do id da proposta, que o comentário da issue mostra). A de quem não é operador é ignorada e registrada no log.

branches:
  main: main
  milestone_prefix: milestone/
  node_pattern: "issue/{number}-{slug}"

areas:                         # ADR 0011
  agenda: ["internal/agenda/**", "web/src/agenda/**"]
  auth: ["internal/auth/**"]
  # arquivos fora de qualquer área caem em 'shared'

protected_paths:                # ADR 0020: mudança aqui vira proposta para o humano
  - ".kluzo/**"
  - "AGENTS.md"                 # memória do projeto (ADR 0022)
  - "CLAUDE.md"                 # regras do projeto (ADR 0024)
  - ".claude/**"
  - ".mcp.json"
  - ".golangci.yml"
  - ".github/workflows/**"
  - "Makefile"

gates:                         # lidos da ponta da milestone no despacho, nunca do worktree (ADR 0020)
  - name: build
    run: go build ./... && go vet ./...
    fast: true                 # roda antes do review
  - name: lint
    run: golangci-lint run
    fast: true
  - name: test
    run: go test ./...
    timeout: 15m
    env_allow: [DATABASE_URL_TEST]   # gates não recebem segredos por padrão
    report: reports/junit.xml  # opcional: relatório JUnit XML escrito pelo comando (caminho dentro do worktree)
  - name: sast                 # verificador externo (v0.3): os achados reprovam o gate mesmo com exit 0
    run: semgrep scan --sarif -o reports/sast.sarif
    report: reports/sast.sarif # obrigatório com format: sarif
    format: sarif              # junit (padrão) | sarif | lines
    fail_on: warning           # só com sarif: nível mínimo que reprova (note | warning | error; padrão error)
  - name: ci                   # usa os checks do tracker em vez de um comando
    source: tracker
    required_checks: ["build", "test"]

# Cada gate de nó roda com a definição de kluzo.yaml no commit em que a tentativa começou (a ponta da
# milestone no despacho), nunca a do worktree. Um gate `run` roda com `sh` numa checkout limpa do
# commit do nó (preparada com worktree.include e worktree.setup, com HOME e caches de build próprios dos
# gates, separados dos das sessões), com timeout (padrão 30m), env só com env_allow + caches +
# COMPOSE_PROJECT_NAME, KLUZO_BASE_SHA (o commit de onde a tentativa partiu), e o log (redigido, até 64 MiB) em logs/gates/. Falhas estruturadas vêm de
# `go test -json` (detectado na saída) ou do `report`, apagado antes de cada execução.
# `format` diz o que o comando emite. `sarif` (SARIF 2.1.0, lido do `report`): cada resultado com nível
# igual ou acima de `fail_on` vira uma falha com regra, arquivo, linha e mensagem; o nível vem do
# resultado, depois da regra, depois `warning`. `lines`: linhas `arquivo:linha: mensagem` (coluna opcional),
# lidas do `report` ou, sem ele, da saída do comando; todas reprovam. Com `sarif` ou `lines` um achado
# reprova o gate mesmo com exit 0; um relatório SARIF ausente ou ilegível dá estado `error`, nunca passa.
# Os achados chegam ao implementer como as falhas de teste, com arquivo e linha (docs/contracts/gates.md).
# Um gate `source: tracker` lê os checks do CI para o commit do nó até nenhum estar pendente.

milestone_gates:
  - name: e2e
    run: make e2e
    timeout: 40m

scheduler:
  max_parallel: 3              # nós em trabalho e sessões e gates ao mesmo tempo; padrão embutido 1 (ADR 0028)
  queue_warn: 30m              # nó esperando área por mais que isso grava queue.warned e notifica, uma vez por espera (padrão 30m; 0 desliga)

code_map:                      # opcional (ADR 0021)
  adapter: none                # none | cartog | lsp; só com um adaptador diferente de none as ferramentas kluzo_code_* são listadas (e só aos papéis que as declaram em mcp:)
  exclude: ["vendor/**", "web/dist/**"]

security:
  allow_host_credentials: false   # true só com isolamento próprio (ADR 0020)

budgets:                       # padrão; papéis e milestones podem sobrescrever
  node: { attempts: 3, minutes: 60, usd: 6, idle_minutes: 10 }   # idle_minutes: sessão sem evento do harness por esse tempo grava session.stalled e notifica, sem cancelar (padrão 10; 0 desliga)
  milestone: { usd: 60, alert_at: 1.1 }   # alerta uma vez quando o custo passa de usd × alert_at; ao atingir usd o workspace pausa com motivo `budget` (abaixo)

worktree:                      # preparo de cada worktree, executado pelo Kluzo antes da sessão
  setup: "bash tools/agentes/preparar-worktree.sh"   # lido da ponta da milestone; env como nos gates (env_allow, caches)
  include: [".env"]              # arquivos ignorados pelo git copiados do checkout principal (só segredos de desenvolvimento)
  env_allow: [NPM_TOKEN]         # variáveis do Kluzo repassadas ao setup, além de caches e COMPOSE_PROJECT_NAME
  timeout: 15m                   # falha do setup: erro de runtime repetível; persistindo, blocked (triage)

# env_allow (gates, runtimes, worktree) não aceita HOME, PATH, SSH_AUTH_SOCK, GIT_*, KLUZO_*,
# CLAUDE_CODE_OAUTH_TOKEN, ANTHROPIC_API_KEY nem as variáveis de credencial do tracker e do notify
secret_paths: [".env", ".env.*"]   # o hook nega leitura por ferramenta de arquivo; leitura via shell é limite conhecido
control_paths: []                  # opcional: globs do código de controle; o PR da milestone lista os arquivos alterados e os nós (ADR 0029)

caches: [go, node]               # ecossistemas com cache de download compartilhado (ADR 0025)

references:                      # F33 parte 1: leitura recomendada, listada no Focus da tarefa; nada é colado no prompt
  - { path: "docs/contracts/", note: "contratos; valem sobre os outros docs" }
  - { path: "docs/architecture/packages.md" }

context:                         # F33 parte 2: material externo copiado, congelado, para o workspace pelo `kluzo plan`
  - { name: guia, repo: "https://github.com/org/guia.git", commit: "0123456789abcdef0123456789abcdef01234567" }
  - { name: specs, path: "docs/specs", note: "contratos de API do parceiro" }   # note é opcional e aparece no Focus

retention:
  logs: 90d                      # logs de sessão e de gate: compactados (.gz) após metade do prazo, removidos após o prazo; vazio é 90d, 0d desliga
  disk_warn: 20GB                # aviso do doctor
  docker_build_cache: 10GB       # limite do cache de build no fechamento; off desliga

runtimes:
  claude-code:
    bin: claude
    min_version: 2.1.295        # ADR 0024
    env_allow: [DATABASE_URL_TEST]   # variáveis do projeto repassadas à sessão
  opencode:                     # OpenCode 2.x, pelo serviço local (`opencode serve`); a CLI e a API da 1.x não valem
    url: http://127.0.0.1:4096
    min_version: 2.0.0          # só a major 2 é aceita
    env: [OPENROUTER_API_KEY]   # provedor e credencial: nomes de variáveis do Kluzo; o doctor confere que existem, sem ler o valor
    env_allow: []
    free_models: deny           # deny (padrão) | allow

defaults:
  harness: claude-code
  model: sonnet

triage:                        # opcional; sem `rules`, vale a tabela embutida (abaixo)
  rules:
    - { name: gate-red, match: { cause: gate_failed }, action: return_to_implementer }
    - { name: turns, match: { cause: max_turns, stage: implementer }, action: retry, max: 2 }
    - { name: other, action: block }

routing:                       # opcional
  mode: off                    # off (padrão) | suggest

guard:                         # opcional (ADR 0031)
  tests: on                    # on (padrão) | off: a guarda de teste removido ou desativado

notify:                        # v0.3
  kind: ntfy
  url_env: KLUZO_NTFY_URL
```

### `guard`

`guard.tests` é um enum de texto, `on` (padrão) ou `off`; `yes`, `true` e qualquer outro valor são erro de config, com a linha. Como `protected_paths`, a chave é lida só da base congelada (o commit de onde a tentativa partiu); a cópia no worktree do nó não conta. Com `off`, a checagem do diff não roda as regras de teste apagado, declaração de teste removida e teste desativado, nem o pareamento de testes movidos e substituídos: o evento `guard.test_replaced` não é gravado e as seções "Tests replaced" do prompt e do PR não aparecem. As regras de supressão de lint e de caminho protegido continuam ativas.

### `routing`

`routing.mode` liga o papel `router` (padrão embutido no binário, `model: haiku`, só leitura, saída `route-result`; uma cópia em `.kluzo/roles/router.md`, protegida, o substitui). `off` (padrão): o router não roda. `suggest`: roda uma vez por nó, antes da primeira sessão do implementer, com a issue, os critérios, as áreas e o tamanho estimado (`small`, `medium` ou `large`, pelo número de critérios e de áreas). A sugestão vai para o evento `node.routed`; o nó roda com o modelo do plano. O `kluzo report` compara a sugestão com o resultado do nó e mostra o custo do router e a economia estimada. O router usa o plano Max, pela sessão do Claude Code; nenhuma chave de API entra no runner.

### `triage`

A tabela de regras decide uma falha antes de um humano (F14). `triage.rules` é uma lista ordenada; **a primeira regra que casa decide**. Cada regra tem:

| Campo | Obrigatório | Descrição |
|---|---|---|
| `name` | sim | Identifica a regra no evento `triage.decided` e no `kluzo report`; único na lista |
| `match.cause` | não | Causa da falha: `max_turns`, `no_result`, `runtime`, `rate_limit`, `refusal`, `guard`, `timeout` (sessão que estourou o tempo) ou `gate_failed` (gate vermelho) |
| `match.stage` | não | Etapa: o papel da sessão que falhou (`implementer`, `reviewer`) ou `gate` |
| `match.gate` | não | Nome do primeiro gate que falhou |
| `match.signature` | não | Hash da assinatura da falha (o último trecho de `cause/stage/gate/hash` que o `kluzo report` mostra) |
| `match.repeat` | não | Casa quando as últimas `repeat` falhas decididas do nó, esta incluída, têm a mesma assinatura |
| `action` | sim | `retry`: nova sessão da mesma etapa; `return_to_implementer`: o implementer corrige com a saída do gate (só com `match.cause: gate_failed`); `switch_model`: nova sessão no `fallback.model` do papel, até o fim da tentativa; `block`: `blocked (triage)` |
| `max` | não | Quantas vezes a regra decide **por nó** (todas as tentativas); esgotada, é pulada e a próxima que casa decide. `0` ou ausente: sem limite |

Um campo de `match` que falta casa com qualquer falha. Uma regra `switch_model` é pulada quando o papel não tem `fallback.model`. Falha que nenhuma regra casa vira `block`. Cada decisão grava `triage.decided` com a regra que casou.

**Tabela embutida.** Sem `triage.rules`, vale:

| Regra | Casa | Ação | `max` |
|---|---|---|---|
| `same-failure` | mesma assinatura 2 vezes seguidas no nó (`repeat: 2`) | `block` | — |
| `gate-red` | `cause: gate_failed` | `return_to_implementer` | — |
| `runtime-retry` | `cause: runtime` (depois das repetições do adaptador) | `retry` | 1 |
| `rate-limit-retry` | `cause: rate_limit` (depois das repetições do adaptador) | `retry` | 1 |
| `max-turns-retry` | `cause: max_turns` | `retry` | 1 |
| `max-turns-switch` | `cause: max_turns` | `switch_model` | 1 |
| `no-result-retry` | `cause: no_result` | `retry` | 1 |
| `no-result-switch` | `cause: no_result` | `switch_model` | 1 |
| `block` | qualquer outra falha, **só se o projeto não tem o papel `triage`** | `block` | — |

Com o papel `triage` (`.kluzo/roles/triage.md`), a regra `block` final não existe: a falha que nenhuma regra casa abre a sessão do papel (uma por tentativa), e só depois dela, ou com a sessão já usada, vai para `blocked (triage)`. Sem o papel, a regra `block` decide.

Escrever `triage.rules` **substitui** a tabela embutida inteira: quem quer manter uma regra embutida a copia. Ficam **fora da tabela**, e seguem o caminho de sempre: `auth`, credenciais e host (pausam o workspace, `blocked (paused)`) e o orçamento (`blocked (budget)`).

**Trava do orçamento da milestone.** O orçamento é o `budget.usd` do plano, ou `budgets.milestone.usd` quando o plano não tem um. Quando o custo da milestone o atinge (`>=`, conferido na transação do `session.finished` que somou o custo), o workspace pausa com motivo `budget` ([state-machine.md](state-machine.md#workspace)): nenhuma sessão nova nem rodada de review começa, as sessões em voo terminam e os gates e as integrações de nós já revisados seguem. O orçamento só sobe com `kluzo resume <milestone> --budget <usd>`, que grava o novo valor no journal (`budget.raised`, com quem e quando). `budgets.milestone.alert_at` só avisa; não pausa. O orçamento diário (`budgets.day`) não existe ainda (v0.3-a).

## Papéis: `roles/<role>.md`

Um papel é um markdown com frontmatter YAML. O corpo é o prompt, que deve ser agnóstico de harness.

```markdown
---
version: 1
protocol: 1
description: Implementa o nó e os testes
harness: claude-code
model: sonnet
# advisor e subagents: recusados pelo roles check no claude-code até o mapeamento ser verificado (ADR 0024)
effort: high
tools: [read, edit, bash, test]
skills: [testing-conventions]
references: [{ path: "docs/development.md", note: "Definition of Done" }]   # somadas às gerais, depois delas
mcp: [kluzo_context, kluzo_changes, kluzo_code_map, kluzo_code_find, kluzo_code_refs, kluzo_decision, kluzo_ask, kluzo_propose_node, kluzo_result]
output: node-result
budget: { minutes: 45, usd: 4, idle_minutes: 20 }   # idle_minutes opcional: sobrescreve budgets.node.idle_minutes neste papel
max_turns: 80
fallback:
  model: opus   # modelo reserva do papel, no mesmo harness
---
You implement the node described in the task. Work test-first…
```

| Chave | Tipo | Obrigatória | Descrição |
|---|---|---|---|
| `version` | int | sim | Versão do formato (1) |
| `protocol` | int | sim | Versão do protocolo do Kluzo para a qual o papel foi escrito ([prompt.md](prompt.md)) |
| `description` | string | sim | Uma linha; aparece na tela Times |
| `harness` | enum | não | `claude-code` \| `opencode`; padrão em `defaults` |
| `model` | string | não | `claude-code`: alias (`opus`, `sonnet`, `haiku`) ou id `claude-*`. `opencode`: `provedor/modelo`. Validado por formato, sem catálogo embutido |
| `advisor` | string | não | Só `claude-code`, e hoje recusado pelo adaptador (ADR 0024); não pode ser mais fraco que `model` (família `haiku` < `sonnet` < `opus`; família não reconhecida não é comparada) |
| `subagents` | string | não | Modelo dos subagents; só `claude-code`, e hoje recusado pelo adaptador (ADR 0024) |
| `effort` | enum | não | `low` \| `medium` \| `high` |
| `tools` | lista | sim | Vocabulário canônico do Kluzo: `read`, `edit`, `bash`, `test`. Cada adaptador traduz para as ferramentas do harness. A lista mora em `internal/contracts` e pode crescer com a investigação 3 |
| `skills` | lista | não | Pastas em `.agents/skills/` carregadas na sessão |
| `references` | lista | não | Como em `kluzo.yaml`: `{path, note?}`. Entram no `Focus` da tarefa depois das gerais |
| `mcp` | lista | sim | Ferramentas `kluzo_*` permitidas ([mcp.md](mcp.md)) |
| `output` | string | sim | Nome do schema de saída ([results.md](results.md)) |
| `budget` | objeto | não | Limites desta etapa; somam ao orçamento do nó |
| `fallback` | objeto | não | Reserva do papel. `fallback.model` (opcional): modelo que a ação `switch_model` da triagem passa a usar nas próximas sessões do nó, naquele papel, até o fim da tentativa. Vale o mesmo formato de `model`, no harness do papel, ou em `fallback.harness` quando ele existe (um papel em `opencode` com `fallback: { harness: claude-code, model: sonnet }` volta para o Claude Code na nova tentativa). Sem `fallback.model`, `switch_model` bloqueia o nó (`blocked (triage)`) com o motivo "sem modelo reserva" |
| `max_turns` | int | não | Limite de turnos por sessão (padrão 80) |
| `prompt_limits` | objeto | não | Sobrescreve os limites de [prompt.md](prompt.md#limites). Chaves (inteiros; 0 = padrão): `findings`, `test_failures`, `failure_message_chars`, `log_head`, `log_tail`, `log_chars`, `changed_files`, `diff_lines` |

O corpo do papel é texto estático, sem variáveis, em qualquer idioma. Ele vira o segundo segmento do prompt ([prompt.md](prompt.md)).

Validações (também em `kluzo roles check`, que carrega a configuração inteira, papéis e flows, para aplicar as regras que cruzam os dois):
- Todo papel tem `kluzo_result` em `mcp`.
- O `protocol` é igual ao do binário.
- O corpo não contém marcadores reservados nem cita ferramenta `kluzo_*` fora de `mcp`.
- Um papel usado em etapa com `phase: in_review` (o `reviewer` no padrão) não pode ter `edit` nem `bash` (ADR 0020). A checagem é feita ao carregar os flows.
- O `advisor` é recusado se o harness não for `claude-code`, e também se for mais fraco que `model`. No `claude-code`, `advisor` e `subagents` são recusados enquanto o adaptador não tiver o mapeamento verificado (ADR 0024).
- Toda ferramenta em `tools` pertence ao vocabulário canônico.
- O `fallback.model`, se houver, é válido para o harness efetivo do papel, ou o de `fallback.harness` (mesma checagem de `model`).
- `runtimes.opencode.env` lista nomes de variáveis (`^[A-Za-z_][A-Za-z0-9_]*$`); as sessões do OpenCode recebem os valores, e o `doctor` só confere que estão definidos. `free_models` é `deny` ou `allow`: um modelo grátis (id terminado em `:free`, OpenRouter, ou `-free`, OpenCode Zen) só inicia sessão com `allow`, porque o provedor pode usar os dados para treino; o `doctor` avisa quando `allow` está ligado. Use `allow` só em repositório público.

### `context`

Lista de itens copiados para `<workspace>/context/<name>` quando o `kluzo plan` cria o workspace. Cada item tem `name` (nome da pasta; único; letras, dígitos, `.`, `_`, `-`) e **ou** `repo` + `commit`, **ou** `path`. `commit` é o id completo (40 ou 64 dígitos hexadecimais minúsculos): branch, tag ou id abreviado são recusados, porque não ficariam congelados. `path` é uma pasta do projeto, relativa à raiz, sem `..`; links simbólicos dentro dela são erro. O repositório é buscado no commit fixo e exportado sem `.git`; a pasta é copiada. O hash sha256 de cada árvore copiada vai para o journal em `context.frozen` ([events.md](events.md)).

### `references`

Em `kluzo.yaml` (gerais) e no frontmatter do papel: lista de `{path, note?}`, leitura recomendada do próprio repositório. O `path` é um caminho ou glob relativo à raiz do repositório (`docs/contracts/` vale pela pasta inteira; `**` atravessa pastas). A `note` é opcional e uma linha; `note: |` com uma linha só é aceito e a quebra final é aparada (também no frontmatter do papel). Quebra de linha no meio da `note`, isto é, mais de uma linha, é erro de validação. O agente lê sob demanda: o prompt leva só caminho e nota, nunca o conteúdo dos arquivos ([prompt.md](prompt.md)).

- Caminho vazio, absoluto, com segmento `..` ou com glob inválido é erro, com arquivo, linha e chave (`references[1].path`), no `kluzo plan`, no `kluzo roles check` e no `doctor`.
- Só o `kluzo plan` confere a existência: cada `path` precisa casar com algo no commit de base (a ponta da `main` de onde sai a branch da milestone), senão é erro com arquivo, linha e chave. O `doctor` não tem commit de base e valida só a forma.
- A ordem do `Focus` é a das listas: primeiro as de `kluzo.yaml`, depois as do papel da sessão.

### `tracker` com GitLab

`tracker.kind: gitlab` seleciona o adaptador do GitLab. O `repo` é o caminho do projeto (`grupo/projeto`, com subgrupos se houver). `base_url` aponta para uma instância própria (`https://gitlab.exemplo.com`, `http` ou `https`, sem query nem fragmento) e só vale com `kind: gitlab`; vazio é o gitlab.com. A autenticação é sempre `auth.kind: token` (o padrão), lido de `token_env` (padrão `KLUZO_GL_TOKEN`); `github_app` com GitLab é erro. Como o resto do arquivo, o parser é estrito: campo desconhecido é erro com arquivo, linha e chave.

O token precisa dos escopos `api` e `write_repository`. O `kluzo doctor` confere o usuário do token, os escopos (pelo `personal_access_tokens/self`; uma instância que não os informa gera aviso), o projeto e as labels `orch/*` (as que faltam são aviso: o GitLab as cria no primeiro uso). O token nunca é impresso. `kluzo init --tracker gitlab` gera o bloco `tracker` já no formato do GitLab (`github` é o padrão).

Obrigatórias em `kluzo.yaml`: `version`, `project.name`, `tracker.kind` e `tracker.repo`. `tracker.auth` só é exigido pelos comandos que falam com o tracker (`doctor`, `run`). Um papel sem harness ou modelo efetivo (nem nele, nem em `defaults`) é erro no papel.

Os vocabulários fechados do contrato (ferramentas, ferramentas `kluzo_*`, marcadores reservados, schemas embutidos, versão do protocolo) ficam em `internal/contracts`, para config, prompt, MCP e adaptadores usarem a mesma fonte.

## Flows

Arquivos: `flows/upstream.yaml`, `flows/node.yaml` e `flows/closing.yaml` (ADR 0010).

```yaml
# flows/node.yaml
version: 1
steps:
  - id: implement
    role: implementer
    phase: running              # estado do nó durante esta etapa
  - id: quick
    gate: [build, lint]         # gates rápidos antes do review (ADR 0020)
  - id: review
    role: reviewer
    phase: in_review
    on_reject: implement        # devolução
    max_rounds: 2
  - id: gates
    gate: [test]                # gates completos
  - id: merge
    merge_queue: milestone
```

```yaml
# flows/upstream.yaml
version: 1
steps:
  - { id: business, role: business, interview: true }
  - { id: po, role: po, interview: true }
  - { id: requirements, role: requirements, interview: true }
  - { id: architect, role: architect }
  - id: plan
    loop:                       # repete até o critic não ter findings bloqueantes
      max_rounds: 3
      steps:
        - { id: planner, role: planner }
        - { id: critic, role: critic }
  - { id: approve, approval: plan }
```

```yaml
# flows/closing.yaml
version: 1
steps:
  - { id: e2e, gate: [e2e], scope: milestone }
  - { id: report, role: reporter }
  - { id: pr, open_pr: main }
```

Tipos de etapa:

| Tipo | Chaves | Comportamento |
|---|---|---|
| `role` | `role`, `phase`?, `on_reject`?, `max_rounds`?, `interview`? | Roda o papel. Com `interview: true`, a sessão conversa com o humano pela web até o papel entregar o resultado. |
| `gate` | `gate` (lista), `scope`? (`node` \| `milestone`), `on_fail`?, `max_retries`? (gates `fast`; padrão 3) | Roda os gates em sequência; falha devolve à etapa `on_fail`, que deve ser uma etapa `role` anterior (padrão: a primeira etapa `role`) |
| `approval` | `approval` (`plan`) | Portão humano; o workspace vai para `awaiting_approval` |
| `merge_queue` | `merge_queue` (`milestone`) | Entrega o nó à fila de merge |
| `loop` | `max_rounds`, `steps` | Repete as etapas internas até a última sair sem findings bloqueantes |
| `open_pr` | `open_pr` (`main`) | Abre o PR/MR da milestone com o relatório |

Restrições:
- `node.yaml` tem exatamente um `merge_queue`, como última etapa.
- `on_reject` só aponta para uma etapa anterior do mesmo flow.
- `loop` não pode ser aninhado.
- Nenhum flow é obrigatório no carregamento. Quem executa um flow recusa a ausência dele: `kluzo run` exige `node.yaml` a partir da v0.1; `upstream.yaml` e `closing.yaml` passam a ser exigidos quando os seus executores existirem (v0.3 e v0.4). Arquivo de flow com outro nome é erro.

## Perfis: `profiles/<profile>.yaml` (v0.4)

```yaml
version: 1
description: Econômico — Sonnet e Haiku, Opus só no arquiteto
roles:
  implementer: { model: sonnet, advisor: null }
  reviewer: { model: sonnet }
  critic: { model: haiku }
```

Ordem de precedência: `defaults` → papel → perfil → override da milestone (no plano) → label `model/<alias>` no nó.
