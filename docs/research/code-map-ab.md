# A/B do mapa de código em nós de referência

O ADR 0021 só torna um adaptador de mapa de código padrão do projeto depois de um A/B que meça tokens, turnos, chamadas de ferramenta, tempo e taxa de aprovação, com e sem o índice. Este documento declara o conjunto de referência e o procedimento; o resultado e a recomendação entram na seção **Resultado**, preenchida pela operação depois da rodada real.

## Conjunto de referência

[`eval/code-map.yaml`](eval/code-map.yaml) declara 4 nós reais já entregues (v0.2-h e v0.2-i), todos com dados por turno no journal depois do #78, e a base de onde os dois braços partem: o estado de `main` antes do primeiro nó (primeiro pai do merge do #78).

| Nó | Título |
|---|---|
| #78 | Show cost and context per turn in kluzo report |
| #79 | Suggest a model per node with a cheap router role |
| #64 | Map each acceptance criterion to its test in the node result |
| #92 | Let the triage role run under the built-in triage table |

Os nós são casados entre os braços e a referência pelo título; o título não se repete no conjunto.

## Procedimento

1. `kluzo eval docs/research/eval/code-map.yaml --out DIR --prepare` cria um checkout da base por braço, `DIR/baseline` (com `code_map.adapter: none`) e `DIR/indexed` (com o adaptador do conjunto), e imprime a milestone de cada braço (`eval-code-map-baseline`, `eval-code-map-indexed`). Os dois braços são workspaces separados porque as milestones têm títulos diferentes.
2. Em cada braço, a operação cria a milestone com cópias das issues de referência (mesmos títulos e critérios) e roda `kluzo --dir DIR/BRAÇO/.kluzo plan|approve|run MILESTONE`.
3. `kluzo eval docs/research/eval/code-map.yaml --out DIR` (ou `make eval OUT=DIR`) lê o journal dos dois braços e compara, por nó e no total: custo, turnos, cache lido, chamadas de ferramenta, tempo e se o nó passou no review (foi integrado). `--json` imprime os mesmos dados para scripts.

O custo, os turnos e as chamadas de ferramenta vêm dos eventos `turn` e das sessões do journal (v0.2-h), os mesmos que o `kluzo report` usa.

## Resultado

Pendente: a rodada real é da operação, depois do merge. Ao rodá-la, registre aqui a saída do `kluzo eval`, a data, os commits e a versão do `gopls`, e a recomendação: **ligar ou não ligar** `code_map.adapter` por padrão no repositório do Kluzo.
