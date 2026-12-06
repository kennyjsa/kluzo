# 0028. Concorrência do supervisor: até N efeitos longos ao mesmo tempo, sem tirar a decisão do laço

- Status: aceito
- Data: 2026-12-06
- Origem: fatia v0.2-e (itens 1 e 2 de `docs/planning/milestones/v0.2.md`). Estende o 0003 (fila de merge) e o 0013 (journal e outbox); toca o 0024 (conferência pós-sessão), com enfraquecimento declarado em D3. Não os reescreve.

## Contexto

O núcleo já escolhe vários nós: `Graph.NextToDispatch(maxParallel)` (`internal/core/graph.go:213`) respeita arestas `blocks`, `contract` e conflito por área. `scheduler.max_parallel` existe em `config.go`; o padrão embutido é **1** (`defaults/kluzo.yaml:51`). O que é serial:

- `Step` (`internal/supervisor/supervisor.go:213`) executa um efeito por vez; sessão (`EffectSession`) e gates (`EffectGates`, incluído o freshness) bloqueiam o laço por minutos.
- `schedule` chama `NextToDispatch(1)`.
- `active()` (`graph.go:198`) conta o nó `blocked` como slot ocupado. **Foi isso, e não a regra "nada ativo", que segurou os nós na v0.2-d**: a proposta da #31 ficou 3h15 em `blocked` e `NextToDispatch(1)` devolveu vazio.

O maior atraso medido foi espera humana. Só a regra do `blocked` (D5) a alivia, e só para nós fora das áreas do nó bloqueado; o paralelismo não encurta a espera. O teto do ganho de paralelismo é o conflito de área (nas fatias b a d, no máximo 2 nós simultâneos, 3 só no começo da d): estimativa de um terço a metade do tempo ativo com N = 2, não 1/N. (Tempos vêm das revisões, não conferidos no journal.)

## Decisão

**D1. Escrita.** Um processo, uma conexão (`store` já serializa: `SetMaxOpenConns(1)`, `_txlock=immediate`). Goroutines de sessão e de gates gravam os próprios eventos e a própria decisão em transações curtas; toda decisão confere o nó dentro da transação (`decideOnce`). A CLI escreve de fora, como hoje. Quem ordena eventos usa `seq`.

**D2. Efeitos longos fora do laço.** `EffectSession` e `EffectGates` rodam em goroutine, com um semáforo de N compartilhado. O supervisor mantém em memória o conjunto de efeitos em voo; `next()` os pula, e pula sessão ou gate novo com o semáforo cheio, sem mudar a ordem de labels e comentários por issue. O laço acorda quando uma goroutine termina. Erro de goroutine chega ao `Run` como o de `execute` hoje. `Run` espera todas saírem antes de devolver. Os demais efeitos (labels, comentários, rebase, merge, limpeza) continuam síncronos. Sem pool, sem canal de resultado, sem `settle` adiado.

**D3. Conferência pós-sessão sob concorrência.**
1. O estado de referência (refs, `HEAD`, config, hooks) é tirado com zero sessões em voo e compartilhado pelas sessões sobrepostas; sessão que começa com outra em voo não fotografa de novo.
2. No `Check`, são permitidos os refs que o Kluzo escreve no workspace: branch de qualquer nó, branch da milestone e `refs/kluzo/*`. A lista é calculada **no `Check`**, não no snapshot. O resto (outras branches, `main`, tags, remotos, `HEAD`, config, hooks) continua conferido e restaurado.
3. Adulteração detectada falha todas as sessões em voo naquele momento.
4. Nenhuma operação do Kluzo durante sessão escreve em `.git/config` ou hooks.

Enfraquecimento declarado do item 4 do 0024: sessão que mova a branch de outro nó ou a da milestone não é pega por esta conferência. O que segura: merge e gates usam os SHAs gravados no run, e o merge troca o ref com valor esperado.

**D4. Git com token.** `push`, `fetch` e `ls-remote` não leem a configuração do repositório compartilhado (hoje `url.*.insteadOf` num `.git/config` adulterado desvia um push; testado fora do repositório). Mecanismo recomendado: diretório git próprio do Kluzo, fora do alcance do worktree, com `GIT_OBJECT_DIRECTORY` do repositório; `ls-remote` fora de qualquer repositório. Os refs buscados no diretório próprio são copiados para o repositório compartilhado com `update-ref`, sob o mutex do D6. Reserva se não couber: comando com token só roda com zero sessões em voo.

**D5. Slots.** `blocked` não ocupa slot e mantém as áreas, no despacho e na fila de merge. O nó que volta de `blocked` por decisão humana não precisa de slot (`slotFree`, `workspace.go:339`). O scheduler não despacha enquanto os nós em trabalho forem N ou mais. `retry` de nó `failed` exige slot livre e nenhuma área em conflito; o despacho do laço passa pela mesma checagem dentro da transação. A fila de merge não muda.

**D6. Git do Kluzo concorrente.** Um mutex do processo para as operações do Kluzo que escrevem refs (o `Check` também o toma) e `gc.auto=0` no endurecimento.

**Despacho:** `NextToDispatch(N)`, um nó por volta (uma decisão por transação), sem a regra "nada ativo".

