# Eventos

Um único formato de evento serve para três coisas:
- o **journal** (tabela `events`);
- a **normalização** dos streams dos harnesses;
- o **SSE** da web.

## Envelope

```json
{
  "v": 1,
  "id": "ev_01JC8Z…",
  "seq": 1842,
  "ts": "2026-11-07T14:41:03.120Z",
  "kind": "tool.call",
  "workspace": "ws_01JC…",
  "node": "nd_01JC…",
  "session": "ss_01JC…",
  "payload": { }
}
```

`node` e `session` são opcionais, conforme o `kind`. O `seq` é monotônico por workspace. O cliente SSE usa o `seq` como `Last-Event-ID` para retomar sem perder eventos.

## Eventos do núcleo

| `kind` | Payload |
|---|---|
| `workspace.created` | `{id, branch, base_sha, base?, profile?, budget_usd_micros?, node_target_usd_micros?, milestone_ref?, plan_source?}` (`base`: a milestone de `base:` do plano, de cuja cabeça `base_sha` vem; `node_target_usd_micros`: `budget.node_target_usd` do plano; `plan_source` = `{ref, sha, hash}` quando o plano veio de `kluzo plan --plan-ref`; dados iniciais; o estado nasce vazio e a transição `create` o leva a `refining`) |
| `context.frozen` | `{name, kind, source, commit?, hash}` (gravado por `kluzo plan` junto com `workspace.created`, um por item de `context:` de `kluzo.yaml`: `kind` é `repo` ou `folder`, `source` a URL ou a pasta do projeto, `commit` só no repo; `hash` é o sha256 da árvore copiada para `<workspace>/context/<name>`) | — |
| `workspace.transition` | `{from, to, reason}` |
| `node.added` | `{issue_ref, title, areas, budget}` (o nó nasce `planned`; o id vai no `node` do envelope) |
| `node.transition` | `{from, to, reason, attempt, round, blocked_reason?, detail?, signature?}` (`signature`: `{cause, stage, gate?, hash}`, a assinatura da falha, gravada em toda volta ou bloqueio por falha — sessão, gate, review na última rodada, integração; `cause` é a causa da sessão (`timeout` incluso) ou `gate_failed`, `freshness_gates`, `rebase_conflict`, `review_rounds`, `tampered`; `stage` é o papel, `gate` ou `integration`; `gate` é o primeiro gate vermelho; `hash` são 8 hex do sha256 da primeira linha de erro normalizada por `core.NormalizeError`, sem números de linha, caminhos temporários, SHAs, durações nem ids; ausente nos journals antigos e nas transições que não são falha, e o `kluzo report` mostra `n/d`) (`detail`: o motivo para uma pessoa; sempre presente na ida para `blocked` ou `failed` — o finding ou critério, a causa da sessão com o trecho do erro, o gate, a adulteração — e no cancelamento, com quem cancelou e o motivo anterior) |
| `node.flow` | `{step, run}` (progresso do nó no flow de nó — etapa, findings, sessão a retomar, commits da rodada — gravado a cada decisão; projetado em `nodes.step_index` e `nodes.flow`) |
| `plan.approved` | `{plan_version, created_issues: [n], by}` |
| `edge.added` | `{from, to, kind, source}` |
| `area.deviation` | `{declared: [..], touched: [..], files: [..]}` (ADR 0011) |
| `guard.test_replaced` | `{attempt, round, files: [..], moved: [..]}` (ADR 0027; `files`: `[{path, form, removed: [..], added: [..]}]`, os testes que a rodada renomeou ou reescreveu num arquivo de teste mantido; `moved`: `[{from, to, decl}]`, os testes com nome movidos para outro arquivo, só para auditoria; as linhas são cortadas em 300 caracteres e passam pelo redact; gravado na transação da decisão da sessão do implementer, como o `area.deviation`, em toda rodada com `files` não vazio, mesmo quando a mesma rodada vira proposta; não é gravado com `guard.tests: off` em `kluzo.yaml`, ADR 0031) |
| `gate.started` / `gate.finished` | `{gate, sha, state?, log_ref?, findings?}` |
| `merge.rebased` | `{base_sha, head_sha}` |
| `merge.freshness` | `{reviewed_sha, tip_sha, rerun: bool}` |
| `merge.done` | `{merge_sha}` |
| `pr.opened` | `{ref, url}` (PR/MR `milestone → main`; projetado em `workspace.flow_cursor`, de onde o supervisor observa o merge humano) |
| `milestone.tagged` | `{tag, sha}` (a tag anotada do plano está no remoto, em `sha`, o merge commit da milestone na `main`; gravado junto com a conclusão do efeito `git.tag_milestone`, e listado pelo `kluzo report`) |
| `milestone.branches_deleted` | `{branches}` (as branches do workspace — a da milestone e as de nó — que o fechamento apagou do remoto; uma que já não existia não entra; gravado junto com a conclusão do efeito `cleanup.workspace` de um workspace `merged`, e listado pelo `kluzo report`) |
| `milestone.synced` | `{before_sha, after_sha, main_sha}` (a `main` do remoto entrou na milestone entre duas integrações, ADR 0003: `after_sha` é o merge commit `sync main <sha7>` sobre `before_sha`, `main_sha` a ponta da `main`; gravado depois do push da milestone e dos gates verdes, e listado pelo `kluzo report` e pelo PR da milestone) |
| `milestone.sync_failed` | `{main_sha, cause: conflict\|gates, files?, detail?}` (a sincronia pausou o workspace sem tocar a milestone: `files` são os arquivos em conflito do merge, `detail` os gates vermelhos; gravado na transação da pausa, com a notificação) |
| `decision.recorded` | `{decision_id, author, title, rationale}` (`author` é o papel da sessão; o nó é o do evento) |
| `question.asked` / `question.answered` | `{question_id, blocking?, by?}`; `question.answered` leva `{question_id, by, answer}` (`by` é quem respondeu, um operador, pelo `kluzo answer` ou por um comentário na issue; só a primeira resposta vale); `question.asked` leva também `question`, `why`, `options?` e `snippet?` (`{file, start, end, text}`, o texto já redigido) |
| `proposal.created` / `proposal.decided` | `{proposal_id, kind, state?, blocking?, payload?, by?}` (`kind` inclui `lesson`, ADR 0022; `payload` só no `created`, e para `change` é `{changes: [{path, reason, sha256}]}`, com o SHA-256 do conteúdo do caminho no head da rodada, vazio quando apagado; `by` só no `decided`, com `state` `approved` ou `rejected`) |
| `pattern.detected` | `{pattern_id, kind: finding\|gate_failure\|question, occurrences: [node], sample}` |
| `effect.failed` | `{effect_id, kind, attempts, last_error}` |
| `effect.retried` | `{effect_id, kind, by}` (humano devolveu o efeito a `pending`) |
| `budget.exhausted` | `{spent_usd_micros, limit_usd_micros, stopped: [issue]}` (gravado com a notificação e a transição `running → paused` de motivo `budget`, na transação do `session.finished` que atingiu o orçamento; `stopped` são os nós `planned`, `ready`, `running` e `in_review`, que esperam uma sessão) |
| `budget.raised` | `{from_usd_micros, usd_micros, by}` (gravado por `kluzo resume --budget`, antes da transição de retomada; projeta o novo orçamento do workspace; `by` é um login de `tracker.operators`) |
| `budget.alert` | `{scope: node\|milestone, spent_usd_micros, limit_usd_micros}` (`milestone`: gravado uma vez, com notificação, quando o custo do workspace passa de `limit × budgets.milestone.alert_at`, na transação do `session.finished` que o fez passar) |
| `tracker.sync_failed` | `{op, error, retry_in}` |

