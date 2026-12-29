# Plano da milestone

O plano é o grafo aprovado de uma milestone. Ele é gerado pelo planner (v0.3) ou escrito à mão (v0.1), e na aprovação vai como commit para `.kluzo/plans/<milestone>.yaml`, na branch da milestone. A cada mudança aprovada durante a execução (proposta aceita, nó dividido), `version` sobe e o arquivo ganha um novo commit.

Quem aprova é um dos `tracker.operators` (a mesma regra vale para toda decisão humana pela CLI: `approve`, `proposal`, `node`, `effect retry`, que gravam esse login no `by` do evento, nunca `$USER`): o `kluzo approve --by <login>` exige um login da lista, e sem `--by` usa o único operador quando a lista tem um só; identidade vazia ou fora da lista é recusada. `approved_by` e `approved_at` são preenchidos pelo Kluzo no conteúdo que vai para o commit, com os mesmos valores do evento `plan.approved`; no plano escrito à mão eles ficam ausentes. A conferência do plano ignora esses dois campos.

```yaml
version: 1                      # versão do formato
plan_version: 3                 # versão deste plano (sobe a cada mudança aprovada)
milestone: v2.0                 # título da milestone no tracker
approved_by: kennyjsa
approved_at: 2026-11-05T14:02:11.000Z
profile: default
base: v1.9                      # opcional: milestone de onde esta nasce (padrão: a main)

tag: v2.0.0                     # opcional: tag anotada no merge commit da milestone na main
tag_message: Agenda 2.0         # opcional: mensagem da tag (padrão: o nome da tag)

budget:
  usd: 38
  node_target_usd: 0.62         # opcional: meta de custo por nó; o `kluzo report` compara o custo de cada nó com ela

nodes:
  - issue: 41
    title: Schema da agenda
    areas: [agenda]
  - issue: 43
    title: Contrato OpenAPI da agenda
    areas: [api-contract]
    publishes_contract: openapi/agenda.yaml   # libera arestas 'contract'
  - issue: 42
    title: API de agendamentos
    areas: [agenda]
    blocks_on: [41]             # arestas 'blocks' (também lidas do tracker)
    acceptance:                 # numerados AC1, AC2… nesta ordem (ADR 0023)
      - Não permite dois agendamentos no mesmo slot
      - Remarcar para um slot ocupado falha com conflito
    subtasks:
      - Modelo e repositório
      - Checagem de conflito de horário
      - Endpoints de criação e listagem
      - Cancelamento e remarcação
      - Testes de contrato com o #43
    budget: { usd: 6 }
    overrides: { implementer: { model: sonnet, effort: high } }
  - issue: 44
    title: Tela de agenda
    areas: [web-agenda]
    contract_on: [43]           # arestas 'contract'
  - issue: 46
    title: Permissões na agenda
    areas: [agenda-acl]
    contract_on: [44]
  - issue: 45
    title: Lembrete por WhatsApp
    areas: [agenda]
    blocks_on: [42]
  - issue: 47
    title: E2E da agenda
    areas: [e2e]
    blocks_on: [45, 46]

new_issues: []                  # issues criadas na aprovação, já com número
```