### Frases (não são decisões)

- Integração continua serial (0003). Em paralelo, todo nó que não for o primeiro a integrar roda os gates de novo (`flow.go:623`), em série.
- Hotfix da `main`: decidido no 0003, implementação pendente, **fora desta fatia** (issue própria em fatia posterior da v0.2; o PO move o aceite em `v0.2.md:116,138`).
- Recuperação: efeito em voo continua `pending` e é retomado. Cada sessão em voo na queda gasta uma das 3 execuções, recomeça do zero e não deixa custo no journal; com N sessões, N vezes.
- Orçamento da milestone: só alerta, sem trava nova (a trava é o item 3 da milestone). Com N sessões o alerta pode chegar até N − 1 tetos de nó mais tarde; o teto por nó continua cortando a sessão.
- `rate_limit`: backoff em minutos (60 s dobrando), mesmas 3 execuções. Duas sessões na mesma cota podem falhar juntas.
- N vem de `scheduler.max_parallel`, padrão embutido 1. O `.kluzo/kluzo.yaml` do Kluzo passa a 2 no plano da v0.2-e (é `protected_paths`; o binário anterior à e3 ignora o valor). Sobe para 3 quando uma fatia com N = 2 terminar sem `rate_limit`, sem timeout de gate e com nó em `ready` esperando por slot (não por área). Volta a 1 se a primeira fatia paralela tiver falha por adulteração falsa ou dois timeouts de gate.
- `caused_by` fica para a v0.2-f, com o nome `cause_event` (o atual colide com o do finding do reviewer); o encadeamento é reconstruível por nó e `seq`.

## Consequências

- Ganho de um terço a metade do tempo ativo nas fatias medidas; zero sobre espera humana; o teto é o conflito de área. Nó bloqueado em área compartilhada continua parando os nós dela.
- Slots deixam de limitar worktrees e pilhas de compose (cada `blocked` mantém os seus).
- Concorrência real: testes com relógio e harness falsos e `-race` (já roda).
- Sem teto de CPU e memória no código; runner de 2 CPUs e 4 GB; a saída é `max_parallel: 1`. Cota do modelo compartilhada.
- Desvio de área não declarada só aparece no rebase.
- A conferência do 0024 fica mais fraca (D3).

## Alternativas descartadas

- Só D5 com laço serial: não cumpre "até N" (mas é entregue primeiro, na e1).
- Pool com canal de resultado e `settle` adiado: reescreve `session.go` sem ganho.
- Registro de escritas do Kluzo com hash esperado: mais forte, mais código; reabrir se o enfraquecimento de D3 incomodar.
- Um processo por nó; integração paralela (a ordem de merge mantém a milestone verde; ganho de segundos).

## Divisão da fatia (em série)

**e1 · `blocked` libera o slot** (áreas `core`, `supervisor`). Sem goroutine. `active()` separado em slot e área; `NextToDispatch` não desconta `blocked`; `NextToIntegrate` inalterado; `slotFree` não exige slot para quem volta de `blocked`. Textos: `docs/contracts/state-machine.md`, `F29-cli.md:23`. Aceite: com a #31 da v0.2-d em `blocked` e N = 1 o scheduler despacha nó sem área em comum; nó com área em comum não sai; aprovar a proposta com outro nó em `running` é aceito e os dois terminam; `retry` de `failed` com outro nó em trabalho continua recusado.

**e2 · git seguro sob concorrência** (áreas `gitops`, `supervisor`). D3, D4, D6; nenhuma mudança com N = 1. Textos: `security.md:44-46`, nota no 0024. Aceite, com duas sessões falsas: commit de um nó, merge na milestone, despacho novo e limpeza de nó integrado durante a sessão de outro não acusam adulteração nem são desfeitos; `main` ou tag movida é restaurada e falha as duas; `.git/config` alterado antes de a segunda sessão começar termina restaurado ao original; `url.*.insteadOf` não desvia push, fetch nem `ls-remote`.

**e3 · paralelismo no laço** (áreas `supervisor`, `core`, `config`). D1, D2, D5 completo, `NextToDispatch(N)`, backoff de `rate_limit`, Textos: `packages.md:60`, `overview.md`, `config.md:86`, comentários de `supervisor.go:98,208`, `workspace.go:335`. Aceite: com relógio e harness falsos, dois nós sem área comum ficam em `running` juntos e nunca três com N = 2; dois nós da mesma área nunca; sessão iniciada uma vez por efeito; label e comentário de outro nó saem durante uma sessão; `TestCrashResumesWithoutDuplicates` com duas sessões em voo; parada sem goroutine viva; `unblock` com N nós em trabalho é aceito e nunca rodam mais de N sessões e gates; `rate_limit` nas duas sessões não esgota as execuções em menos de um minuto; com N = 1 a suíte atual passa; `make test` com `-race` verde.

## Riscos aceitos

Aceitos pelo Kenny no PR de plano da v0.2-e: a conferência pós-sessão mais fraca (D3); a cota do modelo compartilhada, com backoff de minutos; CPU e memória sem teto no código, com N = 2 e a regra de volta a 1; o orçamento da milestone só alertando até a trava da v0.2-f, com o estouro limitado a um teto de nó.