## Eventos de sessão (normalizados pelo runtime)

Cada adaptador de runtime traduz o stream do seu harness para estes eventos. A web e o journal nunca veem o formato original do harness, que fica guardado à parte em `logs/sessions/<id>.jsonl`.

| `kind` | Payload | Origem no Claude Code (`stream-json`) |
|---|---|---|
| `session.started` | `{role, harness, model, attempt, round, harness_version, permission_mode, argv, base_sha, harness_session_ref, manifest}` (`argv`: linha de comando congelada, com o system prompt como hash; `base_sha`, `harness_session_ref` e `manifest` ([prompt.md](prompt.md#manifesto-da-sessão)) são acrescentados pelo supervisor, que conhece a conversa do harness, o prompt enviado e o commit de onde a worktree da sessão partiu) | mensagem `system` de init |
| `session.message` | `{role: assistant\|user, text}` | mensagens de texto |
| `tool.call` | `{tool, input_summary}` | `tool_use` |
| `tool.result` | `{tool, ok, output_summary, duration_ms?}` (`duration_ms`: do `tool_use` ao `tool_result`, medido pelo relógio injetado do adaptador) | `tool_result` |
| `file.edited` | `{path, added, removed}` | `tool_use` de edição |
| `command.run` | `{command, exit_code?, duration_ms?}` (emitido quando o `tool_result` chega, logo antes do `tool.result`; `duration_ms` como em `tool.result`; `exit_code` só quando o resultado do harness o informa ("Exit code N"), senão o campo fica ausente) | `tool_use` de shell e o `tool_result` dele |
| `subagent.started` / `subagent.finished` | `{model, task_summary}` | chamadas de subagent |
| `advisor.consulted` | `{model, advice_summary}` | chamada do advisor |
| `mcp.call` | `{tool, ok}` | chamadas `kluzo_*` |
| `guard.denied` | `{tool, rule, reason, input_summary}` | hook `PreToolUse` do Kluzo que negou a chamada (ADR 0024); `rule` é `git_write`, `hosting_cli`, `protected_path`, `secret_path` ou `outside_worktree` |
| `turn` | `{n, input_tokens, cache_read_tokens, cache_creation_tokens, output_tokens, tools: [{name, bytes}]}` (um por mensagem do assistente, gravado quando o turno acaba: na próxima mensagem do assistente, no `result` ou no fim do stream; `bytes`: tamanho da resposta da ferramenta, 0 se não chegou; o contexto do turno é entrada + cache lido + cache gravado; o `kluzo report` lê `n/d` quando a sessão não tem estes eventos) | `usage` e `tool_use` da mensagem `assistant`, `tool_result` |
| `cost` | `{input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, turns, cost_usd_micros, models: [{model, input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens, cost_usd_micros}]}` (`turns`: `num_turns`; a subtração do acumulado vale para todos os campos, por modelo também; evento antigo sem os campos novos é lido com zero) | totais de uso da sessão: `modelUsage` do `result` menos o acumulado das sessões anteriores da mesma conversa, que o harness soma entre retomadas |
| `session.stalled` | `{idle_ms, last_kind}` (gravado pelo supervisor, não pelo harness: a sessão ficou `budgets.node.idle_minutes` sem nenhum evento do harness, `last_kind` é o `kind` do último, vazio se não houve nenhum; uma vez por período de silêncio, o próximo evento do harness abre outro; notifica; a sessão **não** é cancelada, o teto `budget.minutes` segue valendo) | — |
| `queue.warned` | `{waited_ms, areas, held}` (gravado pelo supervisor, com a notificação, uma vez por espera: o nó em `queued`, `ready` ou `planned` pronto esperou `scheduler.queue_warn` por áreas que os nós de `held` (referências de issue) seguram; o nó que sai da espera é esquecido e uma espera nova avisa de novo; o `kluzo report` mostra por nó em `queue_warnings: [{at, waited_ms, areas, held}]`) | — |
| `model.switched` | `{role, from, to}` (gravado pelo supervisor quando a triagem decide `switch_model` e o papel tem `fallback.model`: as próximas sessões do nó, naquele papel, usam `to` até o fim da tentativa; o custo por modelo do `kluzo report` segue o modelo de cada sessão) | — |
| `node.routed` | `{planned: {implementer, reviewer}, suggestion?: {implementer, reviewer, confidence, reason}, error?}` (gravado pelo supervisor, uma vez por nó, quando `routing.mode: suggest` e o router terminou; `implementer` e `reviewer` são `{harness, model}`; `planned` é o que o plano roda; sem `suggestion`, `error` diz por que, e o nó segue; [results.md](results.md#route-result-router)) | — |
| `triage.decided` | `{rule, action, cause, stage, gate?, count}` (gravado pelo supervisor na transação da decisão de uma falha: `rule` é a regra da tabela de triagem que casou, vazio quando nenhuma casou; `action`: `retry`, `return_to_implementer`, `switch_model` ou `block`; `count`: quantas vezes a regra decidiu no nó, esta incluída; [config.md](config.md#triage)) | — |
| `session.finished` | `{state, duration_ms, cost_usd_micros, tokens: {input, output, cache_read, cache_creation}, turns, cause?, result?}` (`result`: o resultado aceito pelo `kluzo_result` (schema e cobertura), quando a sessão terminou com um; a conferência pós-sessão ainda pode recusar a sessão; o custo vai para a sessão, o nó e o workspace na projeção deste evento, antes da decisão sobre a sessão) | mensagem `result` |

Regras:
- `session.started` e `session.finished` alimentam a tabela `sessions` ([data-model.md](data-model.md)). Uma sessão do Kluzo (`ss_<ulid>`, uma por efeito `session.start`) pode rodar mais de uma sessão do harness (as repetições do outbox): cada `session.started` assume a linha, e cada `session.finished` soma o seu custo, os tokens e os turnos.
- Tipos de evento do harness que o adaptador não conhece ficam só no log bruto e são contados no manifesto; não viram evento no journal.
- Os campos `*_summary` têm no máximo 300 caracteres. O conteúdo completo fica só no log bruto.
- Antes de gravar, o adaptador remove segredos (valores das variáveis de ambiente marcadas como secretas e padrões de token).
- Um evento que o adaptador não reconhece vira `session.message` com `text` vazio e é registrado como aviso. Ele nunca derruba a sessão.

## SSE

- Endpoint: `GET /api/workspaces/{id}/events`, com `Last-Event-ID` opcional.
- Também há um canal global, `GET /api/events`, que transmite só eventos de workspace e os itens da Inbox.
- O SSE envia o envelope completo. A web atualiza o estado aplicando os eventos de transição sobre o snapshot inicial (`GET /api/workspaces/{id}`).