Regras:
- `base` é opcional; sem ele, a branch da milestone nasce da `main` do remoto, como sempre. Com ele, nasce da cabeça de `milestone/<base>` e o `workspace.created` registra a base (`base`, com `base_sha` sendo a cabeça dela). O `kluzo plan` recusa a base cujo workspace não exista nesta máquina ou não esteja em `ready_to_merge` ou `merged`, e a mensagem diz o estado atual. Depois que a base entra na `main`, a sincronização da `main` (ADR 0003) traz o merge para a milestone sem conflito, porque a história da base já está nela.
- `tag` e `tag_message` são opcionais (`tag_message` exige `tag`). O `kluzo plan` valida que `tag` é um nome de tag git válido e que o remoto do tracker ainda não tem uma tag com esse nome; os dois casos são problema do plano.
- **Fechamento:** ao detectar o merge da milestone na `main`, com `tag` no plano, o Kluzo cria a tag anotada no merge commit e a envia ao remoto, pelo git com o token do bot (efeito `git.tag_milestone`). Tag já existente no mesmo commit conta como feita; em outro commit é erro e notificação, sem sobrescrever. No mesmo momento, o `cleanup.workspace` apaga do remoto a branch da milestone e as branches de nó que restarem (só as do workspace; a do PR de plano fica); branch ausente conta como feita. Sem `tag`, só a limpeza acontece. Os dois efeitos são idempotentes pelo outbox e entram nos eventos `milestone.tagged` e `milestone.branches_deleted` e no `kluzo report`.
- Todo nó tem ao menos um critério em `acceptance`. Os ids `AC1..n` seguem a ordem da lista e ficam estáveis enquanto o `plan_version` não mudar. Na v0.1, o plano escrito à mão copia os critérios da issue; a partir da v0.3, o planner os extrai.
- Toda issue **aberta** da milestone no tracker deve estar no plano, ou ser marcada como fora com `excluded: true`. Isso impede que uma issue seja esquecida. Uma issue fechada fica fora do plano sem precisar ser listada; um nó do plano que aponta para uma issue fechada é erro.
- Dependência de uma issue fechada conta como satisfeita, e a aresta é ignorada. Dependência de uma issue aberta marcada `excluded` é erro: ela nunca seria integrada.
- Toda área de um nó existe em `areas:` do `kluzo.yaml`, exceto `shared` (ADR 0011).
- As áreas de um nó vêm do plano ou dos labels `area/<nome>` da issue (ADR 0011). Se o plano declara `areas`, ele vale. Se não declara, as áreas são as dos labels `area/*` da issue, e o nó é gravado com elas em `node.added`. Sem `areas` no plano e sem label `area/*`, o nó fica em `shared`. Um nome de label que não está em `areas:` do `kluzo.yaml` (exceto `shared`) é problema do plano.
- Se o plano declara `areas` e a issue tem ao menos um label `area/*` cujo conjunto difere do plano, o plano vale e o `kluzo plan` mostra um aviso por issue (em stderr, com `warning:`). O aviso não é erro e não muda o código de saída. O Kluzo não escreve nem corrige labels no tracker.
- `overrides` aceita, por papel, as chaves `harness`, `model`, `advisor` e `effort`, com os mesmos valores e validações do frontmatter do papel. O papel precisa existir em `roles/`.
- Issues pai com sub-issues na mesma milestone (por exemplo, funcionalidade e histórias) entram no plano com `excluded: true`; só as folhas viram nós. O agrupamento nativo por sub-issue chega com a visão Estrutura (F30, v0.3).
- Arestas `contract` valem desde a v0.1. Com o scheduler sequencial, elas só mudam a ordem de despacho; o ganho de paralelismo vem na v0.2.
- As arestas `blocks` e `contract` vêm da união do plano com o tracker. Uma aresta só no plano não é problema: o `kluzo plan` mostra um aviso por aresta (em stderr, com `warning:`, sem mudar o código de saída), e o `kluzo approve` grava, na mesma transação da ida para `approved`, um efeito `tracker.set_dependencies` por issue com aresta só no plano. O efeito chama `SetDependencies` com todas as arestas de entrada da issue (plano e tracker), sem remover o que já estava no tracker. Uma aresta `blocks` só no tracker continua sendo problema do plano: acrescente-a ao plano ou remova o vínculo no tracker.
- Uma aresta `contract` que está só na descrição da issue (`Contrato: #n` ou `Contract: #n`) não diverge: o plano não precisa repeti-la. Ela entra no grafo e é gravada com `source: tracker` em `edge.added`; se o plano também a declara (`contract_on`), é uma só aresta, com `source: plan`. `#n` fora da milestone, excluída ou fechada segue as regras acima. Uma linha `Contrato:`/`Contract:` sem nenhuma `#<número>` é problema do plano, e a mensagem diz a issue e a linha da descrição. Uma aresta `contract` só no plano é tratada como a `blocks` só no plano: aviso, e a aprovação a grava no tracker.
- Uma aresta `contract` só libera o nó dependente quando o nó de origem publicou o contrato. Ou seja: o caminho em `publishes_contract` existe na branch da milestone, ou o nó de origem está `integrated`.
- As arestas `conflict` não são escritas no plano. Elas são derivadas das áreas (ADR 0011).
- O grafo de `blocks` + `contract` não pode ter ciclos.
- O caminho crítico é calculado pela soma das estimativas de tempo, ou pela contagem de nós quando não há estimativa. Ele é recalculado a cada transição.

## Ler o plano de uma ref

`kluzo plan <milestone> --plan-ref <ref>` lê `.kluzo/plans/<milestone>.yaml` de `<ref>` em vez do checkout, para que o plano chegue ao runner sem esperar o merge na `main`. `<ref>` é uma branch ou um SHA completo do repositório do tracker do projeto; o git do Kluzo busca a ref do remoto (com o token do bot), sem mover branch nem tocar o checkout. A configuração do projeto (`.kluzo/kluzo.yaml` e os papéis) continua vindo do checkout. Sem `--plan-ref`, nada muda. (A opção `--ref` já escolhe a milestone entre títulos repetidos.)

- Ref inexistente ou sem o arquivo do plano sai com 2 e uma mensagem que nomeia a ref e o remoto; nenhum workspace é criado.
- O `workspace.created` grava `plan_source`: `ref`, `sha` (o commit a que a ref resolveu) e `hash` (sha256 do arquivo). O Kluzo guarda uma cópia do arquivo em `plan.yaml` no workspace.
- `kluzo approve` e `kluzo run` leem essa cópia, depois de conferir o hash do journal; uma cópia alterada não é aprovada. Se a ref andar depois do `plan`, o run usa o que foi planejado e aprovado.
- Um novo `kluzo plan --plan-ref` só é possível num workspace novo (a regra de workspace existente não muda) e exige novo `kluzo approve`.
- `kluzo status` e o corpo do PR milestone → `main` mostram a origem: `<ref> @ <sha12> (sha256 <hash12>)`.
