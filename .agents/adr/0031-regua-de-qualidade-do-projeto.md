# 0031. A régua de qualidade é configuração do projeto

- Status: aceito (implementação na v0.3-b, depois da v0.2-g)
- Data: 2026-12-10
- Origem: diretriz do Kenny (09/12/2026): os gates são configuração do projeto, com as regras fixas que a stack oferece (lint, cobertura, complexidade ciclomática, código duplicado), sem que o Kluzo influencie. Passou por trio de revisão, arquiteto e PO, e foi aceita pelo Kenny em 10/12/2026.
- **Altera** o item 2 do [ADR 0020](0020-garantias-fora-do-prompt.md): a detecção de teste removido ou desativado passa a ser opcional. O [ADR 0027](0027-o-que-conta-como-remocao-de-teste.md) não muda de conteúdo e passa a valer só com `guard.tests: on`.

## Contexto

O ADR 0020 deu ao Kluzo dois tipos de garantia:
- **Proteger a régua:** os gates são lidos da base congelada, existe `protected_paths` e toda supressão nova (`//nolint` e equivalentes) vira finding para o implementer. O projeto define a régua e o Kluzo impede o agente de mexer nela.
- **Julgar o código:** o Kluzo detecta teste removido ou desativado no diff e pede decisão humana (ADR 0020 item 2, ADR 0027, #47).

O segundo tipo é opinião do Kluzo sobre o código do projeto, e precisa de um parser por linguagem. Na v0.2 ele gerou seis propostas (#14, #19, #31, #44, #47, #48), e as seis eram falso positivo. Todas já foram resolvidas pelo ADR 0027 e pela leitura por AST da #47. Portanto, esta decisão **não remove nenhuma parada conhecida**. O que a motiva é o princípio: a régua de qualidade pertence ao projeto e à stack dele.

## Decisão

1. **A régua é do projeto.** Ela é formada pelos `gates[]` do `kluzo.yaml` e pela configuração das ferramentas do projeto. O Kluzo roda o que foi declarado, lê verde ou vermelho e entrega a saída ao implementer. Ele não escolhe ferramenta, limite nem política, e não ganha parser novo de cobertura nem de complexidade.
2. **O Kluzo protege a régua, e isso não tem chave para desligar.** Continuam ligados os gates congelados, o `protected_paths` e o finding de supressão nova. Uma supressão muda a régua de dentro do código, então é da mesma natureza que editar a configuração do lint.
3. **Há uma chave nova: `guard.tests: on | off`.** É um enum de texto, e qualquer outro valor é erro de config.
   - Com `off`, `CheckChanges` não roda as regras `test_removed` (as duas funções) e `test_disabled`, nem a conferência de testes movidos e substituídos. O evento `guard.test_replaced` não é gravado, e as seções correspondentes do prompt e do PR não aparecem. Supressão e `protected_paths` continuam como estão.
   - O padrão embutido é `on`: um arquivo sem a chave mantém o comportamento de hoje.
   - A chave é lida da base congelada, como `protected_paths`, e só ela vale: a cópia no worktree do nó não conta. Para desligar é preciso editar `.kluzo/kluzo.yaml`, que é caminho protegido, então a decisão é sempre humana.
4. **Mudar a régua é uma proposta para humano.** Cada projeto põe em `protected_paths` os arquivos onde ficam seus limites. O `kluzo init` não detecta a stack nem gera gates. O modelo ganha um comentário que lembra disso e cita os arquivos típicos (`.golangci.yml`, `Makefile`, configuração de cobertura). Fora de `protected_paths`, o agente edita esses arquivos sem proposta. A documentação ganha uma página de exemplos por stack, e só o exemplo de Go foi verificado.

## No repo do Kluzo (configuração do projeto, não mecanismo)

- **Cobertura:** piso fixo do total, conferido no `make test` com `go tool cover` (`-coverprofile`, comparação com `COVER_MIN` no próprio `Makefile`), sem ferramenta nova. O valor é o medido no runner, arredondado para baixo e menos um ponto inteiro. O piso inicial é **82%**, sem catraca automática: ele só sobe por decisão do PO, depois de duas fatias seguidas com mais de 85%. Se o perfil levar o gate `test` do runner além de 10 min, o piso vai para um alvo `make cover`, rodado só no gate da milestone e no CI.
- **Complexidade ciclomática:** gate `gocyclo` no `.golangci.yml`, com **limite inicial 30**, que exclui `_test.go` e `internal/ports/contracttest`. O limite desce em degraus nas fatias seguintes (25, 20, 15). Cada degrau é um PR do PO, sem ADR nova.
- **Duplicação e lint:** `dupl` e `nolintlint` continuam como estão.
- **`guard.tests: off`**, por decisão do Kenny (09/12/2026). A chave entra num PR próprio do Kenny, depois do merge da milestone, da tag e da atualização do runner. Antes, ela é conferida com o `kluzo doctor` do binário novo contra a `main`, porque o binário anterior recusa chave desconhecida.

## Consequências

- Com `guard.tests: off`, um teste apagado ou desativado só é visto pelo reviewer e pelo humano no PR da milestone. O piso de cobertura **não substitui** a guarda: ele não pega um teste apagado cujo código outro teste ainda cobre, nem uma remoção que caiba na folga até o piso, nem `//go:build ignore` num teste existente. O PR da milestone mostra a contagem de `_test.go` removidos e de `Skip` novos no diff, sem classificar.
- O piso de cobertura cria incentivo a teste sem verificação. Isso fica com o reviewer.
- Com o gate de complexidade, um `//nolint` novo vira finding automático e o implementer só pode refatorar. Uma exceção exige edição humana de `.golangci.yml`. Gate de complexidade com supressão proibida pede um limite folgado.
- A parada muda de lugar: um gate vermelho por limite mal calibrado termina numa proposta humana para mudar um arquivo protegido. A primeira fatia mede quantos nós voltam por cobertura e por complexidade.
- A lista de marcadores de supressão continua sendo do Kluzo. Ela não cobre ferramenta que tenha comentário de exclusão próprio (por exemplo, `coverage-ignore`).
- O piso depende do ambiente, porque há testes que pulam quando rodam como root ou com `-short`. Runner e CI rodam o mesmo comando.
- O ADR 0030 (adiado) perde o objeto nos projetos com `guard.tests: off`.
- Documentos a atualizar: `docs/contracts/config.md` (a chave), `docs/contracts/events.md` (`guard.test_replaced` não é gravado com `off`), `docs/architecture/security.md` (um parágrafo), o comentário em `internal/config/defaults/kluzo.yaml` e a página de exemplos.

## Alternativas descartadas

- **`guard.suppressions` opcional:** com essa guarda desligada, qualquer gate de lint se contorna com um comentário justificado, que o próprio agente escreve. O `nolintlint` só exige o formato.
- **Cobertura "sem queda" em relação à milestone:** não é uma regra fixa. Exige que alguém guarde uma linha de base e acusa nós que não têm culpa.
- **`forbidigo` para `t.Skip`:** não distingue o `if testing.Short()`. Com a regra de supressão, ou trava o implementer ou não serve para nada.
- **`kluzo init` que reconhece a stack e gera gates:** põe no binário um catálogo de ferramentas e limites por linguagem, o oposto da diretriz.
- **`guard.tests: report`:** mantém o julgamento e ainda pede uma saída nova. Volta a ser avaliado se uma fatia com `off` mostrar remoção que passou despercebida.
- **Apagar a guarda de teste e o maquinário do ADR 0027:** não há dado com a guarda desligada para justificar isso.
