# Mapas de código para agentes

Pesquisa de 07/11/2026. Os números são dos próprios autores e servem de ordem de grandeza, não de prova.

## Pergunta

Ferramentas que mapeiam o código prometem economizar tokens porque o harness acha as coisas mais rápido. Isso vale para o Kluzo, e como entraria?

## Dois tipos

| Tipo | Exemplos | Como funciona | Problema para o Kluzo |
|---|---|---|---|
| Mapa escrito por LLM | Cartographer (plugin do Claude Code) | Subagentes leem o repositório em paralelo e escrevem `docs/CODEBASE_MAP.md`, com resumo no `CLAUDE.md`; atualiza pelo histórico do git | Gerar custa caro; desatualiza sem aviso a cada merge; é texto de modelo injetado como fato |
| Índice determinístico por MCP | cartog, CodeGraph, codebase-memory-mcp, CodeMap (.NET), Bito AI Architect, XCE | Analisa o código (AST, LSP, grafo de símbolos e chamadas) e responde consultas: onde está, quem chama, mapa resumido com orçamento de tokens | Cada um tem a sua instalação por harness, e nenhum conhece a milestone |

## O que os números dizem

- O cartog anuncia cerca de 280 tokens por consulta e um `map --tokens N` ranqueado por centralidade, com suporte a Claude Code e OpenCode.
- O CodeGraph reporta de -38% a -64% de tokens conforme o repositório, mas custo parecido em alguns casos, porque as respostas são mais longas.
- O XCE reporta cerca de -20% num benchmark de 500 tarefas de correção; o Bito, -47% no SWE-Bench Pro.
- O ganho é maior em repositórios grandes e em perguntas estruturais ("quem chama isto?") e menor em tarefas de edição já bem focadas.

## Por que importa no Kluzo

Cada nó e cada rodada de review abrem uma sessão nova. A descoberta do código se repete dezenas de vezes por milestone, então qualquer economia se multiplica. O foco por nó (globs das áreas e contratos vizinhos, ADR 0019) já reduz parte disso, sem custo nenhum.

## Decisão

[ADR 0021](../../.agents/adr/0021-mcp-como-camada-de-contexto.md):
- o MCP do Kluzo é a camada de contexto;
- `kluzo_changes` traz o que só o Kluzo sabe (o que já foi integrado na milestone e quem mexe na mesma área);
- a navegação de código fica atrás do port `CodeMapper`, com adaptadores trocáveis e só índice determinístico;
- opcional, e padrão só depois de A/B no `make eval`.

Candidato ao primeiro adaptador: cartog (local, multilinguagem, licença a confirmar, já fala MCP e CLI). Antes de escolher, comparar com um adaptador de LSP (gopls para Go), que não acrescenta binário de terceiros.

## Primeiro adaptador para Go: gopls ou cartog

Comparação de 23/12/2026, feita antes do código do adaptador (v0.2-i, issue #81). Os tempos de `gopls` foram medidos nesta máquina (Linux, WSL2) sobre o repositório do Kluzo, pelo próprio adaptador; os de cartog são os do projeto, não medidos aqui (o ambiente não tem a toolchain Rust).

| Critério | gopls | cartog |
|---|---|---|
| Licença | BSD-3 (Go Authors) | MIT |
| Manutenção | Time do Go (`golang/tools`); releases a cada poucos meses | Um autor, 23 estrelas em dez/2026; release v0.39.0 em 22/12/2026, ritmo alto mas projeto novo |
| Instalação e versão fixável | `go install golang.org/x/tools/gopls@v0.21.1`; vem do mesmo proxy de módulos que o Kluzo já usa. A v0.21.1 é a última que compila com o Go 1.26 do `go.mod` (a v0.25 exige Go 1.27) | `cargo install cartog --version …` ou binário de release; exige Rust ou download de binário de terceiros |
| Origem do índice | Análise do compilador de Go (tipos, não só sintaxe): chamadas por interface e métodos resolvidas | Tree-sitter e grafo de símbolos, multilinguagem; chamadas resolvidas por heurística de nome |
| Atualização incremental | Nativa: `workspace/didChangeWatchedFiles` reanalisa só os pacotes afetados | Reindexa por arquivo alterado (`index` incremental), segundo o projeto |
| Indexar o repo do Kluzo | cerca de 9 s a frio (extração, carga do workspace e símbolos de todos os arquivos) | não medido |
| Atualizar depois de uma integração | cerca de 0,13 s (20 arquivos alterados) | não medido |
| Binário de terceiros novo | Não: é do time do Go, como a toolchain | Sim |
| Linguagens | Só Go | Várias |

### Escolha: gopls

- Para Go, resolve chamadas com informação de tipos, o que o grafo por sintaxe não faz, e não traz dependência fora do ecossistema que o Kluzo já usa (ADR 0017).
- O custo é a linguagem única: o adaptador de Go não serve a um projeto em outra linguagem. Esse caso é do cartog, que continua candidato a um segundo adaptador (v0.3, `code_map.adapter: cartog`).
- O adaptador usa `gopls serve` por LSP, em vez dos subcomandos da CLI, porque cada subcomando carrega o workspace de novo e não há atualização incremental.
- Na configuração, o adaptador é `code_map.adapter: lsp`.
