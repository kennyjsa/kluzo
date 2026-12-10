# 0027. O que conta como remoção de teste

- Status: aceito (vale só com `guard.tests: on`, pelo 0031)
- Data: 2026-12-05
- Origem: paradas do run da v0.2-b (issues #14 e #19). **Altera** o segundo subitem do item 2 do [ADR 0020](0020-garantias-fora-do-prompt.md), que passa a `aceito (item 2 alterado pelo 0027)`.

## Contexto

O ADR 0020 manda para proposta humana toda "remoção ou desativação de testes detectada no diff". A regra em código (`ruleTestDeclRemoved`, `internal/guard/change.go`) acusa qualquer declaração de teste removida de um arquivo de teste mantido. A exceção é quando a mesma linha volta **no mesmo arquivo**.

Na v0.2-b isso parou o run duas vezes, sem nenhuma perda de cobertura:
- a #14 moveu `TestMatch` de `internal/guard` para `internal/platform/glob`, com os mesmos 14 casos, porque a issue pedia a mudança de pacote;
- a #19 renomeou e reescreveu um teste do núcleo, com mais verificações, porque a issue mudava o comportamento testado.

Cada parada deixou o nó em `blocked`, com motivo `proposal`. Como o run tinha um slot só, o run inteiro ficou parado até um humano aprovar: cerca de 3h30 de espera numa fatia de 6 issues. O objetivo do Kluzo é executar a milestone inteira sem humano entre o plano aprovado e o merge na `main` (ADR 0004).

A garantia atual é de **presença da declaração**, não de conteúdo. Esvaziar o corpo de um teste e manter o nome já passa hoje. O que o ADR 0020 quer barrar é o agente, ou uma issue maliciosa, apagar ou desativar teste para deixar o gate verde.

## Decisão

### Base: o diff da tentativa e a forma da declaração

- A conferência roda ao fim de cada rodada do implementer sobre o **diff da tentativa**, da base do despacho até a ponta da rodada. Não roda sobre o diff da rodada isolada.
- Cada declaração reconhecida por `testDecl` tem uma **forma**. Só declarações da mesma forma se compensam:

| Forma | Declarações |
|---|---|
| `go-test` | `func Test…(` |
| `go-bench` | `func Benchmark…(` |
| `go-fuzz` | `func Fuzz…(` |
| `go-example` | `func Example…(` |
| `py-test` | `def test_…` |
| `js-case` | `it(` e `test(`, entre si |
| `js-group` | `describe(` e `context(`, entre si; não compensam `js-case` |
| `junit` | `@Test` |
| `rust` | `#[test]` |

- **Declaração com nome:** é a que traz o nome do teste na própria linha (`func TestX(`, `def test_x`, `it('…'`, `test('…'`, `describe('…'`). `@Test` e `#[test]` são **marcadores sem nome**: o nome fica na linha seguinte.

### 1. Teste movido não é remoção

- Uma declaração **com nome** removida de um arquivo de teste não gera violação quando a mesma linha (sem os espaços das pontas) é adicionada, na mesma forma, em **outro arquivo de teste** do mesmo diff.
- A compensação é uma para uma: cada declaração adicionada compensa uma só removida. Os arquivos são percorridos em ordem de caminho, para o resultado ser determinístico.
- Marcadores sem nome só compensam no mesmo arquivo, pelo caso 2.
- Não compensa a declaração adicionada em arquivo que:
  - não é de teste;
  - foi criado na tentativa e, na mesma tentativa, ganhou uma restrição de build (`//go:build`, `// +build`) ou um skip de arquivo (`existingFileMarkers`, `skipMarkers` fora de um teste).
- **Limite conhecido:** o guard não sabe se o runner de testes alcança o arquivo de destino. Ele não detecta, por exemplo, um arquivo sob `testdata/` ou um arquivo que já existia com restrição de build. O caso 2 e o registro (seção "Registro") cobrem esse resíduo, e o reviewer confere.
- Um arquivo de teste apagado só passa quando tem ao menos uma declaração reconhecida e todas elas têm par.

### 2. Teste substituído passa, com registro

- Num arquivo de teste mantido, depois de descontadas as movidas, sejam **R** as declarações removidas e **A** as adicionadas, de uma mesma forma.
  - **A ≥ R:** as R são "substituídas". O nó não bloqueia, e o registro leva as duas listas, a das R e a das A.
  - **A < R:** todas as R vão para proposta humana. Não existe substituição parcial.
- A contagem é feita por arquivo e por forma. Marcadores sem nome (`@Test`, `#[test]`) entram aqui, no mesmo arquivo.

### 3. Remoção líquida continua sendo proposta humana

Continuam no caminho do item 2 do ADR 0020, sem mudança:
- declaração removida sem par;
- arquivo de teste apagado sem par completo;
- marcador de skip adicionado.

O marcador de skip é lido assim: em arquivo `_test.go`, por **árvore sintática** (`go/parser` sobre o arquivo no head). Só conta chamada real de `Skip`, `SkipNow` ou `Skipf` sobre `*testing.T`, `*testing.B` ou `*testing.F` (parâmetro do teste ou do subteste `t.Run`), numa linha adicionada na rodada; texto em string e comentário não conta, e a violação traz a linha da chamada. O `Skip` cujo `if` imediato tem condição `testing.Short()` (ou `testing.Short() && …`) não é violação. Se o arquivo não compila no parser, ele volta ao marcador. As demais linguagens são lidas **por marcador**, linha a linha.

Nada muda em `protected_paths`, nos gates congelados nem nas supressões.

### Registro

- **A lista de substituições é estado da tentativa.** Ela é recalculada a cada rodada do implementer sobre o diff da tentativa.
- **Journal:** em toda rodada com lista não vazia, o supervisor grava o evento `guard.test_replaced` com tentativa, rodada e a lista inteira. Cada item traz o arquivo, a forma, as linhas removidas e as adicionadas. É fato do journal, não efeito do outbox, gravado como hoje é o `area.deviation`. O evento entra na tabela "Eventos do núcleo" de `docs/contracts/events.md`.
- **Reviewer:** a tarefa do reviewer ganha a seção `Tests replaced`, com a lista da última rodada.
  - Nomes e linhas de teste são texto do agente. Por isso a lista vai **dentro do envelope de dado não confiável** (ADR 0019), com limite de itens e de caracteres.
  - A instrução fica fora do envelope: conferir que o teste novo cobre o que o removido cobria, com finding `blocking` quando não cobre.
- **PR `milestone → main`:** o corpo ganha a seção "Tests replaced" com a lista da última rodada da tentativa integrada de cada nó. A lista vai em bloco de código, cortada no limite e com redact.
- **Testes movidos (caso 1):** entram no evento só para auditoria, numa lista à parte. Não aparecem na tarefa do reviewer.

## Consequências

- O run deixa de parar por teste movido, renomeado ou reescrito. A regra nova vale a partir do binário que a contém: a fatia que a implementa ainda roda com a regra antiga.
- **A garantia determinística muda.** Antes era "nomes de teste preservados". Passa a ser: a contagem de declarações por arquivo e por forma não diminui sem humano, e toda troca fica registrada no journal e no PR.
  - É um enfraquecimento pequeno e deliberado: um agente pode trocar um teste forte por um fraco com outro nome sem parar o run. Isso já era possível mantendo o nome; agora fica registrado.
  - O reviewer é **mitigação, não garantia**. Ele continua somente leitura (ADR 0020, item 3).
  - O ponto de conferência final é o merge humano da milestone (ADR 0003).
- A detecção depende do que `testDecl` reconhece. Apagar um arquivo sem nenhuma declaração reconhecida continua sendo proposta.
  - **Limite conhecido:** num arquivo apagado em que as declarações reconhecidas têm par, as que `testDecl` não reconhece saem sem registro. É o caso de `test.each`, `it.each`, `async def test_` e do RSpec sem parênteses.
  - Ampliar o `testDecl` é correção de código e não precisa de ADR.
- Renomear o arquivo e o teste ao mesmo tempo cai em proposta, porque o commit do nó usa `--no-renames` (`internal/gitops/commit.go`). Ampliar a substituição para "mesmo diretório" é o próximo passo, se os dados pedirem.
- Payload do evento: `{attempt, round, files: [{path, form, removed: [..], added: [..]}], moved: [{from, to, decl}]}`. Cada linha é cortada em 300 caracteres e passa pelo redact. O envelope leva o `node` e a `session` do implementer.
- Implementação: as substituições ganham um tipo próprio no resultado de `CheckChanges`, em vez de um terceiro tipo de `Violation`. A lista segue na `SessionDone` e é guardada no `Run` do nó (`node.flow`), de onde a tarefa do reviewer e o corpo do PR a leem. O evento serve de registro de auditoria.
- Documentos alterados:
  - evento novo em `docs/contracts/events.md`;
  - bloco novo na tarefa do reviewer em `docs/contracts/prompt.md`;
  - seção nova no PR da milestone (F22);
  - `docs/architecture/security.md` e a linha `proposal` de `docs/contracts/state-machine.md` passam a descrever os três casos ("…teste apagado sem compensação ou teste desativado (ADR 0020, ADR 0027)");
  - `docs/contracts/roles/reviewer.md`, `docs/architecture/packages.md` (guard e supervisor) e os goldens de `internal/prompt/testdata`;
  - o item 8 do protocolo (`prompt.md`) não muda, e `protocol: 1` continua;
  - `data-model.md` não muda, porque não cataloga eventos.
- **Forma:** este ADR altera um subitem do ADR 0020 sem substituí-lo inteiro.
  - O status do 0020 vira `aceito (item 2 alterado pelo 0027)`, e o corpo dele não muda.
  - `.agents/adr/README.md` ganha a regra de alteração parcial ("um ADR pode alterar um item de outro; o antigo fica `aceito (item N alterado pelo NNNN)` e não é reescrito") e as linhas do 0020 e do 0027 na tabela.

## Alternativas descartadas

- **Proposta aprovada automaticamente pelo Kluzo:** grava um `proposal.decided` sem ninguém ter decidido e polui a fila de propostas.
- **Finding `blocking` automático:** o implementer não consegue resolver sem humano, então todo rename legítimo ficaria impedido.
- **Substituição em qualquer arquivo de teste do diff:** daria menos paradas, mas permitiria apagar um teste num pacote e "compensar" com um teste sem relação em outro. A substituição fica restrita ao mesmo arquivo; entre arquivos só vale a mudança de lugar da mesma declaração com nome.
- **Contagem de asserções:** frágil entre ecossistemas e fácil de inflar. O arquiteto não recomendou.
